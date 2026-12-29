package memory

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"
)

const (
	factA = "00000000-0000-5000-8000-00000000000a"
	factB = "00000000-0000-5000-8000-00000000000b"
	factN = "00000000-0000-5000-8000-0000000000ff"
)

// newReplaceServer stores two old facts, a legacy one in another namespace and a
// canonical verified one, and the fact that is true now.
func newReplaceServer(t *testing.T) (*Server, *relinkStore) {
	t.Helper()
	s, store, _ := newRelinkServer(t)
	store.points = map[string]map[string]interface{}{
		factA: {"text": "server is at OVH", "namespace": "tech", "recall_count": float64(3)},
		factB: {"text": "server is at Hetzner", "namespace": "projects", "permanent": true, "lifecycle_state": "current", "canonical": true, "verified_at": "2026-05-01T00:00:00Z", "provenance": map[string]interface{}{"source": "user"}},
		factN: {"text": "server is at Netcup", "namespace": "projects", "lifecycle_state": "current", "canonical": true, "supersedes": []interface{}{"7"}},
	}
	return s, store
}

func replace(t *testing.T, s *Server, newID string, oldIDs ...interface{}) (*mcp.CallToolResult, ReplaceFactsResult) {
	t.Helper()
	result, err := s.replaceFacts(context.Background(), toolRequest(map[string]interface{}{"new_point_id": newID, "old_point_ids": oldIDs}))
	if err != nil {
		t.Fatal(err)
	}
	structured, _ := result.StructuredContent.(ReplaceFactsResult)
	return result, structured
}

func assertReplaced(t *testing.T, store *relinkStore, oldID, newID string) {
	t.Helper()
	payload := store.points[oldID]
	view := lifecycleView(oldID, payload)
	if !view.Valid || view.State != "superseded" || view.Canonical || !reflect.DeepEqual(view.SupersededBy, []string{newID}) || view.TransitionedAt == "" {
		t.Errorf("fact %s was not replaced: %v", oldID, payload)
	}
}

func TestReplaceFactsLinksBothSidesAndKeepsMetadata(t *testing.T) {
	s, store := newReplaceServer(t)
	result, got := replace(t, s, strings.ToUpper(factN), factA, factB)
	if result.IsError || !reflect.DeepEqual(got.Replaced, []string{factA, factB}) || len(got.NotReplaced) != 0 {
		t.Fatalf("result = %+v %s", got, toolResultText(t, result))
	}
	assertReplaced(t, store, factA, factN)
	assertReplaced(t, store, factB, factN)
	b := store.points[factB]
	if b["text"] != "server is at Hetzner" || b["verified_at"] != "2026-05-01T00:00:00Z" || b["permanent"] != true || !reflect.DeepEqual(b["provenance"], map[string]interface{}{"source": "user"}) {
		t.Errorf("metadata of the old fact changed: %v", b)
	}
	view := lifecycleView(factN, store.points[factN])
	if !view.Valid || view.State != "current" || !view.Canonical || !reflect.DeepEqual(view.Supersedes, []string{"7", factA, factB}) {
		t.Errorf("new fact = %+v", view)
	}

	before, writes := store.snapshot(t), store.writes
	if result, got := replace(t, s, factN, factA, factB); result.IsError || len(got.Replaced) != 2 || store.writes != writes || store.snapshot(t) != before {
		t.Errorf("repeating the call changed data: %+v", got)
	}
}

