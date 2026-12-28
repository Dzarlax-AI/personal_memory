package rag

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"unicode"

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
	// hybridMaxCopies bounds how many copies of one text are checked. More than
	// one is needed because the first copy can belong to an outdated file.
	hybridMaxCopies = 3

	matchedByMeaning = "meaning"
	matchedByWords   = "words"
)

// hybridMatch explains one hybrid result. Copies of a text share the group.
type hybridMatch struct {
	group      string
	similarity *float64
	sources    []string
}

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
func (s *Server) hybridSearch(ctx context.Context, query string, vec []float32, limit int) ([]qdrant.Point, map[string]hybridMatch, error) {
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
		return nil, nil, meaningErr
	}
	if wordsErr != nil {
		return nil, nil, fmt.Errorf("word search: %w", wordsErr)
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
			if len(group.points) < hybridMaxCopies && !slices.ContainsFunc(group.points, func(p qdrant.Point) bool { return p.ID == point.ID }) {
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
		return nil, nil, nil
	}
	fused, _, err := retrieval.FuseRankedLists(lists, retrieval.MultiListOptions{RRFConstant: hybridRRFConstant, Limit: retrieval.MaxResults})
	if err != nil {
		return nil, nil, fmt.Errorf("fuse hybrid search results: %w", err)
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

	var points []qdrant.Point
	matches := make(map[string]hybridMatch)
	for _, result := range fused[:min(len(fused), limit)] {
		group := groups[result.ID]
		for _, point := range group.points {
			points = append(points, point)
			matches[point.ID] = hybridMatch{group: group.id, similarity: group.similarity, sources: group.sources}
		}
	}
	return points, matches, nil
}

// collapseCopies keeps the first verified fragment of every group.
func collapseCopies(points []qdrant.Point, matches map[string]hybridMatch) []qdrant.Point {
	seen := make(map[string]bool, len(points))
	result := make([]qdrant.Point, 0, len(points))
	for _, point := range points {
		group := matches[point.ID].group
		if seen[group] {
			continue
		}
		seen[group] = true
		result = append(result, point)
	}
	return result
}

// copyKey ignores case, spacing and punctuation. A fragment without letters or
// digits is only equal to itself.
func copyKey(point qdrant.Point) string {
	text, _ := point.Payload["text"].(string)
	key := strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			return unicode.ToLower(r)
		}
		return -1
	}, text)
	if key == "" {
		return "id:" + point.ID
	}
	return key
}
