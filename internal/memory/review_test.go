package memory

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Dzarlax-AI/personal-memory/internal/embeddings"
	"github.com/Dzarlax-AI/personal-memory/internal/qdrant"
	"github.com/mark3labs/mcp-go/server"
)

type reviewPoint struct {
	id      string
	vector  []float32
	payload map[string]any
}

// reviewServer serves scroll requests only: any other request fails the test,
// which pins that the tool neither writes nor embeds.
func reviewServer(t *testing.T, points []reviewPoint) (*Server, *int) {
	t.Helper()
	vectorReads := 0
	qs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/points/scroll") {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.Error(w, "unexpected", http.StatusInternalServerError)
			return
		}
		var body struct {
			WithVector bool `json:"with_vector"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		rows := make([]map[string]any, 0, len(points))
		for _, p := range points {
			row := map[string]any{"id": p.id, "payload": p.payload}
			if body.WithVector {
				row["vector"] = p.vector
			}
			rows = append(rows, row)
		}
		if body.WithVector {
			vectorReads++
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"result": map[string]any{"points": rows, "next_page_offset": nil}})
	}))
	t.Cleanup(qs.Close)
	es := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("review must not embed")
		http.Error(w, "unexpected", http.StatusInternalServerError)
	}))
	t.Cleanup(es.Close)
	return NewServer(qdrant.NewClient(qs.URL, "memory"), embeddings.NewClient(es.URL), NewCache(time.Minute), "test", .97, .60, .90), &vectorReads
}

func review(t *testing.T, s *Server, args map[string]any) (ReviewMemoryResult, string) {
	t.Helper()
	result, err := s.reviewMemory(context.Background(), toolRequest(args))
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("review failed: %+v", result.Content)
	}
	structured, ok := result.StructuredContent.(ReviewMemoryResult)
	if !ok {
		t.Fatalf("structured content type = %T", result.StructuredContent)
	}
	return structured, formatReviewResult(structured)
}

func reviewIDs(items []ReviewItem) string {
	var ids []string
	for _, item := range items {
		var pair []string
		for _, fact := range item.Facts {
			pair = append(pair, fact.PointID)
		}
		ids = append(ids, strings.Join(pair, "+"))
	}
	return strings.Join(ids, ",")
}

func reviewFixture() []reviewPoint {
	ago := func(days int) string { return time.Now().UTC().AddDate(0, 0, -days).Format(time.RFC3339) }
	date := func(days int) string { return time.Now().UTC().AddDate(0, 0, days).Format("2006-01-02") }
	return []reviewPoint{
		{"a", []float32{1, 0}, map[string]any{"text": "version 1 is live", "namespace": "projects", "tags": []string{"app"}, "primary_tag": "app", "created_at": ago(5)}},
		{"b", []float32{1, .1}, map[string]any{"text": "version 2 is live", "namespace": "projects", "tags": []string{"x", "app"}, "created_at": ago(5)}},
		{"c", []float32{0, 1}, map[string]any{"text": "old", "namespace": "work", "tags": []string{"app"}, "created_at": ago(400), "last_recalled_at": ago(200), "recall_count": 2}},
		{"d", []float32{0, -1}, map[string]any{"text": "older", "namespace": "work", "primary_tag": "w", "created_at": ago(300)}},
		{"e", []float32{-1, 0}, map[string]any{"text": "old but recalled", "namespace": "work", "primary_tag": "w", "created_at": ago(400), "last_recalled_at": ago(2)}},
		{"f", []float32{-1, -1}, map[string]any{"text": "old but permanent", "namespace": "work", "primary_tag": "w", "created_at": ago(400), "permanent": true}},
		{"g", []float32{1, 0}, map[string]any{"text": "version 1 is live until", "namespace": "projects", "created_at": ago(400), "valid_until": date(-1)}},
		{"h", []float32{-1, 1}, map[string]any{"text": "valid today", "namespace": "projects", "primary_tag": "app", "created_at": ago(1), "valid_until": date(0)}},
		{"i", []float32{1, 0}, map[string]any{"text": "replaced", "namespace": "projects", "created_at": ago(400), "lifecycle_state": "superseded", "canonical": false, "supersedes": []string{}, "superseded_by": []string{"a"}}},
		{"j", []float32{1, 0}, map[string]any{"text": "quarantined", "namespace": "projects", "created_at": ago(400), "maintenance_status": "quarantined"}},
		{"k", []float32{.5, -1}, map[string]any{"text": "no zone", "namespace": "work", "primary_tag": "w", "created_at": time.Now().UTC().AddDate(0, 0, -500).Format("2006-01-02T15:04:05.000000")}},
		{"l", []float32{-1, .3}, map[string]any{"text": "no date", "namespace": "work", "primary_tag": "w"}},
	}
}

func TestReviewMemoryKinds(t *testing.T) {
	s, _ := reviewServer(t, reviewFixture())
	for _, test := range []struct {
		args map[string]any
		want string
	}{
		{map[string]any{"kind": "similar"}, "a+b,e+l"},
		{map[string]any{"kind": "similar", "min_similarity": .97}, "a+b"},
		{map[string]any{"kind": "expired"}, "g"},
		{map[string]any{"kind": "unused"}, "k,d,c"},
		{map[string]any{"kind": "unused", "days": float64(250)}, "k,d"},
		{map[string]any{"kind": "ungrouped"}, "b,c"},
	} {
		got, _ := review(t, s, test.args)
		if reviewIDs(got.Items) != test.want || got.Total != len(got.Items) || got.Counts != nil {
			t.Fatalf("%v: got %s (total %d), want %s", test.args, reviewIDs(got.Items), got.Total, test.want)
		}
	}
	similar, text := review(t, s, map[string]any{"kind": "similar"})
	if !similar.Items[0].DifferentNumbers || similar.Items[1].DifferentNumbers || !strings.Contains(text, "numbers differ") || !strings.Contains(text, "id:a") {
		t.Fatalf("changed numbers must be marked: %s", text)
	}
	ungrouped, _ := review(t, s, map[string]any{"kind": "ungrouped"})
	if got := ungrouped.Items[0].SuggestedPrimaryTags; len(got) != 1 || got[0] != "app" {
		t.Fatalf("suggested tags = %v", got)
	}
	if got := ungrouped.Items[1].SuggestedPrimaryTags; len(got) != 0 {
		t.Fatalf("a group of another namespace must not be suggested: %v", got)
	}
}

func TestReviewMemoryCountsMatchKinds(t *testing.T) {
	s, _ := reviewServer(t, reviewFixture())
	got, text := review(t, s, nil)
	if got.Counts == nil || got.Counts.Similar == nil {
		t.Fatalf("result = %+v", got)
	}
	if *got.Counts.Similar != 2 || got.Counts.Expired != 1 || got.Counts.Unused != 3 || got.Counts.Ungrouped != 2 || got.Reviewed != 10 || len(got.Items) != 0 {
		t.Fatalf("counts = %+v, reviewed %d", *got.Counts, got.Reviewed)
	}
	if !strings.Contains(text, "similar pairs: 2") {
		t.Fatalf("text = %q", text)
	}
}

func TestReviewMemoryPages(t *testing.T) {
	s, vectorReads := reviewServer(t, reviewFixture())
	first, _ := review(t, s, map[string]any{"kind": "unused", "limit": float64(2)})
	if reviewIDs(first.Items) != "k,d" || first.NextOffset == nil || *first.NextOffset != 2 || first.Total != 3 {
		t.Fatalf("first page = %+v", first)
	}
	last, _ := review(t, s, map[string]any{"kind": "unused", "limit": float64(2), "offset": float64(2)})
	if reviewIDs(last.Items) != "c" || last.NextOffset != nil {
		t.Fatalf("last page = %+v", last)
	}
	past, _ := review(t, s, map[string]any{"kind": "unused", "offset": float64(9)})
	encoded, _ := json.Marshal(past)
	if !strings.Contains(string(encoded), `"items":[]`) {
		t.Fatalf("empty page must be an array: %s", encoded)
	}
	if *vectorReads != 0 {
		t.Fatal("vectors are needed only for similar facts")
	}
}

func TestReviewMemoryPagesManySimilarPairs(t *testing.T) {
	var points []reviewPoint
	for i := range 1000 {
		points = append(points, reviewPoint{id: fmt.Sprintf("p%05d", i), vector: []float32{1, 0}, payload: map[string]any{"text": "x", "namespace": "n"}})
	}
	s, _ := reviewServer(t, points)
	const total = 1000 * 999 / 2
	got, _ := review(t, s, map[string]any{"kind": "similar", "limit": float64(2), "offset": float64(total - 1)})
	if got.Total != total || reviewIDs(got.Items) != "p00998+p00999" || got.NextOffset != nil {
		t.Fatalf("total %d, items %s", got.Total, reviewIDs(got.Items))
	}
	vectors := make([]qdrant.ScrollPoint, len(points))
	for i, p := range points {
		vectors[i] = qdrant.ScrollPoint{ID: p.id, Vector: p.vector}
	}
	if pairs, count, err := similarPairs(context.Background(), vectors, .5, false); err != nil || count != total || pairs != nil {
		t.Fatalf("counting must not retain pairs: %d retained, count %d, err %v", len(pairs), count, err)
	}
}

func TestReviewMemoryRejectsInvalidArguments(t *testing.T) {
	s, _ := reviewServer(t, nil)
	for _, args := range []map[string]any{
		{"kind": "stale"}, {"kind": ""}, {"kind": float64(1)}, {"limit": float64(0)}, {"limit": float64(51)}, {"offset": float64(-1)},
		{"days": float64(0)}, {"days": float64(100000)}, {"min_similarity": float64(0)}, {"min_similarity": 1.1}, {"min_similarity": "high"},
	} {
		if result, err := s.reviewMemory(context.Background(), toolRequest(args)); err != nil || !result.IsError {
			t.Fatalf("%v was accepted", args)
		}
	}
}

func TestReviewMemoryDoesNotCompareTooManyFacts(t *testing.T) {
	var points []reviewPoint
	for i := range maxReviewCompared + 1 {
		points = append(points, reviewPoint{id: fmt.Sprintf("p%05d", i), payload: map[string]any{"text": "x", "namespace": "n"}})
	}
	s, vectorReads := reviewServer(t, points)
	got, text := review(t, s, nil)
	if got.Counts.Similar != nil || got.Counts.Ungrouped != len(points) || got.Note == "" || !strings.Contains(text, "not compared") {
		t.Fatalf("result = %+v", got)
	}
	if result, err := s.reviewMemory(context.Background(), toolRequest(map[string]any{"kind": "similar"})); err != nil || !result.IsError {
		t.Fatal("an incomplete comparison must be an error")
	}
	if *vectorReads != 0 {
		t.Fatal("vectors must not be loaded above the limit")
	}
}

func TestReviewMemoryIsRegisteredReadOnly(t *testing.T) {
	srv := server.NewMCPServer("test", "1.0")
	(&Server{}).RegisterTools(srv)
	tool := srv.GetTool("review_memory")
	if tool == nil || tool.Tool.Annotations.ReadOnlyHint == nil || !*tool.Tool.Annotations.ReadOnlyHint || tool.Tool.OutputSchema.Type != "object" {
		t.Fatalf("tool = %+v", tool)
	}
}
