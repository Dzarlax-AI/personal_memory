package memory

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Dzarlax-AI/personal-memory/internal/embeddings"
	"github.com/Dzarlax-AI/personal-memory/internal/memory/lifecycle"
	"github.com/Dzarlax-AI/personal-memory/internal/qdrant"
)

type factBackend struct {
	mu                      sync.Mutex
	points                  []qdrant.Point
	stored                  *qdrant.Point
	gets, searches, upserts int
	getFails                bool
}

func (b *factBackend) handle(w http.ResponseWriter, r *http.Request) {
	b.mu.Lock()
	defer b.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	switch {
	case strings.HasSuffix(r.URL.Path, "/points/query"):
		b.searches++
		points := b.points
		if points == nil {
			points = []qdrant.Point{}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"result": map[string]any{"points": points}})
	case strings.HasSuffix(r.URL.Path, "/points/scroll"):
		_, _ = w.Write([]byte(`{"result":{"points":[]}}`))
	case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/points/"):
		b.gets++
		if b.getFails {
			w.WriteHeader(503)
			return
		}
		id := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		for _, p := range b.points {
			if p.ID == id {
				_ = json.NewEncoder(w).Encode(map[string]any{"result": p})
				return
			}
		}
		if b.stored != nil && b.stored.ID == id {
			_ = json.NewEncoder(w).Encode(map[string]any{"result": b.stored})
			return
		}
		w.WriteHeader(404)
	case r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/points"):
		var body struct {
			Points []qdrant.Point `json:"points"`
		}
		if json.NewDecoder(r.Body).Decode(&body) != nil || len(body.Points) != 1 {
			w.WriteHeader(400)
			return
		}
		b.upserts++
		p := body.Points[0]
		b.stored = &p
		_ = json.NewEncoder(w).Encode(map[string]any{"result": map[string]any{"status": "completed"}})
	default:
		_ = json.NewEncoder(w).Encode(map[string]any{"result": map[string]any{"status": "completed"}})
	}
}
func privateTestRoot(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}
func newFactServer(t *testing.T, b *factBackend) *Server {
	t.Helper()
	qs := httptest.NewServer(http.HandlerFunc(b.handle))
	t.Cleanup(qs.Close)
	es := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(`[[0.1,0.2]]`)) }))
	t.Cleanup(es.Close)
	s := NewServer(qdrant.NewClient(qs.URL, "memory"), embeddings.NewClient(es.URL), NewCache(time.Minute), "synthetic", .97, .60, .90)
	ctx, cancel := context.WithCancel(context.Background())
	s.Start(ctx)
	t.Cleanup(func() {
		cancel()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = s.Shutdown(ctx)
	})
	return s
}
func testPoint(id string, score float64, state lifecycle.State, canonical bool) qdrant.Point {
	payload := map[string]interface{}{"text": "synthetic fact " + id, "namespace": "projects", "tags": []string{"alpha"}, "primary_tag": "alpha", "recall_count": 0}
	if state != "" {
		payload["lifecycle_state"] = string(state)
		if canonical {
			payload["canonical"] = true
		}
		if state == lifecycle.Superseded {
			payload["superseded_by"] = []string{"9"}
		}
	}
	return qdrant.Point{ID: id, Score: score, Payload: payload}
}
func storedFact(t *testing.T, s *Server, args map[string]interface{}) StoreFactResult {
	t.Helper()
	result, err := s.storeFact(context.Background(), toolRequest(args))
	if err != nil || result.IsError {
		t.Fatalf("store: %v %#v", err, result)
	}
	got, ok := result.StructuredContent.(StoreFactResult)
	if !ok {
		t.Fatalf("structured result %T", result.StructuredContent)
	}
	return got
}
func recalledFacts(t *testing.T, s *Server, args map[string]interface{}) RecallFactsResult {
	t.Helper()
	result, err := s.recallFacts(context.Background(), toolRequest(args))
	if err != nil || result.IsError {
		t.Fatalf("recall: %v %#v", err, result)
	}
	got, ok := result.StructuredContent.(RecallFactsResult)
	if !ok {
		t.Fatalf("structured result %T", result.StructuredContent)
	}
	return got
}