func TestReplaceFactsReportsPartialFailureAndCanBeRepeated(t *testing.T) {
	s, store := newReplaceServer(t)
	store.failBatch[factA] = 1
	result, got := replace(t, s, factN, factA, factB)
	if !result.IsError || !reflect.DeepEqual(got.NotReplaced, []string{factA}) || !reflect.DeepEqual(got.Replaced, []string{factB}) || !strings.Contains(got.Message, "replace_facts") {
		t.Fatalf("result = %+v", got)
	}
	if text := toolResultText(t, result); !strings.Contains(text, "not_replaced: "+factA) {
		t.Errorf("text = %s", text)
	}
	assertReplaced(t, store, factB, factN)
	if result, _ := replace(t, s, factN, factA, factB); result.IsError {
		t.Fatalf("retry failed: %s", toolResultText(t, result))
	}
	assertReplaced(t, store, factA, factN)

	s, store = newReplaceServer(t)
	store.failBatch[factN] = 1
	before := store.snapshot(t)
	if result, _ := replace(t, s, factN, factA); !result.IsError || store.snapshot(t) != before {
		t.Error("an old fact changed although the new one could not be linked")
	}
}

func TestReplaceFactsRejectsBeforeWriting(t *testing.T) {
	many := make([]interface{}, maxReplacedFacts+1)
	for i := range many {
		many[i] = fmt.Sprint(i + 1)
	}
	for name, test := range map[string]struct {
		newID string
		old   []interface{}
		set   map[string]map[string]interface{}
		want  string
	}{
		"missing old":          {factN, []interface{}{factA, "404"}, nil, "no fact found"},
		"missing new":          {"404", []interface{}{factA}, nil, "no fact found"},
		"itself":               {factN, []interface{}{strings.ToUpper(factN)}, nil, "itself"},
		"itself, padded":       {"42", []interface{}{"042"}, nil, "itself"},
		"none":                 {factN, []interface{}{}, nil, "required"},
		"too many":             {factN, many, nil, "at most"},
		"bad ID":               {factN, []interface{}{"server"}, nil, "UUIDs"},
		"historical old":       {factN, []interface{}{factB, factA}, map[string]map[string]interface{}{factA: {"lifecycle_state": "historical"}}, "only current"},
		"replaced by another":  {factN, []interface{}{factA}, map[string]map[string]interface{}{factA: {"lifecycle_state": "superseded", "superseded_by": []interface{}{factB}}}, "only current"},
		"malformed old":        {factN, []interface{}{factA}, map[string]map[string]interface{}{factA: {"lifecycle_state": 5}}, "invalid lifecycle"},
		"quarantined old":      {factN, []interface{}{factA}, map[string]map[string]interface{}{factA: {"maintenance_status": "quarantined"}}, "quarantined"},
		"old replaces new":     {factN, []interface{}{factA}, map[string]map[string]interface{}{factA: {"lifecycle_state": "current", "supersedes": []interface{}{factN}}}, "already replaced"},
		"new is not current":   {factN, []interface{}{factA}, map[string]map[string]interface{}{factN: {"lifecycle_state": "historical", "canonical": false}}, "not current"},
		"new fact has expired": {factN, []interface{}{factA}, map[string]map[string]interface{}{factN: {"valid_until": "2020-01-01"}}, "expired"},
	} {
		s, store := newReplaceServer(t)
		for id, values := range test.set {
			for key, value := range values {
				store.points[id][key] = value
			}
		}
		before := store.snapshot(t)
		result, _ := replace(t, s, test.newID, test.old...)
		if !result.IsError || !strings.Contains(toolResultText(t, result), test.want) || store.snapshot(t) != before || store.writes != 0 {
			t.Errorf("%s: writes = %d, result = %s", name, store.writes, toolResultText(t, result))
		}
	}
}

func TestReplaceFactsHandlesNumericIDs(t *testing.T) {
	s, store := newReplaceServer(t)
	store.points["42"] = map[string]interface{}{"text": "server is at home", "namespace": "tech"}
	if result, got := replace(t, s, factN, "042", "42"); result.IsError || !reflect.DeepEqual(got.Replaced, []string{"42"}) {
		t.Fatalf("result = %+v", got)
	}
	assertReplaced(t, store, "42", factN)
}

func TestReplaceFactsLimitsRelationships(t *testing.T) {
	s, store := newReplaceServer(t)
	links := make([]interface{}, maxLifecycleRelations)
	for i := range links {
		links[i] = fmt.Sprint(i + 1)
	}
	store.points[factN]["supersedes"] = links
	if result, _ := replace(t, s, factN, factA); !result.IsError || store.writes != 0 {
		t.Fatalf("writes = %d", store.writes)
	}
}

