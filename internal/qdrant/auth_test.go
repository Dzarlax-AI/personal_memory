package qdrant

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAPIKeyFrom(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	good := write("key", "s3cret-key\n")
	empty := write("empty", " \n")
	spaced := write("spaced", "two words\n")
	huge := write("huge", strings.Repeat("a", maxAPIKeyFileBytes+1))

	tests := []struct {
		name, value, path, want string
		wantErr                 bool
	}{
		{name: "unset means no auth"},
		{name: "value", value: " s3cret-key ", want: "s3cret-key"},
		{name: "file trims newline", path: good, want: "s3cret-key"},
		{name: "both set", value: "a", path: good, wantErr: true},
		{name: "relative path", path: "key", wantErr: true},
		{name: "missing file", path: filepath.Join(dir, "nope"), wantErr: true},
		{name: "empty file", path: empty, wantErr: true},
		{name: "space inside file key", path: spaced, wantErr: true},
		{name: "space inside value", value: "two words", wantErr: true},
		{name: "oversized file", path: huge, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := apiKeyFrom(tt.value, tt.path)
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if got != tt.want {
				t.Fatalf("key = %q, want %q", got, tt.want)
			}
			if err != nil && (strings.Contains(err.Error(), "s3cret") || strings.Contains(err.Error(), "two words")) {
				t.Fatalf("error leaks the key: %v", err)
			}
		})
	}
}

func TestClientSendsAPIKeyHeader(t *testing.T) {
	var got []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Header.Get(apiKeyHeader))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok","result":{"count":3}}`))
	}))
	defer server.Close()

	if _, err := NewClientWithAPIKey(server.URL, "memory", "s3cret-key").ExactCount(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := NewClientWithAPIKey(server.URL, "memory", "").ExactCount(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0] != "s3cret-key" || got[1] != "" {
		t.Fatalf("api-key headers = %q, want [s3cret-key, empty]", got)
	}
}

func TestAPIKeyNotSentToOtherHosts(t *testing.T) {
	var leaked string
	reached := false
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached = true
		leaked = r.Header.Get(apiKeyHeader)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok","result":{"count":1}}`))
	}))
	defer other.Close()
	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	defer redirector.Close()

	_, _ = NewClientWithAPIKey(redirector.URL, "memory", "s3cret-key").ExactCount(context.Background())
	if !reached {
		t.Fatal("redirect target was not reached; the test proves nothing")
	}
	if leaked != "" {
		t.Fatalf("API key forwarded to another host: %q", leaked)
	}
}

func TestInvalidKeyConfigurationFailsClosed(t *testing.T) {
	called := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { called = true }))
	defer server.Close()

	client := newClient(server.URL, "memory", "", errors.New("bad key file"))
	if _, err := client.ExactCount(context.Background()); err == nil || !strings.Contains(err.Error(), "bad key file") {
		t.Fatalf("err = %v, want key configuration error", err)
	}
	if called {
		t.Fatal("request reached Qdrant despite invalid key configuration")
	}
}

// roundTripRecorder captures the api-key header of each request it sees.
type roundTripRecorder struct{ keys map[string]string }

func (r *roundTripRecorder) RoundTrip(req *http.Request) (*http.Response, error) {
	r.keys[req.URL.String()] = req.Header.Get(apiKeyHeader)
	return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Header: http.Header{}, Request: req}, nil
}

func TestAPIKeyBoundToConfiguredOrigin(t *testing.T) {
	rec := &roundTripRecorder{keys: map[string]string{}}
	transport := newAuthTransport("https://qdrant.example:6333", "s3cret-key", nil).(*authTransport)
	transport.base = rec

	cases := map[string]string{
		"https://qdrant.example:6333/collections": "s3cret-key", // configured origin
		"HTTPS://QDRANT.EXAMPLE:6333/collections": "s3cret-key", // case-insensitive
		"http://qdrant.example:6333/collections":  "",           // https -> http downgrade
		"https://qdrant.example/collections":      "",           // different port
		"https://other.example:6333/collections":  "",           // different host
	}
	for raw, want := range cases {
		req, err := http.NewRequest(http.MethodGet, raw, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := transport.RoundTrip(req); err != nil {
			t.Fatal(err)
		}
		if got := rec.keys[req.URL.String()]; got != want {
			t.Errorf("%s: api-key = %q, want %q", raw, got, want)
		}
		if req.Header.Get(apiKeyHeader) != "" {
			t.Errorf("%s: transport mutated the caller's request", raw)
		}
	}
}
