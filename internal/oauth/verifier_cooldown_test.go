package oauth

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const (
	cooldownIssuer   = "https://auth.example.com/application/o/memory/"
	cooldownAudience = "https://mcp.example.com"
	cooldownScope    = "memory:mcp"
)

// rotatingJWKS serves a replaceable key set and can be made to fail.
type rotatingJWKS struct {
	mu   sync.Mutex
	keys []map[string]string
	down bool
	hits atomic.Int32
}

func (s *rotatingJWKS) set(down bool, keys ...map[string]string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.down, s.keys = down, keys
}

func (s *rotatingJWKS) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	s.hits.Add(1)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.down {
		http.Error(w, "down", http.StatusServiceUnavailable)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"keys": s.keys})
}

func newCooldownVerifier(t *testing.T) (*JWTVerifier, *rotatingJWKS, *rsa.PrivateKey, *time.Time) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	jwks := &rotatingJWKS{keys: []map[string]string{rsaJWK("first", &key.PublicKey)}}
	server := httptest.NewTLSServer(jwks)
	t.Cleanup(server.Close)
	verifier, err := NewJWTVerifier(JWTVerifierConfig{Issuer: cooldownIssuer, Audience: cooldownAudience, JWKSURL: server.URL, Scopes: []string{cooldownScope}})
	if err != nil {
		t.Fatal(err)
	}
	verifier.client = newNoRedirectHTTPClient(server.Client())
	now := time.Now()
	verifier.now = func() time.Time { return now }
	return verifier, jwks, key, &now
}

func cooldownToken(t *testing.T, kid string, key *rsa.PrivateKey) string {
	t.Helper()
	return signedTestTokenWithKID(t, cooldownIssuer, cooldownAudience, cooldownScope, "user", kid, key)
}

func TestJWTVerifierForeignKeyIDsCauseOneDownload(t *testing.T) {
	verifier, jwks, key, now := newCooldownVerifier(t)
	if _, err := verifier.Verify(context.Background(), cooldownToken(t, "first", key)); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(jwksRefreshCooldown)
	before := jwks.hits.Load()
	for range 20 {
		if _, err := verifier.Verify(context.Background(), cooldownToken(t, "foreign", key)); err == nil {
			t.Fatal("foreign key ID was accepted")
		}
	}
	if got := jwks.hits.Load() - before; got != 1 {
		t.Fatalf("20 foreign tokens caused %d downloads, want 1", got)
	}
	if _, err := verifier.Verify(context.Background(), cooldownToken(t, "first", key)); err != nil {
		t.Fatalf("known key was rejected during the cooldown: %v", err)
	}
}

func TestJWTVerifierAcceptsRotatedKeyAfterCooldown(t *testing.T) {
	verifier, jwks, key, now := newCooldownVerifier(t)
	if _, err := verifier.Verify(context.Background(), cooldownToken(t, "first", key)); err != nil {
		t.Fatal(err)
	}
	rotated, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	jwks.set(false, rsaJWK("second", &rotated.PublicKey))
	token := cooldownToken(t, "second", rotated)
	*now = now.Add(jwksRefreshCooldown - time.Second)
	if _, err := verifier.Verify(context.Background(), token); err == nil {
		t.Fatal("rotated key was fetched during the cooldown")
	}
	*now = now.Add(time.Second)
	if _, err := verifier.Verify(context.Background(), token); err != nil {
		t.Fatalf("rotated key was rejected after the cooldown: %v", err)
	}
}

func TestJWTVerifierRetriesFailedDownloadSooner(t *testing.T) {
	verifier, jwks, key, now := newCooldownVerifier(t)
	jwks.set(true)
	token := cooldownToken(t, "first", key)
	for range 5 {
		if _, err := verifier.Verify(context.Background(), token); err == nil {
			t.Fatal("token was accepted without keys")
		}
	}
	if got := jwks.hits.Load(); got != 1 {
		t.Fatalf("failed downloads = %d, want 1", got)
	}
	jwks.set(false, rsaJWK("first", &key.PublicKey))
	*now = now.Add(jwksRetryCooldown)
	if _, err := verifier.Verify(context.Background(), token); err != nil {
		t.Fatalf("verifier did not recover: %v", err)
	}
}

func TestJWTVerifierDownloadSurvivesCallerCancellation(t *testing.T) {
	verifier, _, key, _ := newCooldownVerifier(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	token := cooldownToken(t, "first", key)
	if _, err := verifier.Verify(ctx, token); err != nil {
		t.Fatalf("cancelled caller failed the shared download: %v", err)
	}
	if _, err := verifier.Verify(context.Background(), token); err != nil {
		t.Fatalf("next caller inherited the cancellation: %v", err)
	}
}