// A request cancelled after the first write must not leave the rest undone, and
// recall must not keep serving the old answer from the cache.
func TestReplacingOutlivesCancellationAndClearsCache(t *testing.T) {
	for name, call := range map[string]func(*Server, context.Context) (*mcp.CallToolResult, error){
		"replace_facts": func(s *Server, ctx context.Context) (*mcp.CallToolResult, error) {
			return s.replaceFacts(ctx, toolRequest(map[string]interface{}{"new_point_id": factN, "old_point_ids": []interface{}{factA, factB}}))
		},
		"store_fact": func(s *Server, ctx context.Context) (*mcp.CallToolResult, error) {
			return s.storeFact(ctx, toolRequest(map[string]interface{}{"fact": "server moved", "namespace": "projects", "replaces": []interface{}{factA, factB}}))
		},
	} {
		s, store := newReplaceServer(t)
		generation := s.cache.generation
		ctx, cancel := context.WithCancel(context.Background())
		store.onBatch = func(string) { cancel() }
		result, err := call(s, ctx)
		if err != nil || result.IsError {
			t.Fatalf("%s: %v %v", name, err, result)
		}
		for _, id := range []string{factA, factB} {
			if lifecycleView(id, store.points[id]).State != "superseded" {
				t.Errorf("%s: fact %s was not replaced", name, id)
			}
		}
		if s.cache.generation == generation {
			t.Errorf("%s: cache was not invalidated", name)
		}
	}
}

func TestConcurrentReplacementsHaveOneWinner(t *testing.T) {
	s, store := newReplaceServer(t)
	other := "00000000-0000-5000-8000-0000000000fe"
	store.points[other] = map[string]interface{}{"text": "server is elsewhere", "namespace": "work", "lifecycle_state": "current"}
	var wg sync.WaitGroup
	failed := make([]bool, 2)
	for i, id := range []string{factN, other} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			result, err := s.replaceFacts(context.Background(), toolRequest(map[string]interface{}{"new_point_id": id, "old_point_ids": []interface{}{factA}}))
			failed[i] = err != nil || result.IsError
		}()
	}
	wg.Wait()
	if failed[0] == failed[1] {
		t.Fatalf("failed = %v", failed)
	}
	winner := factN
	if failed[0] {
		winner = other
	}
	assertReplaced(t, store, factA, winner)
}

func TestStoreFactReplaces(t *testing.T) {
	s, store := newReplaceServer(t)
	delete(store.points, factN)
	// The replaced fact is almost identical and must not count as a duplicate.
	store.scores = map[string]float64{factB: .99}
	got := storedFact(t, s, map[string]interface{}{"fact": "server is at Netcup", "namespace": "projects", "replaces": []interface{}{factA, factB}, "provenance_source": "user"})
	if !got.Stored || !reflect.DeepEqual(got.Replaced, []string{factA, factB}) || len(got.NotReplaced) != 0 || len(got.RelatedFacts) != 0 {
		t.Fatalf("result = %+v", got)
	}
	assertReplaced(t, store, factA, got.PointID)
	assertReplaced(t, store, factB, got.PointID)
	view := lifecycleView(got.PointID, store.points[got.PointID])
	if !view.Valid || view.State != "current" || view.Provenance == nil || !reflect.DeepEqual(view.Supersedes, []string{factA, factB}) {
		t.Errorf("new fact = %+v", view)
	}
	if text := formatStoreFactResult(got); !strings.Contains(text, "replaced: "+factA+", "+factB) {
		t.Errorf("text = %s", text)
	}
}

