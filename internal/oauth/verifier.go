package oauth

import (
	"context"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const (
	// A token with an unknown key ID may trigger a key download at most once per
	// cooldown, so foreign tokens cannot turn into requests to the issuer.
	jwksRefreshCooldown = 30 * time.Second
	// A failed download is retried sooner, to recover quickly from a short outage.
	jwksRetryCooldown = 5 * time.Second
	jwksFetchTimeout  = 4 * time.Second
	maxJWKSBytes      = 1 << 20
)

type Claims struct {
	Subject string
	Scopes  []string
}

type TokenVerifier interface {
	Verify(ctx context.Context, token string) (*Claims, error)
}

// IssuerTokenVerifier verifies tokens from one exact issuer.
type IssuerTokenVerifier interface {
	TokenVerifier
	Issuer() string
}

// AnyVerifier accepts a token only when one explicitly configured verifier
// validates its signature, issuer, audience, expiry, and required scopes.
type AnyVerifier struct {
	verifiers map[string]IssuerTokenVerifier
}

// NewAnyVerifier builds an issuer-indexed verifier set. The token issuer is
// used only to select a configured verifier before full JWT validation.
func NewAnyVerifier(verifiers ...IssuerTokenVerifier) (*AnyVerifier, error) {
	byIssuer := make(map[string]IssuerTokenVerifier, len(verifiers))
	for _, verifier := range verifiers {
		if verifier == nil {
			continue
		}
		issuer := verifier.Issuer()
		if issuer == "" {
			return nil, errors.New("token verifier issuer is required")
		}
		if _, exists := byIssuer[issuer]; exists {
			return nil, fmt.Errorf("duplicate token verifier issuer %q", issuer)
		}
		byIssuer[issuer] = verifier
	}
	if len(byIssuer) == 0 {
		return nil, errors.New("at least one token verifier is required")
	}
	return &AnyVerifier{verifiers: byIssuer}, nil
}

func (v *AnyVerifier) Verify(ctx context.Context, token string) (*Claims, error) {
	issuer, err := unverifiedIssuer(token)
	if err != nil {
		return nil, errors.New("token was not accepted by a configured issuer")
	}
	verifier, ok := v.verifiers[issuer]
	if !ok {
		return nil, errors.New("token was not accepted by a configured issuer")
	}
	return verifier.Verify(ctx, token)
}

type JWTVerifierConfig struct {
	Issuer   string
	Audience string
	JWKSURL  string
	Scopes   []string
}

type JWTVerifier struct {
	issuer   string
	audience string
	jwksURL  string
	scopes   []string
	client   *http.Client
	now      func() time.Time
	cacheTTL time.Duration

	mu          sync.Mutex
	keys        map[string]any
	fetched     time.Time
	lastRefresh time.Time
	refreshErr  error
}

type jwtClaims struct {
	Scope  string `json:"scope"`
	Scopes any    `json:"scopes"`
	jwt.RegisteredClaims
}

func NewJWTVerifier(cfg JWTVerifierConfig) (*JWTVerifier, error) {
	if cfg.Issuer == "" {
		return nil, errors.New("oauth issuer is required")
	}
	if err := validateHTTPSURL("oauth issuer", cfg.Issuer); err != nil {
		return nil, err
	}
	if cfg.Audience == "" {
		return nil, errors.New("oauth audience is required")
	}
	if cfg.JWKSURL == "" {
		return nil, errors.New("oauth jwks url is required")
	}
	if err := validateHTTPSURL("oauth jwks url", cfg.JWKSURL); err != nil {
		return nil, err
	}
	return &JWTVerifier{
		issuer:   cfg.Issuer,
		audience: cfg.Audience,
		jwksURL:  cfg.JWKSURL,
		scopes:   cfg.Scopes,
		client:   newNoRedirectHTTPClient(nil),
		now:      time.Now,
		cacheTTL: 10 * time.Minute,
	}, nil
}

// Issuer returns the exact issuer validated by this verifier.
func (v *JWTVerifier) Issuer() string {
	return v.issuer
}

func (v *JWTVerifier) Verify(ctx context.Context, token string) (*Claims, error) {
	claims := &jwtClaims{}
	parsed, err := jwt.ParseWithClaims(token, claims, func(t *jwt.Token) (any, error) {
		if t.Method.Alg() != jwt.SigningMethodRS256.Alg() {
			return nil, fmt.Errorf("unsupported signing method %s", t.Method.Alg())
		}
		kid, _ := t.Header["kid"].(string)
		if kid == "" {
			return nil, errors.New("missing jwt kid")
		}
		return v.key(ctx, kid)
	}, jwt.WithIssuer(v.issuer), jwt.WithAudience(v.audience), jwt.WithExpirationRequired())
	if err != nil {
		return nil, err
	}
	if !parsed.Valid {
		return nil, errors.New("invalid token")
	}

	tokenScopes := normalizeScopes(claims.Scope, claims.Scopes)
	if missing := missingScopes(v.scopes, tokenScopes); len(missing) > 0 {
		return nil, fmt.Errorf("missing required scopes: %s", strings.Join(missing, ", "))
	}

	return &Claims{Subject: claims.Subject, Scopes: tokenScopes}, nil
}

func (v *JWTVerifier) key(ctx context.Context, kid string) (any, error) {
	keys, err := v.cachedKeys(ctx)
	if err != nil {
		return nil, err
	}
	key, ok := keys[kid]
	if !ok {
		if err := v.refreshKeys(ctx); err != nil {
			return nil, err
		}
		if keys, err = v.cachedKeys(ctx); err != nil {
			return nil, err
		}
		key, ok = keys[kid]
	}
	if !ok {
		return nil, fmt.Errorf("jwks key %q not found", kid)
	}
	return key, nil
}

func (v *JWTVerifier) cachedKeys(ctx context.Context) (map[string]any, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if len(v.keys) > 0 && v.now().Sub(v.fetched) < v.cacheTTL {
		return v.keys, nil
	}
	if err := v.fetchKeysLocked(ctx); err != nil {
		return nil, err
	}
	return v.keys, nil
}

func (v *JWTVerifier) refreshKeys(ctx context.Context) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.fetchKeysLocked(ctx)
}

