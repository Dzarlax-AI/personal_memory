package rag

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/Dzarlax-AI/personal-memory/internal/config"
	"github.com/Dzarlax-AI/personal-memory/internal/qdrant"
	"github.com/mark3labs/mcp-go/mcp"
)

type fakeTextSearcher struct {
	points []qdrant.Point
	err    error
}

func (f fakeTextSearcher) SearchText(_ context.Context, field, _ string, _ int) ([]qdrant.Point, error) {
	if field != "text" {
		return nil, errors.New("unexpected field")
	}
	return f.points, f.err
}

type hybridRow struct {
	Score     *float64 `json:"score"`
	Text      string   `json:"text"`
	FilePath  string   `json:"file_path"`
	MatchedBy []string `json:"matched_by"`
}

func hybridPoint(id, text, file string, score float64) qdrant.Point {
	return qdrant.Point{ID: id, Score: score, Payload: searchPayload(text, "/docs/"+file, "", "g")}
}

func hybridServer(meaning, words []qdrant.Point, wordsErr error) *Server {
	validator := sealedSearchValidator{}
	for _, point := range append(append([]qdrant.Point(nil), meaning...), words...) {
		validator[point.Payload["file_path"].(string)+"\x00g"] = point
	}
	return &Server{
		cfg:            &config.Config{RAGDocumentsDir: "/docs", RAGSearchMode: modeHybrid},
		queryEmbed:     fakeQueryEmbedder{},
		searchChunks:   fakePointSearcher{search: func(map[string]any) []qdrant.Point { return meaning }},
		searchWords:    fakeTextSearcher{points: words, err: wordsErr},
		validateChunks: validator,
	}
}

func searchHybrid(t *testing.T, s *Server, args map[string]any) (*mcp.CallToolResult, []hybridRow) {
	t.Helper()
	request := mcp.CallToolRequest{}
	request.Params.Arguments = args
	result, err := s.handleSearchDocuments(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		return result, nil
	}
	var rows []hybridRow
	if err := json.Unmarshal([]byte(ragToolResultText(t, result)), &rows); err != nil {
		t.Fatal(err)
	}
	return result, rows
}

func TestHybridSearchFusesMeaningAndWords(t *testing.T) {
	meaning := []qdrant.Point{hybridPoint("a", "trip plan", "a.md", .8), hybridPoint("b", "ticket ABC-1 status", "b.md", .7)}
	words := []qdrant.Point{hybridPoint("b", "ticket ABC-1 status", "b.md", 9), hybridPoint("c", "ABC-1 archive", "c.md", 5)}
	_, rows := searchHybrid(t, hybridServer(meaning, words, nil), map[string]any{"query": "ABC-1"})
	if len(rows) != 3 || rows[0].FilePath != "b.md" || rows[1].FilePath != "a.md" || rows[2].FilePath != "c.md" {
		t.Fatalf("rows = %+v", rows)
	}
	if strings.Join(rows[0].MatchedBy, ",") != "meaning,words" || rows[0].Score == nil || *rows[0].Score != .7 {
		t.Fatalf("fused row must keep the similarity score: %+v", rows[0])
	}
	if rows[2].Score != nil || strings.Join(rows[2].MatchedBy, ",") != "words" {
		t.Fatalf("word-only row must not report a similarity: %+v", rows[2])
	}
}

func TestHybridSearchPrefersMeaningOnEqualRank(t *testing.T) {
	_, rows := searchHybrid(t, hybridServer(
		[]qdrant.Point{hybridPoint("z", "by meaning", "z.md", .8)},
		[]qdrant.Point{hybridPoint("a", "by words", "a.md", 3)}, nil), map[string]any{"query": "q"})
	if len(rows) != 2 || rows[0].FilePath != "z.md" {
		t.Fatalf("rows = %+v", rows)
	}
}

func TestHybridSearchShowsCopiesOnce(t *testing.T) {
	meaning := []qdrant.Point{
		hybridPoint("a", "Same text.", "a.md", .9), hybridPoint("b", "Same\n text. ", "b.md", .9),
		hybridPoint("c", "other", "c.md", .5),
	}
	_, rows := searchHybrid(t, hybridServer(meaning, nil, nil), map[string]any{"query": "q", "limit": float64(2)})
	if len(rows) != 2 || rows[0].FilePath != "a.md" || rows[1].FilePath != "c.md" {
		t.Fatalf("copies must leave room for other results: %+v", rows)
	}
}

