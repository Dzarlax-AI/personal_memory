package memory

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/Dzarlax-AI/personal-memory/internal/memory/lifecycle"
	"github.com/Dzarlax-AI/personal-memory/internal/qdrant"
	"github.com/mark3labs/mcp-go/mcp"
)

const (
	reviewSimilar    = "similar"
	reviewExpired    = "expired"
	reviewUnverified = "unverified"
	reviewUnused     = "unused"
	reviewUngrouped  = "ungrouped"

	reviewDefaultLimit = 10
	reviewMaxLimit     = 50
	reviewDefaultDays  = 90
	reviewMaxDays      = 3650
	// maxReviewCompared bounds the pairwise comparison, which grows with the
	// square of the number of facts.
	maxReviewCompared = 3000
)

var reviewKinds = []string{reviewSimilar, reviewExpired, reviewUnverified, reviewUnused, reviewUngrouped}

// ReviewFact is one fact offered for review.
type ReviewFact struct {
	PointID        string   `json:"point_id"`
	Text           string   `json:"text"`
	Namespace      string   `json:"namespace"`
	Tags           []string `json:"tags"`
	PrimaryTag     string   `json:"primary_tag,omitempty"`
	CreatedAt      string   `json:"created_at,omitempty"`
	UpdatedAt      string   `json:"updated_at,omitempty"`
	LastRecalledAt string   `json:"last_recalled_at,omitempty"`
	RecallCount    int      `json:"recall_count"`
	ValidUntil     string   `json:"valid_until,omitempty"`
	VerifiedAt     string   `json:"verified_at,omitempty"`
	Permanent      bool     `json:"permanent"`
	Canonical      bool     `json:"canonical"`
}

// ReviewItem holds one fact, or two facts for the similar kind.
type ReviewItem struct {
	Facts []ReviewFact `json:"facts"`
	// Score is the cosine similarity of a similar pair.
	Score *float64 `json:"score,omitempty"`
	// DifferentNumbers warns that a version, date or amount differs.
	DifferentNumbers bool `json:"different_numbers,omitempty"`
	// SuggestedPrimaryTags are tags of the fact that already group other facts
	// in its namespace.
	SuggestedPrimaryTags []string `json:"suggested_primary_tags,omitempty"`
	// DaysSinceConfirmed is set for the unverified kind.
	DaysSinceConfirmed int `json:"days_since_confirmed,omitempty"`
}

// ReviewCounts reports how many candidates each kind has. Similar is null when
// there are too many facts to compare, and Unverified when no verification
// periods are configured.
type ReviewCounts struct {
	Similar    *int `json:"similar"`
	Expired    int  `json:"expired"`
	Unverified *int `json:"unverified"`
	Unused     int  `json:"unused"`
	Ungrouped  int  `json:"ungrouped"`
}

// ReviewMemoryResult is the structured review_memory response.
type ReviewMemoryResult struct {
	Kind       string        `json:"kind,omitempty"`
	Reviewed   int           `json:"reviewed_facts"`
	Counts     *ReviewCounts `json:"counts,omitempty"`
	Total      int           `json:"total"`
	Items      []ReviewItem  `json:"items"`
	NextOffset *int          `json:"next_offset,omitempty"`
	Note       string        `json:"note,omitempty"`
}

type reviewOptions struct {
	kind          string
	namespace     string
	days          int
	minSimilarity float64
	limit, offset int
}

