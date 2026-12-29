package memory

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Dzarlax-AI/personal-memory/internal/embeddings"
	"github.com/Dzarlax-AI/personal-memory/internal/qdrant"
)

// relinkStore is a small stateful Qdrant fake that evaluates the relationship
// filter, so tests assert on resulting data rather than on request order.
type relinkStore struct {
	mu        sync.Mutex
	points    map[string]map[string]interface{}
	failBatch map[string]int
	failFind  bool
	onScroll  func(call int, points map[string]map[string]interface{})
	onBatch   func(pointID string)
	scrolls   int
	writes    int
	scores    map[string]float64 // search results
}

func (s *relinkStore) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
	ok := func() { _, _ = w.Write([]byte(`{"status":"ok","result":{"status":"completed"}}`)) }
	switch {
	case r.Method == http.MethodGet:
		payload, found := s.points[id]
		if !found {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"result": map[string]interface{}{"id": id, "vector": []float32{.1, .2}, "payload": payload}})
	case id == "query":
		found := []map[string]interface{}{}
		for pointID, score := range s.scores {
			found = append(found, map[string]interface{}{"id": pointID, "score": score, "payload": s.points[pointID]})
		}
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"result": map[string]interface{}{"points": found}})
	case id == "scroll":
		if s.failFind {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		s.scrolls++
		if s.onScroll != nil {
			s.onScroll(s.scrolls, s.points)
		}
		var body struct {
			Filter struct {
				Should []struct {
					MustNot []struct {
						IsEmpty struct{ Key string } `json:"is_empty"`
					} `json:"must_not"`
				}
			}
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		matched := []map[string]interface{}{}
		for pointID, payload := range s.points {
			hit := false
			for _, condition := range body.Filter.Should {
				values, _ := payload[condition.MustNot[0].IsEmpty.Key].([]interface{})
				hit = hit || len(values) > 0
			}
			if hit {
				matched = append(matched, map[string]interface{}{"id": pointID, "payload": payload})
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"result": map[string]interface{}{"points": matched}})
	case r.Method == http.MethodPut:
		s.writes++
		var body struct {
			Points []struct {
				ID      string
				Payload map[string]interface{}
			}
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		s.points[body.Points[0].ID] = body.Points[0].Payload
		ok()
	case id == "delete":
		s.writes++
		var body struct{ Points []interface{} }
		_ = json.NewDecoder(r.Body).Decode(&body)
		for _, pointID := range body.Points {
			delete(s.points, fmt.Sprint(pointID))
		}
		ok()
	case id == "batch":
		s.writes++
		var body struct {
			Operations []struct {
				SetPayload struct {
					Payload map[string]interface{}
					Points  []interface{}
				} `json:"set_payload"`
			}
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		set := body.Operations[0].SetPayload
		target := fmt.Sprint(set.Points[0])
		if s.onBatch != nil {
			s.onBatch(target)
		}
		if s.failBatch[target] > 0 {
			s.failBatch[target]--
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		for key, value := range set.Payload {
			s.points[target][key] = value
		}
		_, _ = w.Write([]byte(`{"status":"ok","result":[{"status":"completed"}]}`))
	default:
		http.Error(w, "unexpected "+r.Method+" "+r.URL.Path, http.StatusBadRequest)
	}
}

func (s *relinkStore) snapshot(t *testing.T) string {
	t.Helper()
	encoded, err := json.Marshal(s.points)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

const (
	relinkOlder       = "00000000-0000-5000-8000-000000000001"
	relinkNewer       = "00000000-0000-5000-8000-000000000002"
	relinkQuarantined = "00000000-0000-5000-8000-000000000003"
	relinkOther       = "00000000-0000-5000-8000-000000000009"
)

func newRelinkServer(t *testing.T) (*Server, *relinkStore, string) {
	t.Helper()
	target := PointID("projects", "text")
	ids := func(values ...interface{}) []interface{} { return values }
	store := &relinkStore{failBatch: map[string]int{}, points: map[string]map[string]interface{}{
		target:      {"text": "text", "namespace": "projects", "lifecycle_state": "historical", "supersedes": ids(relinkOlder)},
		relinkOlder: {"text": "older", "namespace": "projects", "recall_count": float64(3), "lifecycle_state": "superseded", "superseded_by": ids(relinkOther, target)},
		relinkNewer: {"text": "newer", "namespace": "work", "lifecycle_state": "current", "supersedes": ids(target)},
		relinkOther: {"text": "other", "namespace": "projects", "supersedes": ids("unrelated")},
	}}
	qs := httptest.NewServer(store)
	t.Cleanup(qs.Close)
	es := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`[[0.1,0.2]]`)) }))
	t.Cleanup(es.Close)
	return NewServer(qdrant.NewClient(qs.URL, "memory"), embeddings.NewClient(es.URL), NewCache(time.Minute), "u", .97, .6, .9), store, target
}