// fetchKeysLocked downloads the keys, or reports the previous outcome while the
// cooldown lasts.
func (v *JWTVerifier) fetchKeysLocked(ctx context.Context) error {
	cooldown := jwksRefreshCooldown
	if v.refreshErr != nil {
		cooldown = jwksRetryCooldown
	}
	now := v.now()
	if !v.lastRefresh.IsZero() && now.Sub(v.lastRefresh) < cooldown {
		return v.refreshErr
	}
	v.lastRefresh = now
	// The outcome is shared, so one caller's disconnect must not fail the others.
	fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), jwksFetchTimeout)
	defer cancel()
	v.refreshErr = v.fetchKeysOnceLocked(fetchCtx)
	return v.refreshErr
}

func (v *JWTVerifier) fetchKeysOnceLocked(ctx context.Context) error {
	if err := validateHTTPSURL("oauth jwks url", v.jwksURL); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, v.jwksURL, nil)
	if err != nil {
		return err
	}
	resp, err := v.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("jwks request failed: %s", resp.Status)
	}

	var doc struct {
		Keys []jwk `json:"keys"`
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxJWKSBytes+1))
	if err != nil {
		return err
	}
	if len(body) > maxJWKSBytes {
		return fmt.Errorf("jwks response exceeds %d bytes", maxJWKSBytes)
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return err
	}
	keys := make(map[string]any, len(doc.Keys))
	for _, key := range doc.Keys {
		if key.Kty != "RSA" || (key.Use != "" && key.Use != "sig") {
			continue
		}
		pub, err := key.rsaPublicKey()
		if err != nil {
			return err
		}
		keys[key.Kid] = pub
	}
	if len(keys) == 0 {
		return errors.New("jwks contained no usable RSA signing keys")
	}
	v.keys = keys
	v.fetched = v.now()
	return nil
}

func unverifiedIssuer(token string) (string, error) {
	claims := jwt.MapClaims{}
	if _, _, err := jwt.NewParser().ParseUnverified(token, claims); err != nil {
		return "", err
	}
	issuer, ok := claims["iss"].(string)
	if !ok || issuer == "" {
		return "", errors.New("token issuer is required")
	}
	return issuer, nil
}

type jwk struct {
	Kid string `json:"kid"`
	Kty string `json:"kty"`
	Use string `json:"use"`
	N   string `json:"n"`
	E   string `json:"e"`
}

func (k jwk) rsaPublicKey() (*rsa.PublicKey, error) {
	nb, err := base64.RawURLEncoding.DecodeString(k.N)
	if err != nil {
		return nil, fmt.Errorf("decode jwk n: %w", err)
	}
	eb, err := base64.RawURLEncoding.DecodeString(k.E)
	if err != nil {
		return nil, fmt.Errorf("decode jwk e: %w", err)
	}
	e := 0
	for _, b := range eb {
		e = e<<8 + int(b)
	}
	if e == 0 {
		return nil, errors.New("invalid jwk exponent")
	}
	return &rsa.PublicKey{N: new(big.Int).SetBytes(nb), E: e}, nil
}

func normalizeScopes(spaceSeparated string, raw any) []string {
	seen := map[string]bool{}
	var out []string
	add := func(scope string) {
		scope = strings.TrimSpace(scope)
		if scope != "" && !seen[scope] {
			seen[scope] = true
			out = append(out, scope)
		}
	}
	for _, scope := range strings.Fields(spaceSeparated) {
		add(scope)
	}
	switch v := raw.(type) {
	case []any:
		for _, item := range v {
			if s, ok := item.(string); ok {
				add(s)
			}
		}
	case []string:
		for _, s := range v {
			add(s)
		}
	}
	return out
}

func missingScopes(required, actual []string) []string {
	have := map[string]bool{}
	for _, scope := range actual {
		have[scope] = true
	}
	var missing []string
	for _, scope := range required {
		if scope != "" && !have[scope] {
			missing = append(missing, scope)
		}
	}
	return missing
}