func reviewMemoryTool() mcp.Tool {
	return mcp.NewTool("review_memory",
		mcp.WithDescription("List stored facts worth cleaning up. Read-only: it never changes facts and runs no AI model. Call it without kind for counts, then with a kind for details. Use it when the user asks to check, clean up or tidy memory. Judge each candidate by its text: similar facts can both be right, and unused facts can still matter. Propose the changes to the user and apply only the confirmed ones by point_id with update_fact, replace_facts, set_fact_lifecycle or delete_fact; for unverified facts that are still true, use verify_fact."),
		mcp.WithOutputSchema[ReviewMemoryResult](),
		mcp.WithReadOnlyHintAnnotation(true),
		mcp.WithDestructiveHintAnnotation(false),
		mcp.WithIdempotentHintAnnotation(true),
		mcp.WithOpenWorldHintAnnotation(false),
		mcp.WithString("kind", mcp.Description("similar: pairs that may repeat or contradict each other; expired: past valid_until; unverified: not changed or verified within the period the operator set for the namespace, with separate periods for permanent facts, most recalled first; unused: not permanent, not changed and not recalled for a long time; ungrouped: no primary_tag. Omit for counts only"), mcp.Enum(reviewKinds...)),
		mcp.WithString("namespace", mcp.Description("Filter by namespace")),
		mcp.WithNumber("days", mcp.Description("Age in days for unused (default 90)")),
		mcp.WithNumber("min_similarity", mcp.Description("Lowest cosine similarity for similar pairs, above 0 and at most 1 (default: the server's threshold for recognising the same fact)")),
		mcp.WithNumber("limit", mcp.Description("Max items (default 10, max 50)")),
		mcp.WithNumber("offset", mcp.Description("Number of items to skip; use next_offset from the previous page")),
	)
}

func (s *Server) parseReviewOptions(args map[string]interface{}) (reviewOptions, error) {
	options := reviewOptions{kind: strParam(args, "kind"), namespace: strParam(args, "namespace"), minSimilarity: s.mutationMatchThreshold}
	if raw, exists := args["kind"]; exists && raw != nil && !slices.Contains(reviewKinds, options.kind) {
		return options, fmt.Errorf("kind must be one of: %s", strings.Join(reviewKinds, ", "))
	}
	if err := validateNamespace(options.namespace); err != nil {
		return options, err
	}
	for _, param := range []struct {
		name          string
		target        *int
		def, min, max int
	}{
		{"days", &options.days, reviewDefaultDays, 1, reviewMaxDays},
		{"limit", &options.limit, reviewDefaultLimit, 1, reviewMaxLimit},
		{"offset", &options.offset, 0, 0, math.MaxInt32},
	} {
		value, err := intParam(args, param.name, param.def)
		if err != nil {
			return options, err
		}
		if value < param.min || value > param.max {
			return options, fmt.Errorf("%s must be between %d and %d", param.name, param.min, param.max)
		}
		*param.target = value
	}
	if raw, exists := args["min_similarity"]; exists && raw != nil {
		value, ok := raw.(float64)
		if !ok || !(value > 0 && value <= 1) {
			return options, fmt.Errorf("min_similarity must be a number above 0 and at most 1")
		}
		options.minSimilarity = value
	}
	return options, nil
}