func TestStoreFactKeepsNewFactWhenReplacingFails(t *testing.T) {
	s, store := newReplaceServer(t)
	store.failBatch[factA] = 1
	args := map[string]interface{}{"fact": "server moved", "namespace": "projects", "replaces": []interface{}{factA, factB}}
	got := storedFact(t, s, args)
	if !got.Stored || !reflect.DeepEqual(got.NotReplaced, []string{factA}) || !strings.Contains(got.Message, got.PointID) || !strings.Contains(formatStoreFactResult(got), "not_replaced: "+factA) {
		t.Fatalf("result = %+v", got)
	}
	// Repeating store_fact cannot finish the job, so its answer names the tool that can.
	result, err := s.storeFact(context.Background(), toolRequest(map[string]interface{}{"fact": "server moved", "namespace": "projects", "replaces": []interface{}{factA}}))
	if err != nil || !result.IsError || !strings.Contains(toolResultText(t, result), "replace_facts") {
		t.Fatalf("repeat = %s", toolResultText(t, result))
	}
	if result, _ := replace(t, s, got.PointID, factA); result.IsError {
		t.Fatalf("retry = %s", toolResultText(t, result))
	}
	assertReplaced(t, store, factA, got.PointID)
}

func TestStoreFactReplacesWritesNothingWhenRefused(t *testing.T) {
	for name, test := range map[string]struct {
		args   map[string]interface{}
		scores map[string]float64
		want   string
	}{
		"missing fact":      {map[string]interface{}{"replaces": []interface{}{factA, "404"}}, nil, "nothing was stored"},
		"not current":       {map[string]interface{}{"replaces": []interface{}{factA}, "lifecycle_state": "historical"}, nil, "only a current fact"},
		"already expired":   {map[string]interface{}{"replaces": []interface{}{factA}, "valid_until": "2020-01-01"}, nil, "expired"},
		"another duplicate": {map[string]interface{}{"replaces": []interface{}{factA}}, map[string]float64{factB: .99}, "no fact was replaced"},
	} {
		s, store := newReplaceServer(t)
		store.scores = test.scores
		before := store.snapshot(t)
		test.args["fact"], test.args["namespace"] = "server moved", "projects"
		result, err := s.storeFact(context.Background(), toolRequest(test.args))
		if err != nil || !strings.Contains(toolResultText(t, result), test.want) || store.snapshot(t) != before {
			t.Errorf("%s: %s", name, toolResultText(t, result))
		}
	}
}

func TestStoreFactPointsToReplaceFactsForRelatedCurrentFacts(t *testing.T) {
	for id, want := range map[string]bool{factB: true, factA: false} {
		s, store := newReplaceServer(t)
		store.points[factA]["lifecycle_state"] = "historical"
		store.scores = map[string]float64{id: .8}
		got := storedFact(t, s, map[string]interface{}{"fact": "server moved", "namespace": "projects"})
		if strings.Contains(got.Message, "replace_facts") != want {
			t.Errorf("%s: message = %q", id, got.Message)
		}
		if store.points[id]["lifecycle_state"] == "superseded" {
			t.Errorf("%s was replaced without a request", id)
		}
	}
}

func TestStoreFactGivesNoReplaceHintForFactThatIsNotCurrent(t *testing.T) {
	for key, value := range map[string]string{"lifecycle_state": "historical", "valid_until": "2020-01-01"} {
		s, store := newReplaceServer(t)
		store.scores = map[string]float64{factB: .8}
		if got := storedFact(t, s, map[string]interface{}{"fact": "server moved", "namespace": "projects", key: value}); got.Message != "" {
			t.Errorf("%s: message = %q", key, got.Message)
		}
	}
}

func TestSupersedesAloneStillOnlyRecordsTheLink(t *testing.T) {
	s, store := newReplaceServer(t)
	got := storedFact(t, s, map[string]interface{}{"fact": "server moved", "namespace": "projects", "supersedes": []interface{}{factA}})
	if got.Replaced != nil || lifecycleView(factA, store.points[factA]).State != "current" {
		t.Errorf("supersedes changed the old fact: %+v %v", got, store.points[factA])
	}
}
