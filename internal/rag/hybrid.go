package rag

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/Dzarlax-AI/personal-memory/internal/qdrant"
	"github.com/Dzarlax-AI/personal-memory/internal/retrieval"
)

const (
	modeHybrid = "hybrid"

	// hybridRRFConstant favours the top of each list. A larger constant lets
	// weak word matches displace answers found only by meaning, which hurts
	// questions asked in another language than the document.
	hybridRRFConstant = 2
	hybridCandidates  = 100

	matchedByMeaning = "meaning"
	matchedByWords   = "words"
)

// hybridGroup is one hybrid result: every retrieved copy of the same text.
type hybridGroup struct {
	id         string
	points     []qdrant.Point
	similarity *float64
	sources    []string
	// order keeps ties stable: meaning first, then words.
	order int
}

// hybridSearch fuses vector and word rankings. Fragments with the same text
// count once in each ranking, so copies of a file cannot fill the result.
// It returns unverified groups in rank order.
func (s *Server) hybridSearch(ctx context.Context, query string, vec []float32, limit int) ([]*hybridGroup, error) {
	var byMeaning, byWords []qdrant.Point
	var meaningErr, wordsErr error
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		byMeaning, meaningErr = s.searchChunks.Search(ctx, vec, hybridCandidates, nil, nil)
	}()
	go func() {
		defer wg.Done()
		byWords, wordsErr = s.searchWords.SearchText(ctx, "text", query, hybridCandidates)
	}()
	wg.Wait()
	if meaningErr != nil {
		return nil, meaningErr
	}
	if wordsErr != nil {
		return nil, fmt.Errorf("word search: %w", wordsErr)
	}

	groups := make(map[string]*hybridGroup)
	idByText := make(map[string]string)
	collect := func(points []qdrant.Point, source string) []string {
		var ranked []string
		inList := make(map[string]bool)
		for _, point := range points {
			key := copyKey(point)
			id, known := idByText[key]
			if !known {
				id = point.ID
				idByText[key] = id
				groups[id] = &hybridGroup{id: id, order: len(groups)}
			}
			group := groups[id]
			if !slices.ContainsFunc(group.points, func(p qdrant.Point) bool { return p.ID == point.ID }) {
				group.points = append(group.points, point)
			}
			if inList[id] {
				continue
			}
			inList[id] = true
			group.sources = append(group.sources, source)
			if source == matchedByMeaning {
				similarity := point.Score
				group.similarity = &similarity
			}
			ranked = append(ranked, id)
		}
		return ranked
	}
	lists := make([]retrieval.RankedList, 0, 2)
	for _, list := range []retrieval.RankedList{
		{Name: matchedByMeaning, IDs: collect(byMeaning, matchedByMeaning)},
		{Name: matchedByWords, IDs: collect(byWords, matchedByWords)},
	} {
		if len(list.IDs) > 0 {
			lists = append(lists, list)
		}
	}
	if len(lists) == 0 {
		return nil, nil
	}
	fused, _, err := retrieval.FuseRankedLists(lists, retrieval.MultiListOptions{RRFConstant: hybridRRFConstant, Limit: retrieval.MaxResults})
	if err != nil {
		return nil, fmt.Errorf("fuse hybrid search results: %w", err)
	}
	slices.SortStableFunc(fused, func(left, right retrieval.FusedResult) int {
		if left.RRFScore != right.RRFScore {
			if left.RRFScore > right.RRFScore {
				return -1
			}
			return 1
		}
		return groups[left.ID].order - groups[right.ID].order
	})

	top := make([]*hybridGroup, 0, min(len(fused), limit))
	for _, result := range fused[:min(len(fused), limit)] {
		top = append(top, groups[result.ID])
	}
	return top, nil
}

// verifyGroups returns one verified fragment per group in rank order, together
// with its group. The remaining copies are checked only when the first one is
// rejected, for example because it belongs to an outdated file version.
func (s *Server) verifyGroups(ctx context.Context, groups []*hybridGroup) ([]qdrant.Point, map[string]*hybridGroup, rejectedCandidates) {
	groupByPoint := make(map[string]*hybridGroup)
	verified := make(map[*hybridGroup]qdrant.Point)
	check := func(points []qdrant.Point) rejectedCandidates {
		valid, rejected := s.validateSearchCandidates(ctx, points)
		for _, point := range valid {
			group := groupByPoint[point.ID]
			if _, done := verified[group]; !done {
				verified[group] = point
			}
		}
		return rejected
	}
	var first, rest []qdrant.Point
	for _, group := range groups {
		for _, point := range group.points {
			groupByPoint[point.ID] = group
		}
		first = append(first, group.points[0])
	}
	rejected := check(first)
	for _, group := range groups {
		if _, done := verified[group]; !done {
			rest = append(rest, group.points[1:]...)
		}
	}
	if len(rest) > 0 {
		more := check(rest)
		rejected.incomplete += more.incomplete
		rejected.legacyUnverified += more.legacyUnverified
		rejected.outOfRoot += more.outOfRoot
		rejected.staleGeneration += more.staleGeneration
	}
	points := make([]qdrant.Point, 0, len(verified))
	for _, group := range groups {
		if point, ok := verified[group]; ok {
			points = append(points, point)
		}
	}
	return points, groupByPoint, rejected
}

// copyKey ignores only differences in whitespace. Case, signs and punctuation
// can carry meaning: "-100" and "+100", or "a/b.txt" and "ab.txt". A fragment
// without text is only equal to itself.
func copyKey(point qdrant.Point) string {
	text, _ := point.Payload["text"].(string)
	key := strings.Join(strings.Fields(text), " ")
	if key == "" {
		return "id:" + point.ID
	}
	return key
}
