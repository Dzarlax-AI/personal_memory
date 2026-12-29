package memory

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Dzarlax-AI/personal-memory/internal/embeddings"
	"github.com/Dzarlax-AI/personal-memory/internal/qdrant"
)

func daysAgo(days int) string {
	return time.Now().UTC().AddDate(0, 0, -days).Format(time.RFC3339)
}

func TestVerificationOverdue(t *testing.T) {
	s := &Server{}
	s.ConfigureVerification(map[string]int{"work": 90, "default": 90}, map[string]int{"tech": 180})
	now := time.Date(2026, 6, 30, 12, 0, 0, 0, time.UTC)
	for name, test := range map[string]struct {
		payload map[string]any
		overdue bool
		days    int
	}{
		"past the period":            {map[string]any{"namespace": "work", "created_at": "2026-03-31T12:00:00Z"}, true, 91},
		"exactly the period":         {map[string]any{"namespace": "work", "created_at": "2026-04-01T12:00:00Z"}, false, 90},
		"half a day past the period": {map[string]any{"namespace": "work", "created_at": "2026-04-01T00:00:00Z"}, true, 90},
		"expired":                    {map[string]any{"namespace": "work", "created_at": "2020-01-01T00:00:00Z", "valid_until": "2026-06-29"}, false, 0},
		"last valid day":             {map[string]any{"namespace": "work", "created_at": "2026-03-31T12:00:00Z", "valid_until": "2026-06-30"}, true, 91},
		"missing namespace":          {map[string]any{"created_at": "2026-01-01T00:00:00"}, true, 180},
		"namespace without a period": {map[string]any{"namespace": "personal", "created_at": "2020-01-01T00:00:00Z"}, false, 0},
		"permanent":                  {map[string]any{"namespace": "work", "permanent": true, "created_at": "2020-01-01T00:00:00Z"}, false, 0},
		"permanent past its period":  {map[string]any{"namespace": "tech", "permanent": true, "created_at": "2025-12-31T12:00:00Z"}, true, 181},
		"permanent within period":    {map[string]any{"namespace": "tech", "permanent": true, "created_at": "2026-01-01T12:00:00Z"}, false, 180},
		"permanent, expired":         {map[string]any{"namespace": "tech", "permanent": true, "created_at": "2020-01-01T00:00:00Z", "valid_until": "2026-06-29"}, false, 0},
		"only permanent has period":  {map[string]any{"namespace": "tech", "created_at": "2020-01-01T00:00:00Z"}, false, 0},
		"updated recently":           {map[string]any{"namespace": "work", "created_at": "2020-01-01T00:00:00Z", "updated_at": "2026-06-20T12:00:00Z"}, false, 10},
		"verified recently":          {map[string]any{"namespace": "work", "created_at": "2020-01-01T00:00:00Z", "verified_at": "2026-06-30T14:00:00+02:00"}, false, 0},
		"old verification, new text": {map[string]any{"namespace": "work", "verified_at": "2020-01-01T00:00:00Z", "updated_at": "2026-06-20T12:00:00Z"}, false, 10},
		"future verification":        {map[string]any{"namespace": "work", "created_at": "2026-03-31T12:00:00Z", "verified_at": "2099-01-01T00:00:00Z"}, true, 91},
		"no readable date":           {map[string]any{"namespace": "work", "created_at": "yesterday"}, false, 0},
	} {
		days, overdue := s.verificationOverdue(test.payload, now)
		if overdue != test.overdue || days != test.days {
			t.Errorf("%s: got %d, %v; want %d, %v", name, days, overdue, test.days, test.overdue)
		}
	}
	if _, overdue := (&Server{}).verificationOverdue(map[string]any{"namespace": "work", "created_at": "2020-01-01T00:00:00Z"}, now); overdue {
		t.Error("facts are marked although no periods are configured")
	}
}