func (s *Server) reviewMemory(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	options, err := s.parseReviewOptions(req.GetArguments())
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	filters := activeMemoryFilters(s.buildFilters(nil, options.namespace))
	points, err := s.qdrant.ScrollAll(ctx, filters, false)
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("scroll failed: %v", err)), nil
	}
	if options.kind == reviewUnverified && !s.verificationConfigured() {
		return mcp.NewToolResultError("verification periods are not configured; the operator sets them with VERIFY_AFTER_DAYS or VERIFY_PERMANENT_AFTER_DAYS"), nil
	}
	points = reviewablePoints(points)
	now := time.Now().UTC()
	result := ReviewMemoryResult{Kind: options.kind, Reviewed: len(points), Items: []ReviewItem{}}

	var candidates []qdrant.ScrollPoint
	var pairs []similarPair
	similar, compared := 0, false
	if options.kind == "" || options.kind == reviewSimilar {
		unexpired := 0
		for _, point := range points {
			if !factExpiredAt(point.Payload, now) {
				unexpired++
			}
		}
		if unexpired > maxReviewCompared {
			result.Note = fmt.Sprintf("Similar facts were not compared: %d facts exceed the limit of %d. Set namespace to compare fewer.", unexpired, maxReviewCompared)
			if options.kind == reviewSimilar {
				return mcp.NewToolResultError(result.Note), nil
			}
		} else {
			// Vectors are loaded only after the size check.
			withVectors, err := s.qdrant.ScrollAll(ctx, filters, true)
			if err != nil {
				return mcp.NewToolResultError(fmt.Sprintf("scroll failed: %v", err)), nil
			}
			candidates = slices.DeleteFunc(reviewablePoints(withVectors), func(point qdrant.ScrollPoint) bool { return factExpiredAt(point.Payload, now) })
			pairs, similar, err = similarPairs(ctx, candidates, options.minSimilarity, options.kind == reviewSimilar)
			if err != nil {
				return mcp.NewToolResultError(fmt.Sprintf("comparison failed: %v", err)), nil
			}
			compared = true
		}
	}

	var items []ReviewItem
	switch options.kind {
	case reviewSimilar:
	case reviewExpired:
		items = expiredFacts(points, now)
	case reviewUnverified:
		items = s.unverifiedFacts(points, now)
	case reviewUnused:
		items = unusedFacts(points, now, options.days)
	case reviewUngrouped:
		items = ungroupedFacts(points, now)
	default:
		counts := &ReviewCounts{
			Expired:   len(expiredFacts(points, now)),
			Unused:    len(unusedFacts(points, now, options.days)),
			Ungrouped: len(ungroupedFacts(points, now)),
		}
		if s.verificationConfigured() {
			unverified := len(s.unverifiedFacts(points, now))
			counts.Unverified = &unverified
		}
		if compared {
			counts.Similar = &similar
		}
		result.Counts = counts
	}
	result.Total = len(items)
	if options.kind == reviewSimilar {
		result.Total = similar
	}
	if options.offset < result.Total {
		end := min(options.offset+options.limit, result.Total)
		if options.kind == reviewSimilar {
			for _, pair := range pairs[options.offset:end] {
				result.Items = append(result.Items, similarItem(candidates, pair))
			}
		} else {
			result.Items = items[options.offset:end]
		}
		if end < result.Total {
			result.NextOffset = &end
		}
	}
	return mcp.NewToolResultStructured(result, formatReviewResult(result)), nil
}

// reviewablePoints keeps valid current facts. Historical and superseded facts
// were already dealt with, and malformed ones belong to the maintenance CLI.
func reviewablePoints(points []qdrant.ScrollPoint) []qdrant.ScrollPoint {
	var result []qdrant.ScrollPoint
	for _, point := range activeScrollPoints(points) {
		if view := lifecycleView(point.ID, point.Payload); view.Valid && view.State == lifecycle.Current {
			result = append(result, point)
		}
	}
	slices.SortFunc(result, func(a, b qdrant.ScrollPoint) int { return cmp.Compare(a.ID, b.ID) })
	return result
}

// similarPair stays compact because a low threshold can match millions of pairs.
// Full facts are built only for the requested page.
type similarPair struct {
	left, right int32
	score       float32
}

// similarPairs returns the number of pairs at or above threshold and, when keep
// is set, the pairs themselves, most similar first.
func similarPairs(ctx context.Context, points []qdrant.ScrollPoint, threshold float64, keep bool) ([]similarPair, int, error) {
	// The collection can grow between the size check and this read.
	if len(points) > maxReviewCompared {
		return nil, 0, fmt.Errorf("more than %d facts", maxReviewCompared)
	}
	vectors := make([][]float32, len(points))
	for i, point := range points {
		vectors[i] = unitVector(point.Vector)
	}
	var pairs []similarPair
	count := 0
	for i := range points {
		if err := ctx.Err(); err != nil {
			return nil, 0, err
		}
		for j := i + 1; j < len(points); j++ {
			if len(vectors[i]) == 0 || len(vectors[i]) != len(vectors[j]) {
				continue
			}
			var dot float32
			for k, value := range vectors[i] {
				dot += value * vectors[j][k]
			}
			if float64(dot) < threshold {
				continue
			}
			count++
			if keep {
				pairs = append(pairs, similarPair{int32(i), int32(j), min(dot, 1)})
			}
		}
	}
	slices.SortFunc(pairs, func(a, b similarPair) int {
		return cmp.Or(cmp.Compare(b.score, a.score), cmp.Compare(a.left, b.left), cmp.Compare(a.right, b.right))
	})
	return pairs, count, nil
}

