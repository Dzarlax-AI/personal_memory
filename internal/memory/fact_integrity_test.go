package memory

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Dzarlax-AI/personal-memory/internal/embeddings"
	"github.com/Dzarlax-AI/personal-memory/internal/qdrant"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

func TestUpdateFactValidUntil(t *testing.T) {
	const existing = "2099-01-01"
	tests := []struct {
		name    string
		value   interface{} // nil means the argument is omitted
		want    interface{}
		wantErr bool
	}{
		{name: "omitted keeps the date", want: existing},
		{name: "new date replaces it", value: "2098-05-06", want: "2098-05-06"},
		{name: "empty string removes it", value: ""},
		{name: "invalid date", value: "2098-02-30", wantErr: true},
		{name: "wrong format", value: "tomorrow", wantErr: true},
		{name: "wrong type", value: float64(2098), wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, store, target := newRelinkServer(t)
			store.points[target]["valid_until"] = existing
			args := map[string]interface{}{"point_id": target, "new_fact": "text"}
			if tt.value != nil {
				args["valid_until"] = tt.value
			}
			result, err := s.updateFact(context.Background(), toolRequest(args))
			if err != nil {
				t.Fatal(err)
			}
			if result.IsError != tt.wantErr {
				t.Fatalf("result = %s", toolResultText(t, result))
			}
			if tt.wantErr {
				if store.writes != 0 || !strings.Contains(toolResultText(t, result), "valid_until") {
					t.Fatalf("writes = %d, message = %s", store.writes, toolResultText(t, result))
				}
				return
			}
			if got := store.points[target]["valid_until"]; got != tt.want {
				t.Fatalf("valid_until = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestUpdateFactPermanent(t *testing.T) {
	s, store, target := newRelinkServer(t)
	store.points[target]["permanent"] = true
	update := func(value interface{}) *mcp.CallToolResult {
		t.Helper()
		args := map[string]interface{}{"point_id": target, "new_fact": "text", "permanent": value}
		result, err := s.updateFact(context.Background(), toolRequest(args))
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	for _, bad := range []interface{}{"true", float64(1), []interface{}{}} {
		result := update(bad)
		if !result.IsError || !strings.Contains(toolResultText(t, result), "permanent must be a boolean") || store.writes != 0 {
			t.Fatalf("permanent %v: writes = %d, result = %#v", bad, store.writes, result)
		}
	}
	if result := update(nil); result.IsError || store.points[target]["permanent"] != true {
		t.Fatalf("null changed permanent: %v", store.points[target]["permanent"])
	}
	if result := update(false); result.IsError || store.points[target]["permanent"] != false {
		t.Fatalf("permanent was not cleared: %v", store.points[target]["permanent"])
	}
}

func TestStoreAndImportRejectNonBooleanPermanentBeforeAnyRequest(t *testing.T) {
	var requests atomic.Int32
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		http.Error(w, "unexpected", http.StatusInternalServerError)
	}))
	defer backend.Close()
	s := NewServer(qdrant.NewClient(backend.URL, "memory"), embeddings.NewClient(backend.URL), NewCache(time.Minute), "u", .97, .6, .9)

	stored, err := s.storeFact(context.Background(), toolRequest(map[string]interface{}{"fact": "text", "permanent": "true"}))
	if err != nil || !stored.IsError || !strings.Contains(toolResultText(t, stored), "permanent must be a boolean") {
		t.Fatalf("store result = %#v, %v", stored, err)
	}
	imported, err := s.importFacts(context.Background(), toolRequest(map[string]interface{}{"facts": `[{"text":"text","permanent":"true"}]`}))
	if err != nil {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(imported)
	if !strings.Contains(string(encoded), `"status":"invalid"`) || !strings.Contains(string(encoded), "permanent must be a boolean") {
		t.Fatalf("import result = %s", encoded)
	}
	if requests.Load() != 0 {
		t.Fatalf("invalid input reached a backend %d times", requests.Load())
	}
}

func TestReadToolsDeclareAndNormalizeTagFilter(t *testing.T) {
	registered := server.NewMCPServer("test", "1.0")
	(&Server{}).RegisterTools(registered)
	for _, name := range []string{"recall_facts", "list_facts"} {
		tool := registered.GetTool(name)
		if tool == nil || tool.Tool.InputSchema.Properties["tags"] == nil {
			t.Errorf("%s does not declare tags", name)
		}
	}
	if tool := registered.GetTool("update_fact"); tool.Tool.InputSchema.Properties["valid_until"] == nil {
		t.Error("update_fact does not declare valid_until")
	}
	got := tagsFilter(map[string]interface{}{"tags": "a, b,,a"})
	if !reflect.DeepEqual(got, []string{"a", "b"}) {
		t.Fatalf("tags = %q", got)
	}
}

func TestRecallAnswersWhenCounterIsStopped(t *testing.T) {
	const initial = 3
	s, _ := newRecallCounterTestServer(t, initial)
	if err := s.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	args := map[string]interface{}{"query": "query", "limit": float64(1)}
	result, err := s.recallFacts(context.Background(), toolRequest(args))
	if err != nil || result.IsError {
		t.Fatalf("recall failed with a stopped counter: %#v, %v", result, err)
	}
	if got := result.StructuredContent.(RecallFactsResult).Facts[0].RecallCount; got != initial {
		t.Fatalf("recall_count = %d, want the unchanged %d", got, initial)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if result, err = s.recallFacts(ctx, toolRequest(args)); err != nil || !result.IsError {
		t.Fatalf("cancelled recall did not fail: %#v, %v", result, err)
	}
}
