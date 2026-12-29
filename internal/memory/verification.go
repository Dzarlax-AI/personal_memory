package memory

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Dzarlax-AI/personal-memory/internal/memory/lifecycle"
	"github.com/Dzarlax-AI/personal-memory/internal/qdrant"
	"github.com/mark3labs/mcp-go/mcp"
)

// maxFactClockSkew bounds how far ahead a stored date may be. A later one is a
// mistake and must not keep a fact fresh for years.
const maxFactClockSkew = 24 * time.Hour

// VerifyFactResult is the structured verify_fact response.
type VerifyFactResult struct {
	PointID    string `json:"point_id"`
	VerifiedAt string `json:"verified_at"`
}

// ConfigureVerification sets after how many days a fact of a namespace needs
// verification. Permanent facts have their own periods, because standing rules
// change more slowly. Facts of namespaces without a period never need it. Call
// it before serving.
func (s *Server) ConfigureVerification(daysByNamespace, permanentDaysByNamespace map[string]int) {
	s.verifyAfterDays = daysByNamespace
	s.verifyPermanentAfterDays = permanentDaysByNamespace
}

func (s *Server) verificationConfigured() bool {
	return len(s.verifyAfterDays) > 0 || len(s.verifyPermanentAfterDays) > 0
}

// verificationOverdue returns the days since a fact was last changed or
// verified, and whether that exceeds its period. Expired facts need a new
// expiry date first, so they are not tracked.
func (s *Server) verificationOverdue(payload map[string]interface{}, now time.Time) (int, bool) {
	periods := s.verifyAfterDays
	if permanent, _ := payload["permanent"].(bool); permanent {
		periods = s.verifyPermanentAfterDays
	}
	period, tracked := periods[NormalizeNamespace(stringFromPayload(payload["namespace"]))]
	if !tracked || factExpiredAt(payload, now) {
		return 0, false
	}
	confirmed := latestFactTime(payload, now, "created_at", "updated_at", "verified_at")
	if confirmed.IsZero() {
		return 0, false
	}
	const day = 24 * time.Hour
	elapsed := now.Sub(confirmed)
	return int(elapsed / day), elapsed > time.Duration(period)*day
}

// NeedsVerification reports the days since a stored fact was last changed or
// verified, and whether it is a valid current fact past its period. It lets the
// dashboard mark the same facts as recall_facts.
func (s *Server) NeedsVerification(pointID string, payload map[string]interface{}) (int, bool) {
	view := lifecycleView(pointID, payload)
	if !activeMemoryPayload(payload) || !view.Valid || view.State != lifecycle.Current {
		return 0, false
	}
	return s.verificationOverdue(payload, time.Now())
}

// verificationMark is the text form of needs_verification.
func verificationMark(days int) string {
	return fmt.Sprintf(" [needs verification: %d days]", days)
}

// operationalSummary describes the lifecycle of an operational fact and marks
// it when it needs verification.
func (s *Server) operationalSummary(fact lifecycleOperationalPoint, now time.Time) string {
	summary := formatLifecycleView(fact.view)
	if days, overdue := s.verificationOverdue(fact.point.Payload, now); overdue {
		summary += verificationMark(days)
	}
	return summary
}

// latestFactTime returns the newest readable date among keys, or zero.
func latestFactTime(payload map[string]interface{}, now time.Time, keys ...string) time.Time {
	var latest time.Time
	for _, key := range keys {
		at, ok := parseFactTime(stringFromPayload(payload[key]))
		if ok && at.After(latest) && !at.After(now.Add(maxFactClockSkew)) {
			latest = at
		}
	}
	return latest
}

