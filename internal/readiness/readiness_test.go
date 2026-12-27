package readiness

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func get(h http.Handler) *httptest.ResponseRecorder {
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/ready", nil))
	return rr
}

func TestReadiness(t *testing.T) {
	pass := func(context.Context) error { return nil }
	for _, tt := range []struct {
		name string
		run  func(context.Context) error
		code int
		want string
	}{
		{"ok", pass, http.StatusOK, `"b":"ok"`},
		{"not checked", func(context.Context) error { return ErrNotChecked }, http.StatusOK, `"b":"not_checked"`},
		{"down", func(context.Context) error { return errors.New("secret http://internal") }, http.StatusServiceUnavailable, `"b":"unavailable"`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rr := get(NewHandler(Check{"a", pass}, Check{"b", tt.run}))
			if rr.Code != tt.code || !strings.Contains(rr.Body.String(), tt.want) {
				t.Fatalf("got %d %s", rr.Code, rr.Body)
			}
			if strings.Contains(rr.Body.String(), "secret") {
				t.Fatal("dependency error leaked")
			}
		})
	}
}

func TestReadinessSharesProbeAndRefreshes(t *testing.T) {
	var calls atomic.Int32
	h := NewHandler(Check{"a", func(context.Context) error { calls.Add(1); return nil }})
	now := time.Now()
	h.now = func() time.Time { return now }
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() { defer wg.Done(); get(h) }()
	}
	wg.Wait()
	if calls.Load() != 1 {
		t.Fatalf("probes = %d, want 1", calls.Load())
	}
	now = now.Add(cacheTTL)
	get(h)
	if calls.Load() != 2 {
		t.Fatalf("probes after TTL = %d, want 2", calls.Load())
	}
}