func TestRecallMarksFactsWithoutReordering(t *testing.T) {
	points := []map[string]any{
		{"id": 1, "score": .9, "payload": map[string]any{"text": "old", "namespace": "work", "created_at": daysAgo(200)}},
		{"id": 2, "score": .8, "payload": map[string]any{"text": "fresh", "namespace": "work", "created_at": daysAgo(5)}},
		{"id": 3, "score": .7, "payload": map[string]any{"text": "past", "namespace": "work", "created_at": daysAgo(200), "lifecycle_state": "historical"}},
	}
	qs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"result": map[string]any{"points": points}})
	}))
	defer qs.Close()
	es := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`[[0.1,0.2]]`)) }))
	defer es.Close()
	s := NewServer(qdrant.NewClient(qs.URL, "memory"), embeddings.NewClient(es.URL), NewCache(time.Minute), "test", .97, .60, .90)
	s.ConfigureVerification(map[string]int{"work": 90}, nil)

	response, err := s.recallFacts(context.Background(), toolRequest(map[string]any{"query": "q", "lifecycle_mode": "include_all"}))
	if err != nil || response.IsError {
		t.Fatalf("recall failed: %v %+v", err, response)
	}
	facts := response.StructuredContent.(RecallFactsResult).Facts
	if len(facts) != 3 || facts[0].Text != "old" {
		t.Fatalf("facts = %+v", facts)
	}
	if !facts[0].NeedsVerification || facts[0].DaysSinceConfirmed != 200 {
		t.Errorf("old fact is not marked: %+v", facts[0])
	}
	if facts[1].NeedsVerification || facts[2].NeedsVerification {
		t.Errorf("fresh or historical fact is marked: %+v", facts[1:])
	}
	if text := formatRecallFactsResult(RecallFactsResult{Facts: facts}); strings.Count(text, "[needs verification: 200 days]") != 1 {
		t.Errorf("text = %s", text)
	}
	if encoded, _ := json.Marshal(facts[1]); strings.Contains(string(encoded), "needs_verification") {
		t.Errorf("fresh fact carries the field: %s", encoded)
	}
}

func TestReviewListsUnverifiedFacts(t *testing.T) {
	payload := func(days, recalls int, extra map[string]any) map[string]any {
		result := map[string]any{"text": "fact", "namespace": "work", "created_at": daysAgo(days), "recall_count": recalls}
		for key, value := range extra {
			result[key] = value
		}
		return result
	}
	s, _ := reviewServer(t, []reviewPoint{
		{id: "1", payload: payload(100, 1, nil)},
		{id: "2", payload: payload(300, 1, nil)},
		{id: "3", payload: payload(95, 9, nil)},
		{id: "4", payload: payload(10, 50, nil)},
		{id: "5", payload: payload(300, 50, map[string]any{"valid_until": "2020-01-01"})},
		{id: "6", payload: payload(300, 50, map[string]any{"permanent": true})},
		{id: "7", payload: payload(300, 50, map[string]any{"lifecycle_state": "historical"})},
	})

	if got, text := review(t, s, nil); got.Counts.Unverified != nil || !strings.Contains(text, "unverified: not configured") {
		t.Fatalf("unconfigured counts = %+v\n%s", got.Counts, text)
	}
	if result, _ := s.reviewMemory(context.Background(), toolRequest(map[string]any{"kind": "unverified"})); !result.IsError {
		t.Fatal("unverified must fail when no periods are configured")
	}

	s.ConfigureVerification(map[string]int{"work": 90}, nil)
	if got, _ := review(t, s, nil); got.Counts.Unverified == nil || *got.Counts.Unverified != 3 {
		t.Fatalf("counts = %+v", got.Counts)
	}
	got, text := review(t, s, map[string]any{"kind": "unverified"})
	var ids []string
	for _, item := range got.Items {
		ids = append(ids, item.Facts[0].PointID)
	}
	if fmt.Sprint(ids) != "[3 2 1]" || got.Items[1].DaysSinceConfirmed != 300 {
		t.Fatalf("items = %+v", got.Items)
	}
	if !strings.Contains(text, "not confirmed for 300 days") {
		t.Errorf("text = %s", text)
	}

	s.ConfigureVerification(nil, map[string]int{"work": 180})
	got, _ = review(t, s, map[string]any{"kind": "unverified"})
	if len(got.Items) != 1 || got.Items[0].Facts[0].PointID != "6" {
		t.Fatalf("permanent items = %+v", got.Items)
	}
	if got, _ := review(t, s, nil); got.Counts.Unverified == nil || *got.Counts.Unverified != 1 {
		t.Fatalf("permanent counts = %+v", got.Counts)
	}
}

