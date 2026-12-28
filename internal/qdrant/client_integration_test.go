package qdrant

import (
	"context"
	"fmt"
	"os"
	"reflect"
	"testing"
	"time"
)

// TestSearchQueryEndpointAgainstQdrant exercises the query-points REST API
// against the isolated Qdrant service used by CI. It skips when no test URL is
// configured, so ordinary unit tests never contact a Qdrant instance.
func TestSearchQueryEndpointAgainstQdrant(t *testing.T) {
	qdrantURL := os.Getenv("QDRANT_TEST_URL")
	if qdrantURL == "" {
		t.Skip("QDRANT_TEST_URL is not configured")
	}

	collection := fmt.Sprintf("eval_query_compat_%d", time.Now().UnixNano())
	client := NewClient(qdrantURL, collection)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := client.CreateCollection(ctx, 2, nil); err != nil {
		t.Fatalf("create isolated query compatibility collection: %v", err)
	}
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cleanupCancel()
		if err := client.DeleteCollection(cleanupCtx, "eval_query_compat_"); err != nil {
			t.Errorf("delete isolated query compatibility collection: %v", err)
		}
	})

	points := []struct {
		point   Point
		numeric bool
	}{
		{point: Point{ID: "42", Vector: []float32{1, 0}, Payload: map[string]any{"namespace": "projects"}}, numeric: true},
		{point: Point{ID: "11111111-1111-4111-8111-111111111111", Vector: []float32{0.8, 0.6}, Payload: map[string]any{"namespace": "projects"}}},
		{point: Point{ID: "99", Vector: []float32{1, 0}, Payload: map[string]any{"namespace": "other"}}, numeric: true},
	}
	for _, item := range points {
		if err := client.UpsertWithPointID(ctx, item.point, item.numeric); err != nil {
			t.Fatalf("upsert isolated point %q: %v", item.point.ID, err)
		}
	}
	threshold := 0.7
	got, err := client.Search(ctx, []float32{1, 0}, 2, map[string]any{
		"must": []any{map[string]any{"key": "namespace", "match": map[string]any{"value": "projects"}}},
	}, &threshold)
	if err != nil {
		t.Fatalf("query isolated collection: %v", err)
	}
	if len(got) != 2 || !reflect.DeepEqual([]string{got[0].ID, got[1].ID}, []string{"42", "11111111-1111-4111-8111-111111111111"}) {
		t.Fatalf("query points = %#v, want filtered numeric and UUID IDs in score order", got)
	}
	if got[0].Score != 1 || got[1].Score < threshold || got[0].Payload["namespace"] != "projects" || got[1].Payload["namespace"] != "projects" {
		t.Fatalf("query points lost score, threshold, or payload semantics: %#v", got)
	}
}

// TestSnapshotTimeAndRelationshipFilterAgainstQdrant pins two server behaviours
// that unit-test fakes can only assume: the snapshot creation_time format, and
// selecting only points that have relationships, with typed IDs left intact.
func TestSnapshotTimeAndRelationshipFilterAgainstQdrant(t *testing.T) {
	qdrantURL := os.Getenv("QDRANT_TEST_URL")
	if qdrantURL == "" {
		t.Skip("QDRANT_TEST_URL is not configured")
	}
	client := NewClient(qdrantURL, fmt.Sprintf("eval_query_compat_%d", time.Now().UnixNano()))
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := client.CreateCollection(ctx, 2, nil); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cleanupCancel()
		if err := client.DeleteCollection(cleanupCtx, "eval_query_compat_"); err != nil {
			t.Errorf("delete isolated collection: %v", err)
		}
	})

	if _, found, err := client.LatestSnapshotTime(ctx); err != nil || found {
		t.Fatalf("empty snapshot list: found=%v err=%v", found, err)
	}
	name, err := client.CreateSnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.DeleteSnapshot(context.Background(), name) })
	latest, found, err := client.LatestSnapshotTime(ctx)
	if err != nil || !found {
		t.Fatalf("snapshot time: found=%v err=%v", found, err)
	}
	if age := time.Since(latest); age < -time.Minute || age > time.Minute {
		t.Fatalf("snapshot age = %v; creation_time is not UTC", age)
	}

	const target, referencing, unrelated = "00000000-0000-5000-8000-000000000001", "00000000-0000-5000-8000-000000000002", "00000000-0000-5000-8000-000000000003"
	for _, point := range []Point{
		{ID: referencing, Vector: []float32{1, 0}, Payload: map[string]any{"text": "private", "superseded_by": []any{42, " " + target + " "}}},
		{ID: unrelated, Vector: []float32{0, 1}, Payload: map[string]any{"text": "other", "supersedes": []string{}}},
		{ID: target, Vector: []float32{0, 1}, Payload: map[string]any{"text": "none"}},
	} {
		if err := client.Upsert(ctx, point); err != nil {
			t.Fatal(err)
		}
	}
	points, err := client.ScrollAllWithPayload(ctx, map[string]any{"should": []map[string]any{
		{"must_not": []map[string]any{{"is_empty": map[string]any{"key": "supersedes"}}}},
		{"must_not": []map[string]any{{"is_empty": map[string]any{"key": "superseded_by"}}}},
	}}, []string{"supersedes", "superseded_by"}, false)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"superseded_by": []any{float64(42), " " + target + " "}}
	if len(points) != 1 || points[0].ID != referencing || !reflect.DeepEqual(points[0].Payload, want) {
		t.Fatalf("references = %+v", points)
	}
}

// TestWordSearchAgainstQdrant pins the BM25 text index contract: identifiers
// match, word forms merge under a stemmer, and re-creating the index is safe.
func TestWordSearchAgainstQdrant(t *testing.T) {
	qdrantURL := os.Getenv("QDRANT_TEST_URL")
	if qdrantURL == "" {
		t.Skip("QDRANT_TEST_URL is not configured")
	}
	client := NewClient(qdrantURL, fmt.Sprintf("eval_word_search_%d", time.Now().UnixNano()))
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := client.CreateCollection(ctx, 2, nil); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cleanupCancel()
		if err := client.DeleteCollection(cleanupCtx, "eval_word_search_"); err != nil {
			t.Error(err)
		}
	})
	for id, text := range map[string]string{
		"11111111-1111-4111-8111-111111111111": "Ticket ABC-1234 is open",
		"22222222-2222-4222-8222-222222222222": "План поездки",
	} {
		if err := client.Upsert(ctx, Point{ID: id, Vector: []float32{1, 0}, Payload: map[string]any{"text": text}}); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if err := client.CreateTextIndex(ctx, "text", "russian"); err != nil {
			t.Fatal(err)
		}
	}
	for query, want := range map[string]string{"ABC-1234": "11111111-1111-4111-8111-111111111111", "поездка": "22222222-2222-4222-8222-222222222222"} {
		got, err := client.SearchText(ctx, "text", query, 5)
		if err != nil || len(got) != 1 || got[0].ID != want || got[0].Score <= 0 {
			t.Fatalf("%q: got %+v, err %v", query, got, err)
		}
	}
	if got, err := client.SearchText(ctx, "text", "!!!", 5); err != nil || len(got) != 0 {
		t.Fatalf("query without words: got %+v, err %v", got, err)
	}
}