func similarItem(points []qdrant.ScrollPoint, pair similarPair) ReviewItem {
	left, right, score := reviewFact(points[pair.left]), reviewFact(points[pair.right]), float64(pair.score)
	return ReviewItem{Facts: []ReviewFact{left, right}, Score: &score, DifferentNumbers: !sameNumbers(left.Text, right.Text)}
}

func unitVector(vector []float32) []float32 {
	var sum float64
	for _, value := range vector {
		sum += float64(value) * float64(value)
	}
	if sum == 0 || math.IsNaN(sum) || math.IsInf(sum, 0) {
		return nil
	}
	norm := math.Sqrt(sum)
	unit := make([]float32, len(vector))
	for i, value := range vector {
		unit[i] = float32(float64(value) / norm)
	}
	return unit
}

func expiredFacts(points []qdrant.ScrollPoint, now time.Time) []ReviewItem {
	var items []ReviewItem
	for _, point := range points {
		if factExpiredAt(point.Payload, now) {
			items = append(items, ReviewItem{Facts: []ReviewFact{reviewFact(point)}})
		}
	}
	slices.SortStableFunc(items, func(a, b ReviewItem) int { return cmp.Compare(a.Facts[0].ValidUntil, b.Facts[0].ValidUntil) })
	return items
}

// unusedFacts lists facts that were neither changed nor recalled for days,
// longest unused first. Facts without a readable date are left out.
func unusedFacts(points []qdrant.ScrollPoint, now time.Time, days int) []ReviewItem {
	cutoff := now.AddDate(0, 0, -days)
	type candidate struct {
		item ReviewItem
		used time.Time
	}
	var candidates []candidate
	for _, point := range points {
		fact := reviewFact(point)
		if fact.Permanent || factExpiredAt(point.Payload, now) {
			continue
		}
		used := latestFactTime(point.Payload, now, "created_at", "updated_at", "verified_at", "last_recalled_at")
		if used.IsZero() || used.After(cutoff) {
			continue
		}
		candidates = append(candidates, candidate{ReviewItem{Facts: []ReviewFact{fact}}, used})
	}
	slices.SortStableFunc(candidates, func(a, b candidate) int { return a.used.Compare(b.used) })
	items := make([]ReviewItem, 0, len(candidates))
	for _, c := range candidates {
		items = append(items, c.item)
	}
	return items
}

// parseFactTime also accepts timestamps without a zone, which early versions
// of the service stored in UTC.
func parseFactTime(value string) (time.Time, bool) {
	for _, layout := range []string{time.RFC3339, "2006-01-02T15:04:05", "2006-01-02"} {
		if at, err := time.Parse(layout, value); err == nil {
			return at.UTC(), true
		}
	}
	return time.Time{}, false
}

func ungroupedFacts(points []qdrant.ScrollPoint, now time.Time) []ReviewItem {
	groups := make(map[string]bool)
	for _, point := range points {
		if primary := relatedCandidateString(point.Payload, "primary_tag"); primary != "" {
			groups[relatedCandidateString(point.Payload, "namespace")+"\x00"+primary] = true
		}
	}
	var items []ReviewItem
	for _, point := range points {
		fact := reviewFact(point)
		if fact.PrimaryTag != "" || factExpiredAt(point.Payload, now) {
			continue
		}
		item := ReviewItem{Facts: []ReviewFact{fact}}
		for _, tag := range fact.Tags {
			if groups[fact.Namespace+"\x00"+tag] {
				item.SuggestedPrimaryTags = append(item.SuggestedPrimaryTags, tag)
			}
		}
		items = append(items, item)
	}
	slices.SortStableFunc(items, func(a, b ReviewItem) int {
		return cmp.Or(cmp.Compare(a.Facts[0].Namespace, b.Facts[0].Namespace), slices.Compare(a.SuggestedPrimaryTags, b.SuggestedPrimaryTags))
	})
	return items
}