func TestVerifyFact(t *testing.T) {
	for name, test := range map[string]struct {
		payload map[string]any
		id      string
		fails   bool
		want    string
	}{
		"current":     {payload: map[string]any{"text": "f", "lifecycle_state": "current", "canonical": true, "supersedes": []string{"9"}, "provenance": map[string]any{"source": "doc"}}},
		"legacy":      {payload: map[string]any{"text": "f"}},
		"historical":  {payload: map[string]any{"text": "f", "lifecycle_state": "historical"}, want: "only valid current facts"},
		"malformed":   {payload: map[string]any{"text": "f", "lifecycle_state": "unknown"}, want: "only valid current facts"},
		"expired":     {payload: map[string]any{"text": "f", "valid_until": "2020-01-01"}, want: "expired"},
		"quarantined": {payload: map[string]any{"text": "f", "maintenance_status": "quarantined"}, want: "quarantined"},
		"missing":     {want: "no fact found"},
		"bad id":      {id: "name", want: "point_id must be"},
		"write fails": {payload: map[string]any{"text": "f"}, fails: true, want: "verify failed"},
	} {
		t.Run(name, func(t *testing.T) {
			var batch map[string]any
			qs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodGet && test.payload == nil:
					http.Error(w, `{"status":{"error":"Not found"}}`, http.StatusNotFound)
				case r.Method == http.MethodGet:
					_ = json.NewEncoder(w).Encode(map[string]any{"result": map[string]any{"id": 123, "payload": test.payload}})
				case strings.HasSuffix(r.URL.Path, "/points/batch"):
					_ = json.NewDecoder(r.Body).Decode(&batch)
					if test.fails {
						http.Error(w, "down", http.StatusInternalServerError)
						return
					}
					_, _ = w.Write([]byte(`{"status":"ok","result":[{"status":"completed"}]}`))
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
				}
			}))
			defer qs.Close()
			cache := NewCache(time.Minute)
			cache.SetRecall("cached", RecallFactsResult{})
			s := &Server{qdrant: qdrant.NewClient(qs.URL, "memory"), cache: cache}
			id := test.id
			if id == "" {
				id = "123"
			}
			result, err := s.verifyFact(context.Background(), toolRequest(map[string]any{"point_id": id}))
			if err != nil {
				t.Fatal(err)
			}
			encoded, _ := json.Marshal(result.Content)
			if result.IsError != (test.want != "") || !strings.Contains(string(encoded), test.want) {
				t.Fatalf("result = %s, want %q", encoded, test.want)
			}
			if test.want != "" && !test.fails {
				if batch != nil {
					t.Fatalf("refused verification wrote %v", batch)
				}
				return
			}
			if _, found := cache.GetRecall("cached"); found {
				t.Error("cache was not invalidated")
			}
			operations := batch["operations"].([]any)
			set := operations[0].(map[string]any)["set_payload"].(map[string]any)["payload"].(map[string]any)
			if len(operations) != 1 || len(set) != 1 || set["verified_at"] == nil {
				t.Errorf("verification changed more than verified_at: %v", batch)
			}
			// A legacy fact with only a verification date must stay current.
			test.payload["verified_at"] = set["verified_at"]
			if view := lifecycleView("123", test.payload); !view.Valid || view.State != "current" {
				t.Errorf("verified fact is not current: %+v", view)
			}
		})
	}
}

func TestVerifyFactRechecksUnderLock(t *testing.T) {
	for name, second := range map[string]map[string]any{
		"historical":  {"text": "f", "namespace": "work", "lifecycle_state": "historical"},
		"quarantined": {"text": "f", "namespace": "work", "maintenance_status": "quarantined"},
		"moved":       {"text": "f", "namespace": "tech"},
		"missing":     nil,
	} {
		t.Run(name, func(t *testing.T) {
			reads := 0
			qs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					t.Errorf("unexpected write %s", r.URL.Path)
					return
				}
				reads++
				payload := map[string]any{"text": "f", "namespace": "work"}
				if reads > 1 {
					payload = second
				}
				if payload == nil {
					http.Error(w, `{"status":{"error":"Not found"}}`, http.StatusNotFound)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"result": map[string]any{"id": 123, "payload": payload}})
			}))
			defer qs.Close()
			s := &Server{qdrant: qdrant.NewClient(qs.URL, "memory"), cache: NewCache(time.Minute)}
			result, err := s.verifyFact(context.Background(), toolRequest(map[string]any{"point_id": "123"}))
			if err != nil || !result.IsError || reads != 2 {
				t.Fatalf("err = %v, result = %+v, reads = %d", err, result, reads)
			}
		})
	}
}

