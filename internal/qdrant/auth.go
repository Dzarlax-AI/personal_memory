package qdrant

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// Environment variables that configure the Qdrant API key. At most one may be
// set; neither means Qdrant is reached without authentication (the default).
const (
	APIKeyEnv     = "QDRANT_API_KEY"
	APIKeyFileEnv = "QDRANT_API_KEY_FILE"
)

// apiKeyHeader is the header Qdrant reads the service API key from.
const apiKeyHeader = "api-key"

// maxAPIKeyFileBytes bounds the key file read so a misconfigured path (for
// example a directory of snapshots) cannot be slurped into memory.
const maxAPIKeyFileBytes = 4096

// APIKeyFromEnv returns the Qdrant API key configured through QDRANT_API_KEY
// or QDRANT_API_KEY_FILE. It returns "" when neither is set. The file variant
// requires an absolute path to a non-empty file; surrounding whitespace,
// including the trailing newline secret files usually carry, is removed.
func APIKeyFromEnv() (string, error) {
	return apiKeyFrom(os.Getenv(APIKeyEnv), os.Getenv(APIKeyFileEnv))
}

func apiKeyFrom(value, path string) (string, error) {
	value = strings.TrimSpace(value)
	path = strings.TrimSpace(path)
	switch {
	case value != "" && path != "":
		return "", fmt.Errorf("set only one of %s and %s", APIKeyEnv, APIKeyFileEnv)
	case path != "":
		return readAPIKeyFile(path)
	default:
		if err := validateAPIKey(value); err != nil {
			return "", fmt.Errorf("%s: %w", APIKeyEnv, err)
		}
		return value, nil
	}
}

func readAPIKeyFile(path string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("%s must be an absolute path", APIKeyFileEnv)
	}
	file, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("%s: %w", APIKeyFileEnv, err)
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxAPIKeyFileBytes+1))
	if err != nil {
		return "", fmt.Errorf("%s: %w", APIKeyFileEnv, err)
	}
	if len(data) > maxAPIKeyFileBytes {
		return "", fmt.Errorf("%s: file is larger than %d bytes", APIKeyFileEnv, maxAPIKeyFileBytes)
	}
	key := strings.TrimSpace(string(data))
	if key == "" {
		return "", fmt.Errorf("%s: file is empty", APIKeyFileEnv)
	}
	if err := validateAPIKey(key); err != nil {
		return "", fmt.Errorf("%s: %w", APIKeyFileEnv, err)
	}
	return key, nil
}

// validateAPIKey rejects values that cannot be sent as a single header value.
// The error never contains the key itself.
func validateAPIKey(key string) error {
	if strings.ContainsAny(key, "\r\n") {
		return errors.New("API key must be a single line")
	}
	for _, r := range key {
		if r < 0x21 || r > 0x7e {
			return errors.New("API key must contain only printable ASCII without spaces")
		}
	}
	return nil
}

var (
	envAPIKeyOnce sync.Once
	envAPIKey     string
	envAPIKeyErr  error
)

// defaultAPIKey resolves the environment key once per process, so every
// client built with NewClient shares the same configuration.
func defaultAPIKey() (string, error) {
	envAPIKeyOnce.Do(func() {
		envAPIKey, envAPIKeyErr = APIKeyFromEnv()
	})
	return envAPIKey, envAPIKeyErr
}

// authTransport adds the API key only to requests for the configured Qdrant
// origin: the same scheme and host (including port). A redirect to another
// host, or from https to http on the same host, never receives the key. A
// configuration error fails every request closed instead of silently going
// unauthenticated.
type authTransport struct {
	base   http.RoundTripper
	scheme string
	host   string
	key    string
	keyErr error
}

func (t *authTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if t.keyErr != nil {
		if req.Body != nil {
			req.Body.Close()
		}
		return nil, fmt.Errorf("qdrant API key configuration: %w", t.keyErr)
	}
	if t.key == "" || !t.sameOrigin(req.URL) {
		return t.base.RoundTrip(req)
	}
	clone := req.Clone(req.Context())
	clone.Header.Set(apiKeyHeader, t.key)
	return t.base.RoundTrip(clone)
}

func (t *authTransport) sameOrigin(u *url.URL) bool {
	return t.scheme != "" && strings.EqualFold(u.Scheme, t.scheme) && strings.EqualFold(u.Host, t.host)
}

// newAuthTransport returns the transport for a client of baseURL. With no key
// and no error it returns the default transport unchanged.
func newAuthTransport(baseURL, key string, keyErr error) http.RoundTripper {
	if key == "" && keyErr == nil {
		return http.DefaultTransport
	}
	t := &authTransport{base: http.DefaultTransport, key: key, keyErr: keyErr}
	if parsed, err := url.Parse(baseURL); err == nil {
		t.scheme, t.host = parsed.Scheme, parsed.Host
	}
	return t
}
