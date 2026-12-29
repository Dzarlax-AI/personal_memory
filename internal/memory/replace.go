package memory

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Dzarlax-AI/personal-memory/internal/memory/lifecycle"
	"github.com/Dzarlax-AI/personal-memory/internal/qdrant"
	"github.com/mark3labs/mcp-go/mcp"
)

const (
	// maxReplacedFacts bounds one call: every replaced fact is read twice and
	// written once while its namespace is locked.
	maxReplacedFacts = 20
	replaceTimeout   = 30 * time.Second
)

// ReplaceFactsResult is the structured replace_facts response.
type ReplaceFactsResult struct {
	PointID     string   `json:"point_id"`
	Replaced    []string `json:"replaced"`
	NotReplaced []string `json:"not_replaced"`
	Message     string   `json:"message,omitempty"`
}

func replaceFactsTool() mcp.Tool {
	return mcp.NewTool("replace_facts",
		mcp.WithDescription("Mark stored facts as replaced by another stored fact that makes them untrue. The old facts become superseded: default recall hides them, history keeps their text and links both ways. Use it when store_fact returned a related current fact that the new one contradicts or updates. Similar facts can both be right, so compare the texts first, and ask the user when it is unclear which one is true. If the new fact is not stored yet, call store_fact with replaces instead. Safe to repeat."),
		mcp.WithOutputSchema[ReplaceFactsResult](),
		mcp.WithReadOnlyHintAnnotation(false),
		mcp.WithDestructiveHintAnnotation(false),
		mcp.WithIdempotentHintAnnotation(true),
		mcp.WithOpenWorldHintAnnotation(false),
		mcp.WithString("new_point_id", mcp.Description("Exact ID of the current fact that is true now"), mcp.Required()),
		mcp.WithArray("old_point_ids", mcp.Description("Exact IDs of the current facts it replaces"), mcp.WithStringItems(), mcp.MinItems(1), mcp.MaxItems(maxReplacedFacts), mcp.UniqueItems(true), mcp.Required()),
	)
}

func (s *Server) replaceFacts(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.GetArguments()
	newID := normalizeFactID(strParam(args, "new_point_id"))
	if !validPointIDPattern.MatchString(newID) {
		return mcp.NewToolResultError("new_point_id must be a numeric legacy ID or UUID"), nil
	}
	oldIDs, err := factIDsParam(args, "old_point_ids", newID)
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	if len(oldIDs) == 0 {
		return mcp.NewToolResultError("old_point_ids is required"), nil
	}

	replacement, problem := s.replacementFact(ctx, newID)
	if problem != "" {
		return mcp.NewToolResultError(problem), nil
	}
	unlock, old, problem := s.lockReplacedFacts(ctx, newID, oldIDs, stringFromPayload(replacement.Payload["namespace"]))
	if problem != "" {
		return mcp.NewToolResultError(problem), nil
	}
	defer unlock()
	// The fact may have changed while waiting for the lock.
	namespace := NormalizeNamespace(stringFromPayload(replacement.Payload["namespace"]))
	replacement, problem = s.replacementFact(ctx, newID)
	if problem != "" {
		return mcp.NewToolResultError(problem), nil
	}
	if NormalizeNamespace(stringFromPayload(replacement.Payload["namespace"])) != namespace {
		return mcp.NewToolResultError("fact namespace changed during replacement; retry"), nil
	}

	view := lifecycleView(replacement.ID, replacement.Payload)
	supersedes := append([]string{}, view.Supersedes...)
	for _, id := range oldIDs {
		if !slices.Contains(supersedes, id) {
			supersedes = append(supersedes, id)
		}
	}
	if len(supersedes) > maxLifecycleRelations {
		return mcp.NewToolResultError(fmt.Sprintf("a fact can supersede at most %d facts", maxLifecycleRelations)), nil
	}

	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), replaceTimeout)
	defer cancel()
	defer s.cache.Invalidate()
	if len(supersedes) > len(view.Supersedes) {
		target := view
		target.Supersedes = supersedes
		target.TransitionedAt = lifecycleTransitionedAt(view, target, nowISO())
		set, deleteKeys := lifecycleMutationPayload(target)
		if err := s.qdrant.ReplaceLifecyclePayload(ctx, replacement.ID, set, deleteKeys); err != nil {
			return mcp.NewToolResultError(fmt.Sprintf("link new fact failed, no fact was replaced; retry: %v", err)), nil
		}
	}
	result := ReplaceFactsResult{PointID: replacement.ID}
	result.Replaced, result.NotReplaced = s.supersedeFacts(ctx, replacement.ID, old)
	result.Message = notReplacedMessage(result.NotReplaced, replacement.ID)

	lines := []string{"point_id: " + result.PointID, "replaced: " + strings.Join(result.Replaced, ", ")}
	if result.Message != "" {
		lines = append(lines, "not_replaced: "+strings.Join(result.NotReplaced, ", "), "message: "+result.Message)
	}
	toolResult := mcp.NewToolResultStructured(result, strings.Join(lines, "\n"))
	toolResult.IsError = len(result.NotReplaced) > 0
	return toolResult, nil
}