func reviewFact(point qdrant.ScrollPoint) ReviewFact {
	fact := ReviewFact{
		PointID:        point.ID,
		Text:           relatedCandidateString(point.Payload, "text"),
		Namespace:      relatedCandidateString(point.Payload, "namespace"),
		Tags:           relatedCandidateTags(point.Payload["tags"]),
		PrimaryTag:     relatedCandidateString(point.Payload, "primary_tag"),
		CreatedAt:      relatedCandidateString(point.Payload, "created_at"),
		UpdatedAt:      relatedCandidateString(point.Payload, "updated_at"),
		LastRecalledAt: relatedCandidateString(point.Payload, "last_recalled_at"),
		ValidUntil:     relatedCandidateString(point.Payload, "valid_until"),
		VerifiedAt:     relatedCandidateString(point.Payload, "verified_at"),
		Canonical:      lifecycleView(point.ID, point.Payload).Canonical,
	}
	fact.Permanent, _ = point.Payload["permanent"].(bool)
	if count, ok := point.Payload["recall_count"].(float64); ok {
		fact.RecallCount = int(count)
	}
	return fact
}

func formatReviewResult(result ReviewMemoryResult) string {
	var b strings.Builder
	if result.Counts != nil {
		unverified := "not configured"
		if result.Counts.Unverified != nil {
			unverified = fmt.Sprint(*result.Counts.Unverified)
		}
		similar := "not compared"
		if result.Counts.Similar != nil {
			similar = fmt.Sprint(*result.Counts.Similar)
		}
		fmt.Fprintf(&b, "reviewed facts: %d\nsimilar pairs: %s\nexpired: %d\nunverified: %s\nunused: %d\nungrouped: %d", result.Reviewed, similar, result.Counts.Expired, unverified, result.Counts.Unused, result.Counts.Ungrouped)
		if result.Note != "" {
			b.WriteString("\n" + result.Note)
		}
		return b.String()
	}
	fmt.Fprintf(&b, "%s: %d of %d", result.Kind, len(result.Items), result.Total)
	if result.NextOffset != nil {
		fmt.Fprintf(&b, ", next_offset: %d", *result.NextOffset)
	}
	for i, item := range result.Items {
		fmt.Fprintf(&b, "\n\n%d.", i+1)
		if item.Score != nil {
			fmt.Fprintf(&b, " similarity %.3f", *item.Score)
		}
		if item.DifferentNumbers {
			b.WriteString(" (numbers differ)")
		}
		if item.DaysSinceConfirmed > 0 {
			fmt.Fprintf(&b, " not confirmed for %d days", item.DaysSinceConfirmed)
		}
		if len(item.SuggestedPrimaryTags) > 0 {
			fmt.Fprintf(&b, " suggested primary_tag: %s", strings.Join(item.SuggestedPrimaryTags, ", "))
		}
		for _, fact := range item.Facts {
			fmt.Fprintf(&b, "\n- id:%s ns:%s %s%s created:%s recalls:%d", fact.PointID, fact.Namespace, formatTagsList(fact.Tags), formatPrimaryTag(fact.PrimaryTag), fact.CreatedAt, fact.RecallCount)
			for _, extra := range []struct{ name, value string }{{"updated", fact.UpdatedAt}, {"verified", fact.VerifiedAt}, {"last_recalled", fact.LastRecalledAt}, {"valid_until", fact.ValidUntil}} {
				if extra.value != "" {
					fmt.Fprintf(&b, " %s:%s", extra.name, extra.value)
				}
			}
			if fact.Permanent {
				b.WriteString(" [permanent]")
			}
			if fact.Canonical {
				b.WriteString(" [canonical]")
			}
			b.WriteString("\n  " + fact.Text)
		}
	}
	return b.String()
}
