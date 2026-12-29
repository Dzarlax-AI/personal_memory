package memory

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Dzarlax-AI/personal-memory/internal/qdrant"
)

func TestTemporaryFactGetsConfiguredExpiry(t *testing.T) {
	inDays := func(days int) string { return time.Now().UTC().AddDate(0, 0, days).Format(utcCalendarDateLayout) }
	for name, configure := range map[string]int{"default": 0, "configured": 7} {
		t.Run(name, func(t *testing.T) {
			b := &factBackend{}
			s := newFactServer(t, b)
			days := defaultTemporaryFactDays
			if configure > 0 {
				s.ConfigureTemporaryFacts(configure)
				days = configure
			}
			before := inDays(days)
			got := storedFact(t, s, map[string]any{"fact": "PR 1 is open", "temporary": true})
			if got.ValidUntil != before && got.ValidUntil != inDays(days) { // the test may cross midnight
				t.Errorf("valid_until = %q, want %q", got.ValidUntil, before)
			}
			if b.stored.Payload["valid_until"] != got.ValidUntil {
				t.Errorf("payload = %v", b.stored.Payload)
			}
			if text := formatStoreFactResult(got); !strings.Contains(text, "valid_until: "+got.ValidUntil) {
				t.Errorf("text = %s", text)
			}
		})
	}
}

func TestOrdinaryFactHasNoExpiry(t *testing.T) {
	for name, args := range map[string]map[string]any{
		"omitted": {"fact": "a decision"},
		"false":   {"fact": "a decision", "temporary": false, "permanent": true},
	} {
		b := &factBackend{}
		got := storedFact(t, newFactServer(t, b), args)
		if _, exists := b.stored.Payload["valid_until"]; exists || got.ValidUntil != "" {
			t.Errorf("%s: expiry was set: %v", name, b.stored.Payload)
		}
	}
}

func TestDuplicateAndCollisionExplainExpiry(t *testing.T) {
	store := func(id, validUntil string) (StoreFactResult, int) {
		point := testPoint(id, .99, "", false)
		point.Payload["text"], point.Payload["valid_until"] = "Backups are being moved", validUntil
		b := &factBackend{points: []qdrant.Point{point}}
		result, err := newFactServer(t, b).storeFact(context.Background(), toolRequest(map[string]any{"fact": "Backups are moved", "namespace": "projects", "permanent": true}))
		if err != nil {
			t.Fatal(err)
		}
		return result.StructuredContent.(StoreFactResult), b.upserts
	}
	for _, date := range []string{"2020-01-01", "2099-01-01"} {
		if got, upserts := store("1", date); got.Status != "duplicate" || upserts != 0 || !strings.Contains(got.Message, date) || !strings.Contains(got.Message, "update_fact") {
			t.Errorf("duplicate does not explain the expiry: %+v", got)
		}
	}
	if got, _ := store(PointID("projects", "Backups are moved"), "2020-01-01"); got.Status != "collision" || !strings.Contains(got.Message, "2020-01-01") {
		t.Errorf("collision does not explain the expiry: %+v", got)
	}
}

func TestTemporaryFactRejectsConflicts(t *testing.T) {
	for name, args := range map[string]map[string]any{
		"permanent":   {"temporary": true, "permanent": true},
		"valid_until": {"temporary": true, "valid_until": "2099-01-01"},
		"not boolean": {"temporary": "true"},
	} {
		b := &factBackend{}
		args["fact"] = "text"
		result, err := newFactServer(t, b).storeFact(context.Background(), toolRequest(args))
		if err != nil || !result.IsError || !strings.Contains(toolResultText(t, result), "temporary") || b.upserts != 0 {
			t.Errorf("%s: result = %#v, %v, upserts = %d", name, result, err, b.upserts)
		}
	}
}