// replacementFact loads the fact that is true now, or explains why it cannot
// replace anything. An expired fact would leave no visible answer.
func (s *Server) replacementFact(ctx context.Context, id string) (qdrant.Point, string) {
	point, view, problem := s.loadActiveFact(ctx, id)
	switch {
	case problem != "":
		return point, problem
	case view.State != lifecycle.Current:
		return point, fmt.Sprintf("fact %s is not current and cannot replace other facts; store a new fact with replaces instead", id)
	case factExpiredAt(point.Payload, time.Now()):
		return point, fmt.Sprintf("fact %s has expired and cannot replace other facts", id)
	}
	return point, ""
}

func (s *Server) loadActiveFact(ctx context.Context, id string) (qdrant.Point, lifecycle.View, string) {
	point, found, err := s.qdrant.Get(ctx, id)
	switch {
	case err != nil:
		return point, lifecycle.View{}, fmt.Sprintf("exact point lookup failed: %v", err)
	case !found:
		return point, lifecycle.View{}, fmt.Sprintf("no fact found with point_id %s", id)
	case !activeMemoryPayload(point.Payload):
		return point, lifecycle.View{}, fmt.Sprintf("fact %s is quarantined; restore it first", id)
	}
	view := lifecycleView(point.ID, point.Payload)
	if !view.Valid {
		return point, view, fmt.Sprintf("fact %s has invalid lifecycle metadata; correct it with set_fact_lifecycle first", id)
	}
	return point, view, ""
}

// replaceableFacts loads the facts to be replaced by newID. A fact newID already
// replaced is accepted, so a partly failed call can be repeated.
func (s *Server) replaceableFacts(ctx context.Context, newID string, ids []string) ([]qdrant.Point, string) {
	points := make([]qdrant.Point, 0, len(ids))
	for _, id := range ids {
		point, view, problem := s.loadActiveFact(ctx, id)
		if problem != "" {
			return nil, problem
		}
		done := view.State == lifecycle.Superseded && slices.Contains(view.SupersededBy, newID)
		if view.State != lifecycle.Current && !done {
			return nil, fmt.Sprintf("fact %s is %s; only current facts can be replaced", id, view.State)
		}
		if slices.Contains(view.Supersedes, newID) {
			return nil, fmt.Sprintf("fact %s already replaced %s; if the earlier value is true again, store it with replaces and different wording, for example with the date", id, newID)
		}
		points = append(points, point)
	}
	return points, ""
}

