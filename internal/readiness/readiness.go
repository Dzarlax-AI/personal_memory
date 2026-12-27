// Package readiness reports whether the dependencies needed to answer memory
// requests are reachable. Liveness (/health) deliberately stays independent, so
// a dependency outage does not make an orchestrator restart this process.
package readiness

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"time"
)

const (
	cacheTTL     = 10 * time.Second
	checkTimeout = 3 * time.Second
)

// ErrNotChecked marks a dependency that cannot be probed for free, such as a
// metered cloud embedding API. It does not make the service unready.
var ErrNotChecked = errors.New("dependency is not actively checked")

type Check struct {
	Name string
	Run  func(context.Context) error
}

// Response never carries dependency error text; details go to the log.
type Response struct {
	Status string            `json:"status"`
	Checks map[string]string `json:"checks"`
}

type Handler struct {
	checks []Check
	now    func() time.Time

	mu      sync.Mutex
	checked time.Time
	last    *Response
}

func NewHandler(checks ...Check) *Handler {
	return &Handler{checks: checks, now: time.Now}
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	response := h.evaluate(r.Context())
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	if response.Status != "ready" {
		w.WriteHeader(http.StatusServiceUnavailable)
	}
	_ = json.NewEncoder(w).Encode(response)
}

// evaluate holds the lock while probing: the endpoint is unauthenticated, so
// concurrent requests must share one probe rather than multiply it.
func (h *Handler) evaluate(ctx context.Context) *Response {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.last != nil && h.now().Sub(h.checked) < cacheTTL {
		return h.last
	}
	// The result is shared, so one disconnecting caller must not fail it.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), checkTimeout)
	defer cancel()

	results := make([]error, len(h.checks))
	var wg sync.WaitGroup
	for i, check := range h.checks {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i] = check.Run(ctx)
		}()
	}
	wg.Wait()

	response := &Response{Status: "ready", Checks: make(map[string]string, len(h.checks))}
	for i, check := range h.checks {
		switch err := results[i]; {
		case err == nil:
			response.Checks[check.Name] = "ok"
		case errors.Is(err, ErrNotChecked):
			response.Checks[check.Name] = "not_checked"
		default:
			slog.Warn("readiness check failed", "dependency", check.Name, "error", err)
			response.Checks[check.Name] = "unavailable"
			response.Status = "not_ready"
		}
	}
	h.last, h.checked = response, h.now()
	return response
}