func TestHybridSearchKeepsTextsThatDifferInSymbols(t *testing.T) {
	texts := []string{"Balance: -100 USD", "Balance: +100 USD", "Path: a/b.txt", "Path: ab.txt", "Path: AB.txt", "rate 1.5", "rate 15", "a b", "ab"}
	var meaning []qdrant.Point
	for i, text := range texts {
		id := string(rune('a' + i))
		meaning = append(meaning, hybridPoint(id, text, id+".md", .9-float64(i)/100))
	}
	_, rows := searchHybrid(t, hybridServer(meaning, nil, nil), map[string]any{"query": "q", "limit": float64(len(texts))})
	if len(rows) != len(texts) {
		t.Fatalf("got %d rows, want %d: %+v", len(rows), len(texts), rows)
	}
}

func TestHybridSearchUsesAnotherCopyWhenEarlierOnesAreUnverified(t *testing.T) {
	var meaning []qdrant.Point
	for _, id := range []string{"a", "b", "c", "d", "e"} {
		meaning = append(meaning, hybridPoint(id, "same text", id+".md", .9))
	}
	s := hybridServer(meaning, nil, nil)
	for _, id := range []string{"a", "b", "c", "d"} {
		delete(s.validateChunks.(sealedSearchValidator), "/docs/"+id+".md\x00g")
	}
	groups, err := s.hybridSearch(context.Background(), "q", nil, 1)
	if err != nil {
		t.Fatal(err)
	}
	if got, _, rejected := s.verifyGroups(context.Background(), groups); len(got) != 1 || got[0].ID != "e" || rejected.incomplete != 4 {
		t.Fatalf("got %+v, rejected %+v", got, rejected)
	}
}

func TestHybridSearchReportsWordSearchFailure(t *testing.T) {
	result, _ := searchHybrid(t, hybridServer([]qdrant.Point{hybridPoint("a", "x", "a.md", .9)}, nil, errors.New("no index")), map[string]any{"query": "q"})
	if !result.IsError {
		t.Fatal("a failed word search must not look like a complete result")
	}
}

func TestHybridModeRequiresConfiguration(t *testing.T) {
	s := hybridServer(nil, nil, nil)
	s.cfg.RAGSearchMode = "flat"
	if result, _ := searchHybrid(t, s, map[string]any{"query": "q", "mode": modeHybrid}); !result.IsError {
		t.Fatal("hybrid must be refused without a word index")
	}
}

func TestMergeShortChunks(t *testing.T) {
	long := "This paragraph has enough letters to answer something."
	for _, test := range []struct {
		name string
		in   []string
		max  int
		want []string
	}{
		{"heading joins the next chunk", []string{"# Decisions", "## Billing\n" + long}, 500, []string{"# Decisions\n\n## Billing\n" + long}},
		{"short fact is kept", []string{"## Shoes\nSize 43", long}, 500, []string{"## Shoes\nSize 43\n\n" + long}},
		{"last short chunk joins the previous one", []string{long, "Okay."}, 500, []string{long + "\n\nOkay."}},
		{"only a heading", []string{"# Title"}, 500, []string{"# Title"}},
		{"no letters", []string{"---", long, "| --- | --- |"}, 500, []string{long}},
		{"comments are not body", []string{"<!-- generated block marker -->", long}, 500, []string{"<!-- generated block marker -->\n\n" + long}},
		{"no room", []string{"# Title", long, "Okay."}, len(long), []string{"# Title", long, "Okay."}},
		{"empty heading keeps the next line", []string{"#\n" + long, "Next. " + long}, 500, []string{"#\n" + long, "Next. " + long}},
		{"split letters", []string{"\xe6\xbc", "\xa2"}, 2, []string{"\xe6\xbc", "\xa2"}},
		{"chain", []string{"# A", "## B", "### C\n" + long}, 500, []string{"# A\n\n## B\n\n### C\n" + long}},
	} {
		t.Run(test.name, func(t *testing.T) {
			var in []chunkResult
			for _, text := range test.in {
				in = append(in, chunkResult{text: text})
			}
			var got []string
			for _, c := range mergeShortChunks(in, test.max) {
				if len(c.text) > test.max {
					t.Fatalf("chunk exceeds %d bytes: %q", test.max, c.text)
				}
				got = append(got, c.text)
			}
			if strings.Join(got, "\x00") != strings.Join(test.want, "\x00") {
				t.Fatalf("got %q, want %q", got, test.want)
			}
		})
	}
}

func TestMergeShortChunksChangesLayout(t *testing.T) {
	plain := NewConfiguredIndexer(nil, nil, nil, &config.Config{RAGChunkMaxBytes: 1500})
	merged := NewConfiguredIndexer(nil, nil, nil, &config.Config{RAGChunkMaxBytes: 1500, RAGMergeShortChunks: true})
	if plain.layout() != chunkLayout(1500) || merged.layout() == plain.layout() {
		t.Fatalf("layouts: %q, %q", plain.layout(), merged.layout())
	}
}