func TestNeedsVerificationCoversOnlyActiveCurrentFacts(t *testing.T) {
	s := &Server{verifyAfterDays: map[string]int{"work": 90}}
	payload := func(extra map[string]interface{}) map[string]interface{} {
		result := map[string]interface{}{"text": "fact", "namespace": "work", "created_at": "2020-01-01T00:00:00Z"}
		for key, value := range extra {
			result[key] = value
		}
		return result
	}
	for name, test := range map[string]struct {
		extra map[string]interface{}
		want  bool
	}{
		"legacy current": {nil, true},
		"current":        {map[string]interface{}{"lifecycle_state": "current"}, true},
		"historical":     {map[string]interface{}{"lifecycle_state": "historical"}, false},
		"malformed":      {map[string]interface{}{"lifecycle_state": 7}, false},
		"quarantined":    {map[string]interface{}{"maintenance_status": "quarantined"}, false},
		"permanent":      {map[string]interface{}{"permanent": true}, false},
		"untracked":      {map[string]interface{}{"namespace": "personal"}, false},
	} {
		if _, got := s.NeedsVerification("1", payload(test.extra)); got != test.want {
			t.Errorf("%s: due = %t, want %t", name, got, test.want)
		}
	}
}

func TestOperationalContextMarksFactsNeedingVerification(t *testing.T) {
	old, fresh := daysAgo(200), daysAgo(1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"result":{"points":[
			{"id":"1","payload":{"text":"old permanent","namespace":"tech","permanent":true,"created_at":%[1]q}},
			{"id":"2","payload":{"text":"checked permanent","namespace":"tech","permanent":true,"created_at":%[1]q,"verified_at":%[2]q}},
			{"id":"3","payload":{"text":"old ordinary","namespace":"tech","recall_count":5,"created_at":%[1]q}},
			{"id":"4","payload":{"text":"old untracked","namespace":"personal","permanent":true,"created_at":%[1]q}}
		],"next_page_offset":null}}`, old, fresh)
	}))
	defer server.Close()

	for _, test := range []struct {
		name               string
		ordinary, standing map[string]int
		marked             []string
	}{
		{"off", nil, nil, nil},
		{"both", map[string]int{"tech": 90}, map[string]int{"tech": 180}, []string{"old permanent", "old ordinary"}},
		{"ordinary only", map[string]int{"tech": 90}, nil, []string{"old ordinary"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			srv := &Server{qdrant: qdrant.NewClient(server.URL, "memory"), cache: NewCache(time.Minute)}
			srv.ConfigureVerification(test.ordinary, test.standing)

			result, err := srv.getOperationalContext(context.Background(), toolRequest(nil))
			if err != nil || result.IsError {
				t.Fatalf("operational context failed: result=%#v err=%v", result, err)
			}
			response := httptest.NewRecorder()
			srv.OperationalContextHandler()(response, httptest.NewRequest(http.MethodGet, "/memory/operational", nil))

			for surface, text := range map[string]string{"tool": toolResultText(t, result), "http": response.Body.String()} {
				for _, fact := range []string{"old permanent", "checked permanent", "old ordinary", "old untracked"} {
					line := ""
					for _, candidate := range strings.Split(text, "\n") {
						if strings.HasSuffix(candidate, fact) {
							line = candidate
						}
					}
					if line == "" {
						t.Fatalf("%s: fact %q missing: %s", surface, fact, text)
					}
					want := slices.Contains(test.marked, fact)
					if got := strings.Contains(line, "[needs verification"); got != want {
						t.Errorf("%s: %q marked=%v, want %v: %s", surface, fact, got, want, line)
					}
					if want && !strings.Contains(line, "[needs verification: 200 days]") {
						t.Errorf("%s: %q has the wrong age: %s", surface, fact, line)
					}
				}
			}
		})
	}
}
