package memory

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestRecallNoMatchThreshold(t *testing.T) {
	// The fixture's best current fact scores 0.91.
	for _, tt := range []struct {
		name      string
		threshold float64
		args      map[string]interface{}
		wantFacts int
		noMatch   bool
	}{
		{"disabled", 0, nil, 1, false},
		{"best match equals threshold", .91, nil, 1, false},
		{"weaker facts accompany a confident match", .91, map[string]interface{}{"lifecycle_mode": "history"}, 4, false},
		{"best match below threshold", .92, nil, 0, true},
		{"applies to every lifecycle mode", .92, map[string]interface{}{"lifecycle_mode": "include_all"}, 0, true},
		{"saturated window", .92, map[string]interface{}{"limit": float64(1)}, 0, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			searches := 0
			srv := newLifecycleRecallResponseServer(t, func(map[string]interface{}) { searches++ })
			srv.SetRecallNoMatchThreshold(tt.threshold)
			args := map[string]interface{}{"query": "fact", "limit": float64(10)}
			for key, value := range tt.args {
				args[key] = value
			}
			// The second call must return the same answer from the cache.
			for call := 0; call < 2; call++ {
				response, err := srv.recallFacts(context.Background(), toolRequest(args))
				if err != nil || response.IsError {
					t.Fatalf("recall failed: %#v %v", response, err)
				}
				result := response.StructuredContent.(RecallFactsResult)
				if len(result.Facts) != tt.wantFacts || result.Count != tt.wantFacts || result.NoConfidentMatch != tt.noMatch {
					t.Fatalf("call %d: facts=%d count=%d no_confident_match=%v", call, len(result.Facts), result.Count, result.NoConfidentMatch)
				}
				encoded, err := json.Marshal(result)
				if err != nil {
					t.Fatal(err)
				}
				if tt.noMatch && (result.CandidateWindowSaturated || !strings.Contains(string(encoded), `"facts":[]`)) {
					t.Fatalf("no-match result = %s", encoded)
				}
				if strings.Contains(string(encoded), "no_confident_match") != tt.noMatch {
					t.Fatalf("field presence is wrong: %s", encoded)
				}
				if strings.HasPrefix(formatRecallFactsResult(result), "No matching facts:") != tt.noMatch {
					t.Fatalf("text = %q", formatRecallFactsResult(result))
				}
			}
			if searches != 1 {
				t.Fatalf("searches = %d, want 1", searches)
			}
		})
	}
}

func TestRecallNoMatchIgnoresEmptyPool(t *testing.T) {
	if belowRecallThreshold(nil, .7) {
		t.Fatal("an empty pool is an ordinary empty result")
	}
}