// unverifiedFacts lists facts past their verification period. The most recalled
// come first: a mistake in them costs the most.
func (s *Server) unverifiedFacts(points []qdrant.ScrollPoint, now time.Time) []ReviewItem {
	var items []ReviewItem
	for _, point := range points {
		days, overdue := s.verificationOverdue(point.Payload, now)
		if !overdue {
			continue
		}
		items = append(items, ReviewItem{Facts: []ReviewFact{reviewFact(point)}, DaysSinceConfirmed: days})
	}
	slices.SortStableFunc(items, func(a, b ReviewItem) int {
		if a.Facts[0].RecallCount != b.Facts[0].RecallCount {
			return b.Facts[0].RecallCount - a.Facts[0].RecallCount
		}
		return b.DaysSinceConfirmed - a.DaysSinceConfirmed
	})
	return items
}

func verifyFactTool() mcp.Tool {
	return mcp.NewTool("verify_fact",
		mcp.WithDescription("Record that a current fact was checked and is still true. Changes only verified_at. Call it only after checking the fact against its source or when the user confirms it, never because the fact looks plausible. If the fact has changed, use update_fact instead."),
		mcp.WithOutputSchema[VerifyFactResult](),
		mcp.WithReadOnlyHintAnnotation(false),
		mcp.WithDestructiveHintAnnotation(false),
		mcp.WithIdempotentHintAnnotation(true),
		mcp.WithOpenWorldHintAnnotation(false),
		mcp.WithString("point_id", mcp.Description("Exact fact ID from recall_facts or review_memory"), mcp.Required()),
	)
}

func (s *Server) verifyFact(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	pointID := strings.TrimSpace(strParam(req.GetArguments(), "point_id"))
	if !validPointIDPattern.MatchString(pointID) {
		return mcp.NewToolResultError("point_id must be a numeric legacy ID or UUID"), nil
	}
	point, problem := s.verifiablePoint(ctx, pointID)
	if problem != "" {
		return mcp.NewToolResultError(problem), nil
	}
	namespace := NormalizeNamespace(stringFromPayload(point.Payload["namespace"]))
	unlockMutation := s.lockFactMutations(namespace)
	defer unlockMutation()

	// The fact may have changed while waiting for the lock.
	point, problem = s.verifiablePoint(ctx, pointID)
	if problem != "" {
		return mcp.NewToolResultError(problem), nil
	}
	if NormalizeNamespace(stringFromPayload(point.Payload["namespace"])) != namespace {
		return mcp.NewToolResultError("fact namespace changed during verification; retry"), nil
	}
	verifiedAt := nowISO()
	err := s.qdrant.ReplaceLifecyclePayload(ctx, point.ID, map[string]interface{}{"verified_at": verifiedAt}, nil)
	// A failed request may still have been applied, so the cache is dropped first.
	s.cache.Invalidate()
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("verify failed: %v", err)), nil
	}
	return mcp.NewToolResultStructured(VerifyFactResult{PointID: point.ID, VerifiedAt: verifiedAt},
		fmt.Sprintf("Verified point_id %s at %s", point.ID, verifiedAt)), nil
}

// verifiablePoint loads a fact that may be verified, or explains why it may not.
func (s *Server) verifiablePoint(ctx context.Context, pointID string) (qdrant.Point, string) {
	point, found, err := s.qdrant.Get(ctx, pointID)
	switch {
	case err != nil:
		return qdrant.Point{}, fmt.Sprintf("exact point lookup failed: %v", err)
	case !found:
		return qdrant.Point{}, fmt.Sprintf("no fact found with point_id %s", pointID)
	case !activeMemoryPayload(point.Payload):
		return qdrant.Point{}, "quarantined facts cannot be verified; restore the fact first"
	}
	view := lifecycleView(point.ID, point.Payload)
	if !view.Valid || view.State != lifecycle.Current {
		return qdrant.Point{}, "only valid current facts can be verified; use set_fact_lifecycle to change the state"
	}
	if factExpiredAt(point.Payload, time.Now()) {
		return qdrant.Point{}, "the fact has expired; change valid_until with update_fact first"
	}
	return point, ""
}