func updateText(t *testing.T, s *Server, id, text string) (string, bool) {
	t.Helper()
	result, err := s.updateFact(context.Background(), toolRequest(map[string]interface{}{"point_id": id, "new_fact": text}))
	if err != nil {
		t.Fatal(err)
	}
	return toolResultText(t, result), result.IsError
}

func TestUpdateFactMovesRelationshipsToNewPointID(t *testing.T) {
	s, store, target := newRelinkServer(t)
	text, failed := updateText(t, s, target, "text, edited")
	if failed || !strings.Contains(text, "relinked_facts: 2") {
		t.Fatalf("update result: %s", text)
	}
	updated := PointID("projects", "text, edited")
	if _, exists := store.points[target]; exists {
		t.Fatal("old point was not deleted")
	}
	if got, want := store.points[relinkOlder]["superseded_by"], []interface{}{relinkOther, updated}; !reflect.DeepEqual(got, want) {
		t.Fatalf("superseded_by = %v, want %v", got, want)
	}
	if got, want := store.points[relinkNewer]["supersedes"], []interface{}{updated}; !reflect.DeepEqual(got, want) {
		t.Fatalf("cross-namespace supersedes = %v, want %v", got, want)
	}
	if got := store.points[relinkOther]["supersedes"]; !reflect.DeepEqual(got, []interface{}{"unrelated"}) {
		t.Fatalf("unrelated relationship changed: %v", got)
	}
	if store.points[relinkOlder]["text"] != "older" || store.points[relinkOlder]["recall_count"] != float64(3) {
		t.Fatalf("unrelated payload changed: %v", store.points[relinkOlder])
	}
}

func TestUpdateFactLeavesQuarantinedReferenceAndReportsIt(t *testing.T) {
	s, store, target := newRelinkServer(t)
	store.points[relinkQuarantined] = map[string]interface{}{
		"namespace": "projects", "supersedes": []interface{}{target}, "maintenance_status": "quarantined",
		"quarantined_at": "2026-08-01T00:00:00Z", "quarantine_reason": "expired", "quarantine_batch_id": "b",
	}
	text, failed := updateText(t, s, target, "text, edited")
	if failed || !strings.Contains(text, "quarantined_facts_not_relinked: "+relinkQuarantined) {
		t.Fatalf("update result: %s", text)
	}
	if got := store.points[relinkQuarantined]["supersedes"]; !reflect.DeepEqual(got, []interface{}{target}) {
		t.Fatalf("quarantined payload changed: %v", got)
	}
}

func TestUpdateFactRelinkFailureIsUndone(t *testing.T) {
	s, store, target := newRelinkServer(t)
	before := store.snapshot(t)
	store.failBatch[relinkNewer] = 1
	text, failed := updateText(t, s, target, "text, edited")
	if !failed || !strings.Contains(text, "undone") {
		t.Fatalf("update result: %s", text)
	}
	if after := store.snapshot(t); after != before {
		t.Fatalf("failed update left changes:\nbefore %s\nafter  %s", before, after)
	}
	if text, failed := updateText(t, s, target, "text, edited"); failed {
		t.Fatalf("retry failed: %s", text)
	}
	if strings.Contains(store.snapshot(t), target) {
		t.Fatal("a relationship still references the replaced fact")
	}
}

