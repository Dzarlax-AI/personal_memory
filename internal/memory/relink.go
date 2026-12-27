package memory

import (
	"context"
	"fmt"
	"strings"

	"github.com/Dzarlax-AI/personal-memory/internal/memory/lifecycle"
	"github.com/Dzarlax-AI/personal-memory/internal/qdrant"
)

var relationshipFields = []string{"supersedes", "superseded_by"}

// relinkPayloadFields is everything needed to lock, classify, and rewrite a
// referencing fact. Fact text is deliberately not loaded.
var relinkPayloadFields = []string{
	"namespace", "supersedes", "superseded_by",
	"maintenance_status", "quarantined_at", "quarantine_reason", "quarantine_batch_id",
}

type relinkMutation struct {
	pointID string
	set     map[string]interface{}
}

type relinkPlan struct {
	mutations []relinkMutation
	// quarantined facts keep the old ID: their payload is bound to a maintenance
	// manifest fingerprint, and changing it would make them unrestorable.
	quarantined []string
}

// factReferences returns every fact, in any namespace, whose lifecycle
// relationships mention pointID.
//
// Stored relationship IDs may be strings, padded strings, or legacy numbers, and
// a Qdrant value match is exact and typed. So the filter only selects facts that
// have relationships at all, and IDs are compared here in normalized form.
func (s *Server) factReferences(ctx context.Context, pointID string) ([]qdrant.ScrollPoint, error) {
	should := make([]map[string]interface{}, 0, len(relationshipFields))
	for _, field := range relationshipFields {
		should = append(should, map[string]interface{}{
			"must_not": []map[string]interface{}{{"is_empty": map[string]interface{}{"key": field}}},
		})
	}
	points, err := s.qdrant.ScrollAllWithPayload(ctx, map[string]interface{}{"should": should}, relinkPayloadFields, false)
	if err != nil {
		return nil, err
	}
	references := points[:0]
	for _, point := range points {
		if point.ID != pointID && mentionsPoint(point.Payload, pointID) {
			references = append(references, point)
		}
	}
	return references, nil
}

func mentionsPoint(payload map[string]interface{}, pointID string) bool {
	for _, field := range relationshipFields {
		values, _ := payload[field].([]interface{})
		for _, value := range values {
			if id, err := lifecycle.NormalizePointID(value); err == nil && id == pointID {
				return true
			}
		}
	}
	return false
}

func referenceNamespaces(references []qdrant.ScrollPoint) []string {
	namespaces := make([]string, 0, len(references))
	for _, point := range references {
		namespaces = append(namespaces, NormalizeNamespace(stringFromPayload(point.Payload["namespace"])))
	}
	return namespaces
}

func namespacesCovered(locked, needed []string) bool {
	have := make(map[string]struct{}, len(locked))
	for _, namespace := range locked {
		have[NormalizeNamespace(namespace)] = struct{}{}
	}
	for _, namespace := range needed {
		if _, ok := have[NormalizeNamespace(namespace)]; !ok {
			return false
		}
	}
	return true
}

func planRelink(references []qdrant.ScrollPoint, oldID, newID string) relinkPlan {
	var plan relinkPlan
	for _, point := range references {
		set := make(map[string]interface{}, len(relationshipFields))
		for _, field := range relationshipFields {
			if ids, changed := replaceRelationshipID(point.Payload[field], oldID, newID); changed {
				set[field] = ids
			}
		}
		if len(set) == 0 {
			continue
		}
		if !activeMemoryPayload(point.Payload) {
			plan.quarantined = append(plan.quarantined, point.ID)
			continue
		}
		plan.mutations = append(plan.mutations, relinkMutation{pointID: point.ID, set: set})
	}
	return plan
}

// replaceRelationshipID swaps oldID for newID in place, preserving order and any
// unrelated entries, and never introduces a duplicate.
func replaceRelationshipID(raw interface{}, oldID, newID string) ([]interface{}, bool) {
	values, ok := raw.([]interface{})
	if !ok {
		return nil, false
	}
	changed, hasNew := false, false
	result := make([]interface{}, 0, len(values))
	for _, value := range values {
		id, err := lifecycle.NormalizePointID(value)
		if err == nil && id == oldID {
			changed = true
			value, id = newID, newID
		}
		if err == nil && id == newID {
			if hasNew {
				continue
			}
			hasNew = true
		}
		result = append(result, value)
	}
	return result, changed
}

// applyRelink is idempotent: repeating it after a partial failure converges.
func (s *Server) applyRelink(ctx context.Context, plan relinkPlan) error {
	for _, mutation := range plan.mutations {
		if err := s.qdrant.ReplaceLifecyclePayload(ctx, mutation.pointID, mutation.set, nil); err != nil {
			return fmt.Errorf("relink fact %s: %w", mutation.pointID, err)
		}
	}
	return nil
}

func (p relinkPlan) summary() string {
	summary := ""
	if len(p.mutations) > 0 {
		summary += fmt.Sprintf("\nrelinked_facts: %d", len(p.mutations))
	}
	if len(p.quarantined) > 0 {
		summary += "\nquarantined_facts_not_relinked: " + strings.Join(p.quarantined, ", ")
	}
	return summary
}