// lockReplacedFacts locks namespace and the namespaces of the facts to be
// replaced, and returns those facts as read under the lock. The caller must call
// unlock when problem is empty.
func (s *Server) lockReplacedFacts(ctx context.Context, newID string, ids []string, namespace string) (unlock func(), points []qdrant.Point, problem string) {
	points, problem = s.replaceableFacts(ctx, newID, ids)
	if problem != "" {
		return nil, nil, problem
	}
	locked := append(pointNamespaces(points), namespace)
	unlock = s.lockFactMutations(locked...)
	points, problem = s.replaceableFacts(ctx, newID, ids)
	if problem == "" && !namespacesCovered(locked, pointNamespaces(points)) {
		problem = "fact namespace changed during replacement; retry"
	}
	if problem != "" {
		unlock()
		return nil, nil, problem
	}
	return unlock, points, ""
}

func pointNamespaces(points []qdrant.Point) []string {
	namespaces := make([]string, 0, len(points)+1)
	for _, point := range points {
		namespaces = append(namespaces, NormalizeNamespace(stringFromPayload(point.Payload["namespace"])))
	}
	return namespaces
}

// supersedeFacts marks points as replaced by newID. It changes only the state,
// the canonical hint and the link, so provenance and verified_at survive. A
// failure does not stop the rest while time remains: every fact can be retried.
func (s *Server) supersedeFacts(ctx context.Context, newID string, points []qdrant.Point) (replaced, notReplaced []string) {
	replaced, notReplaced = []string{}, []string{}
	for _, point := range points {
		if lifecycleView(point.ID, point.Payload).State == lifecycle.Superseded {
			replaced = append(replaced, point.ID)
			continue
		}
		err := s.qdrant.ReplaceLifecyclePayload(ctx, point.ID, map[string]interface{}{
			"lifecycle_state":           string(lifecycle.Superseded),
			"canonical":                 false,
			"superseded_by":             []string{newID},
			"lifecycle_transitioned_at": nowISO(),
		}, nil)
		if err != nil {
			slog.Warn("replace fact failed", "point_id", point.ID, "error", err)
			notReplaced = append(notReplaced, point.ID)
			continue
		}
		replaced = append(replaced, point.ID)
	}
	return replaced, notReplaced
}

func notReplacedMessage(ids []string, newID string) string {
	if len(ids) == 0 {
		return ""
	}
	return fmt.Sprintf("the replacement of %d fact(s) is not confirmed; call replace_facts with new_point_id %s and the not_replaced IDs", len(ids), newID)
}

// normalizeFactID returns the stored form of an ID, so that "042" and "42" cannot
// pass for two facts.
func normalizeFactID(id string) string {
	id = strings.ToLower(strings.TrimSpace(id))
	if number, err := strconv.ParseUint(id, 10, 64); err == nil {
		return strconv.FormatUint(number, 10)
	}
	return id
}

// factIDsParam reads exact fact IDs. selfID is the fact that would replace them.
func factIDsParam(args map[string]interface{}, key, selfID string) ([]string, error) {
	values, err := lifecycleRelationshipParam(args, key)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(values))
	for _, value := range values {
		id := normalizeFactID(value)
		if !validPointIDPattern.MatchString(id) {
			return nil, fmt.Errorf("%s must contain numeric legacy IDs or UUIDs", key)
		}
		if id == selfID {
			return nil, fmt.Errorf("%s cannot contain the new fact itself", key)
		}
		if !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	if len(ids) > maxReplacedFacts {
		return nil, fmt.Errorf("%s must contain at most %d IDs", key, maxReplacedFacts)
	}
	return ids, nil
}

func withoutPoints(points []qdrant.Point, ids []string) []qdrant.Point {
	return slices.DeleteFunc(points, func(point qdrant.Point) bool { return slices.Contains(ids, point.ID) })
}

// relatedFactHint tells the client how to retire a related fact the new one
// makes untrue. Similarity alone never proves that, so the client decides.
func relatedFactHint(related []RelatedFactCandidate, newID string) string {
	for _, candidate := range related {
		if candidate.Lifecycle.Valid && candidate.Lifecycle.State == lifecycle.Current {
			return fmt.Sprintf("if the new fact makes a related current fact untrue, call replace_facts with new_point_id %s and its point_id; similar facts can both be right, so ask the user when it is unclear", newID)
		}
	}
	return ""
}