func TestUpdateFactKeepsBothFactsWhenUndoFails(t *testing.T) {
	s, store, target := newRelinkServer(t)
	store.failBatch[relinkNewer] = 2 // the relink and its restore
	text, failed := updateText(t, s, target, "text, edited")
	updated := PointID("projects", "text, edited")
	if !failed || !strings.Contains(text, "delete neither") {
		t.Fatalf("update result: %s", text)
	}
	for _, id := range []string{target, updated} {
		if _, exists := store.points[id]; !exists {
			t.Fatalf("fact %s was deleted while it may still be referenced", id)
		}
	}
}

func TestUpdateFactWritesNothingWhenReferencesAreUncertain(t *testing.T) {
	t.Run("lookup failed", func(t *testing.T) {
		s, store, target := newRelinkServer(t)
		store.failFind = true
		if text, failed := updateText(t, s, target, "text, edited"); !failed || store.writes != 0 {
			t.Fatalf("writes=%d result=%s", store.writes, text)
		}
	})
	t.Run("reference appeared in an unlocked namespace", func(t *testing.T) {
		s, store, target := newRelinkServer(t)
		store.onScroll = func(call int, points map[string]map[string]interface{}) {
			if call == 2 {
				points[relinkQuarantined] = map[string]interface{}{"namespace": "late", "supersedes": []interface{}{target}}
			}
		}
		if text, failed := updateText(t, s, target, "text, edited"); !failed || !strings.Contains(text, "retry") || store.writes != 0 {
			t.Fatalf("writes=%d result=%s", store.writes, text)
		}
	})
}

func TestReplaceRelationshipIDDoesNotDuplicate(t *testing.T) {
	got, changed := replaceRelationshipID([]interface{}{"new", "old", "x"}, "old", "new")
	if !changed || !reflect.DeepEqual(got, []interface{}{"new", "x"}) {
		t.Fatalf("got %v changed=%v", got, changed)
	}
}

func TestMutateFactInvalidatesRecallCache(t *testing.T) {
	s, _, _ := newRelinkServer(t)
	s.cache.SetRecall("key", RecallFactsResult{})
	if err := s.MutateFact("projects", func() error {
		if s.factMutationMu[mutationStripe("projects")].TryLock() {
			t.Error("namespace was not locked")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.cache.GetRecall("key"); ok {
		t.Fatal("cache was not invalidated")
	}
}

// lifecycle.Parse accepts numeric and padded relationship IDs, so an update must
// follow those references too instead of leaving them pointing at a deleted fact.
func TestUpdateFactRelinksEveryAcceptedIDForm(t *testing.T) {
	s, store, _ := newRelinkServer(t)
	store.points = map[string]map[string]interface{}{
		"42":        {"text": "legacy", "namespace": "projects"},
		relinkOlder: {"text": "numeric", "namespace": "projects", "lifecycle_state": "superseded", "superseded_by": []interface{}{float64(7), float64(42)}},
		relinkNewer: {"text": "padded", "namespace": "work", "supersedes": []interface{}{" 42 ", "42"}},
		relinkOther: {"text": "other", "namespace": "projects", "supersedes": []interface{}{float64(420)}},
	}
	text, isError := updateText(t, s, "42", "legacy revised")
	if isError || !strings.Contains(text, "relinked_facts: 2") {
		t.Fatalf("result = %q error=%v", text, isError)
	}
	newID := PointID("projects", "legacy revised")
	if _, exists := store.points["42"]; exists {
		t.Fatal("old point still exists")
	}
	for id, want := range map[string]map[string]interface{}{
		relinkOlder: {"superseded_by": []interface{}{float64(7), newID}},
		relinkNewer: {"supersedes": []interface{}{newID}},
		relinkOther: {"supersedes": []interface{}{float64(420)}},
	} {
		for field, value := range want {
			if got := store.points[id][field]; !reflect.DeepEqual(got, value) {
				t.Errorf("%s %s = %#v, want %#v", id, field, got, value)
			}
		}
	}
}
