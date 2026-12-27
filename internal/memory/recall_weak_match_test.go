package memory

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestRecallWeakMatchFlagKeepsFacts(t *testing.T) {
	// The fixture's best current fact scores 0.91.
	for _, tt := range []struct {
		name      string
		threshold float64
		args      map[string]interface{}
		weak      bool
	}{
		{"disabled", 0, nil, false},
		{"best match equals threshold", .91, nil, false},
		{"weaker facts accompany a confident match", .91, map[string]interface{}{"lifecycle_mode": "history"}, false},
		{"best match below threshold", .92, nil, true},
		{"every lifecycle mode", .92, map[string]interface{}{"lifecycle_mode": "include_all"}, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			args := map[string]interface{}{"query": "fact", "limit": float64(10)}
			for key, value := range tt.args {
				args[key] = value
			}
			recall := func(srv *Server) RecallFactsResult {
				response, err := srv.recallFacts(context.Background(), toolRequest(args))
				if err != nil || response.IsError {
					t.Fatalf("recall failed: %#v %v", response, err)
				}
				return response.StructuredContent.(RecallFactsResult)
			}
			plain := recall(newLifecycleRecallResponseServer(t, nil))
			searches := 0
			srv := newLifecycleRecallResponseServer(t, func(map[string]interface{}) { searches++ })
			srv.SetRecallWeakMatchThreshold(tt.threshold)
			result := recall(srv)
			if len(result.Facts) == 0 || !reflect.DeepEqual(result.Facts, plain.Facts) || result.Count != plain.Count || result.CandidateWindowSaturated != plain.CandidateWindowSaturated {
				t.Fatalf("the flag changed the facts: %+v, want %+v", result, plain)
			}
			// The second call must return the same flag from the cache.
			for _, got := range []RecallFactsResult{result, recall(srv)} {
				encoded, err := json.Marshal(got)
				if err != nil {
					t.Fatal(err)
				}
				if got.WeakMatch != tt.weak || strings.Contains(string(encoded), "weak_match") != tt.weak {
					t.Fatalf("weak_match = %v in %s, want %v", got.WeakMatch, encoded, tt.weak)
				}
				if strings.HasPrefix(formatRecallFactsResult(got), "Weak match:") != tt.weak {
					t.Fatalf("text = %q", formatRecallFactsResult(got))
				}
			}
			if searches != 1 {
				t.Fatalf("searches = %d, want 1", searches)
			}
		})
	}
}

func TestRecallWeakMatchIgnoresEmptyPool(t *testing.T) {
	if weakRecallMatch(nil, .7) {
		t.Fatal("an empty pool is an ordinary empty result")
	}
}
