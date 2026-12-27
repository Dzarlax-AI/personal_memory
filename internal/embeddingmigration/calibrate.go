package embeddingmigration

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/Dzarlax-AI/personal-memory/internal/embeddingidentity"
	"github.com/Dzarlax-AI/personal-memory/internal/embeddings"
	"github.com/Dzarlax-AI/personal-memory/internal/memory/maintenance"
	"github.com/Dzarlax-AI/personal-memory/internal/qdrant"
)

// Calibration rules are shares and model behavior, not similarity values, so the
// same rules apply to models with different similarity scales.
const (
	calibrationVersion   = 1
	calibrationMinFacts  = 200
	calibrationMaxPaired = 2000
	calibrationSamples   = 300

	relatedPairQuantile   = 0.995 // the closest 0.5% of fact pairs are related
	vizPairQuantile       = 0.997 // the closest 0.3% of fact pairs form graph edges
	dedupEditQuantile     = 0.01  // 99% of punctuation-only edits stay duplicates
	mutationWrongQuantile = 0.99  // at most 1% of absent facts would match another
	mutationOwnQuantile   = 0.05  // while 95% of facts are found by their own text

	// mutationAmbiguityMargin mirrors the memory server, which refuses a mutation
	// when the two best matches are this close.
	mutationAmbiguityMargin = 0.01
)

// CalibrationError is safe to print: it never contains stored or provider text.
type CalibrationError string

func (e CalibrationError) Error() string { return string(e) }

// SuggestedThresholds matches bindings.memory.thresholds in the profiles file.
type SuggestedThresholds struct {
	Dedup    float64 `json:"dedup"`
	Related  float64 `json:"related"`
	Mutation float64 `json:"mutation"`
	Viz      float64 `json:"viz"`
	Basis    string  `json:"basis"`
}

// Calibration is content-free: thresholds, counts, and measured similarities.
type Calibration struct {
	Thresholds SuggestedThresholds `json:"thresholds"`
	Evidence   CalibrationEvidence `json:"evidence"`
}

type CalibrationEvidence struct {
	Version          int     `json:"rules_version"`
	Facts            int     `json:"facts"`
	PairedFacts      int     `json:"paired_facts"`
	Samples          int     `json:"samples"`
	PunctuationEdit  float64 `json:"punctuation_edit_similarity_p1"`
	OwnText          float64 `json:"own_text_query_similarity_p5"`
	WrongTarget      float64 `json:"absent_fact_match_similarity_p99"`
	PairsAboveDedup  int     `json:"stored_pairs_at_or_above_dedup"`
	MostSimilarFacts float64 `json:"most_similar_stored_pair"`
}

type calibrationFact struct {
	text      string
	namespace string
	vector    []float32
	order     string
}

// Calibrate measures an existing fact collection with the model that built it.
// It only reads the collection. The caller reviews and applies the suggestion.
func Calibrate(ctx context.Context, source *qdrant.Client, backend *embeddings.Backend, cfg embeddings.BackendConfig) (Calibration, error) {
	if source == nil || !collectionPattern.MatchString(source.CollectionName()) {
		return Calibration{}, CalibrationError("invalid calibration collection name")
	}
	identity, dimensions, err := embeddingidentity.BindingRecord(ctx, backend, cfg)
	if err != nil {
		return Calibration{}, CalibrationError("embedding model is unavailable or does not match its profile")
	}
	info, err := source.CollectionInfo(ctx)
	if err != nil || !info.Exists {
		return Calibration{}, CalibrationError("calibration collection is missing or unavailable")
	}
	if info.VectorSize != dimensions || !sameJSON(info.Metadata[embeddingidentity.MetadataKey], identity) {
		return Calibration{}, CalibrationError("collection was not built with this profile; migrate facts first, then calibrate the new collection")
	}
	points, err := scanPoints(ctx, source, dimensions, true)
	if err != nil {
		return Calibration{}, CalibrationError("cannot read calibration collection")
	}
	facts := calibrationFacts(points)
	if len(facts) < calibrationMinFacts {
		return Calibration{}, CalibrationError(fmt.Sprintf("not enough data: %d active facts, at least %d required; set thresholds by hand", len(facts), calibrationMinFacts))
	}

	sample := facts[:min(len(facts), calibrationSamples)]
	edited := make([]string, len(sample))
	queries := make([]string, len(sample))
	for i, fact := range sample {
		edited[i], queries[i] = editPunctuation(fact.text), fact.text
	}
	editVectors, err := backend.EmbedBatchPurpose(ctx, edited, embeddings.FactPassage)
	if err != nil {
		return Calibration{}, CalibrationError("embedding request failed during calibration")
	}
	queryVectors, err := backend.EmbedBatchPurpose(ctx, queries, embeddings.RetrievalQuery)
	if err != nil {
		return Calibration{}, CalibrationError("embedding request failed during calibration")
	}
	for _, vectors := range [][][]float32{editVectors, queryVectors} {
		if len(vectors) != len(sample) {
			return Calibration{}, CalibrationError("embedding response is incomplete")
		}
		for _, vector := range vectors {
			if len(vector) != dimensions || !normalize(vector) {
				return Calibration{}, CalibrationError("embedding response is invalid")
			}
		}
	}
	return deriveThresholds(facts, editVectors, queryVectors, cfg.Model)
}

// calibrationFacts keeps the pool that duplicate and mutation searches see. The
// content-derived order makes repeated runs use the same sample.
func calibrationFacts(points []qdrant.ScrollPoint) []calibrationFact {
	facts := make([]calibrationFact, 0, len(points))
	for _, point := range points {
		text, _ := point.Payload["text"].(string)
		if strings.TrimSpace(text) == "" || editPunctuation(text) == "" || !maintenance.IsActive(point.Payload) || !normalize(point.Vector) {
			continue
		}
		digest := sha256.Sum256([]byte(point.ID))
		namespace, _ := point.Payload["namespace"].(string)
		facts = append(facts, calibrationFact{text: text, namespace: namespace, vector: point.Vector, order: hex.EncodeToString(digest[:])})
	}
	sort.Slice(facts, func(i, j int) bool { return facts[i].order < facts[j].order })
	return facts
}

func deriveThresholds(facts []calibrationFact, edits, queries [][]float32, model string) (Calibration, error) {
	paired := facts[:min(len(facts), calibrationMaxPaired)]
	pairs := make([]float64, 0, len(paired)*(len(paired)-1)/2)
	for i := range paired {
		for j := i + 1; j < len(paired); j++ {
			pairs = append(pairs, dot(paired[i].vector, paired[j].vector))
		}
	}
	sort.Float64s(pairs)

	editScores := make([]float64, len(edits))
	ownScores := make([]float64, len(queries))
	wrongScores := make([]float64, len(queries))
	for i := range queries {
		editScores[i] = dot(edits[i], facts[i].vector)
		ownScores[i] = dot(queries[i], facts[i].vector)
		wrongScores[i] = acceptedWrongTarget(queries[i], facts, i)
	}
	sort.Float64s(editScores)
	sort.Float64s(ownScores)
	sort.Float64s(wrongScores)

	evidence := CalibrationEvidence{
		Version: calibrationVersion, Facts: len(facts), PairedFacts: len(paired), Samples: len(queries),
		PunctuationEdit: round(quantile(editScores, dedupEditQuantile), 4), OwnText: round(quantile(ownScores, mutationOwnQuantile), 4),
		WrongTarget: round(quantile(wrongScores, mutationWrongQuantile), 4), MostSimilarFacts: round(pairs[len(pairs)-1], 4),
	}
	t := SuggestedThresholds{
		Related: round(quantile(pairs, relatedPairQuantile), 2),
		Viz:     round(quantile(pairs, vizPairQuantile), 2),
		// Round toward the safe side: fewer rejected facts and fewer wrong edits.
		Dedup:    floor2(evidence.PunctuationEdit),
		Mutation: ceil2(evidence.WrongTarget),
		Basis:    fmt.Sprintf("Calibrated by rules v%d on %d active facts and %d samples with %s", calibrationVersion, len(facts), len(queries), model),
	}
	for _, score := range pairs {
		if score >= t.Dedup {
			evidence.PairsAboveDedup++
		}
	}
	if t.Related <= 0 || t.Viz <= 0 || t.Mutation <= 0 || t.Related >= t.Dedup || t.Viz >= t.Dedup {
		return Calibration{}, CalibrationError("model does not separate related facts from duplicates; set thresholds by hand")
	}
	if t.Mutation > evidence.OwnText {
		return Calibration{}, CalibrationError("model does not separate a fact from its neighbors well enough for changes by text; set thresholds by hand")
	}
	return Calibration{Thresholds: t, Evidence: evidence}, nil
}

// acceptedWrongTarget returns the highest similarity at which a mutation by this
// text would select another fact if the fact at index absent were not stored. A
// mutation searches all facts or one namespace, and a rival in another namespace
// makes only the first search ambiguous, so every search pool is checked.
func acceptedWrongTarget(query []float32, facts []calibrationFact, absent int) float64 {
	type topTwo struct{ best, second float64 }
	add := func(top topTwo, score float64) topTwo {
		if score > top.best {
			return topTwo{score, top.best}
		}
		top.second = max(top.second, score)
		return top
	}
	all, namespaces := topTwo{-1, -1}, map[string]topTwo{}
	for i, fact := range facts {
		if i == absent {
			continue
		}
		score := dot(query, fact.vector)
		all = add(all, score)
		top, ok := namespaces[fact.namespace]
		if !ok {
			top = topTwo{-1, -1}
		}
		namespaces[fact.namespace] = add(top, score)
	}
	accepted := -1.0
	if all.best-all.second >= mutationAmbiguityMargin {
		accepted = all.best
	}
	for _, top := range namespaces {
		if top.best-top.second >= mutationAmbiguityMargin {
			accepted = max(accepted, top.best)
		}
	}
	return accepted
}

// editPunctuation changes only the end of a fact, so its meaning stays the same.
func editPunctuation(text string) string {
	trimmed := strings.TrimSpace(text)
	edited := strings.TrimRight(trimmed, ".!?… \t\r\n")
	if edited == trimmed {
		return trimmed + "."
	}
	return edited
}

func dot(a, b []float32) float64 {
	sum := 0.0
	for i := range a {
		sum += float64(a[i]) * float64(b[i])
	}
	return sum
}

func normalize(vector []float32) bool {
	norm := math.Sqrt(dot(vector, vector))
	if norm == 0 || math.IsNaN(norm) || math.IsInf(norm, 0) {
		return false
	}
	for i := range vector {
		vector[i] = float32(float64(vector[i]) / norm)
	}
	return true
}

func quantile(sorted []float64, q float64) float64 {
	position := q * float64(len(sorted)-1)
	low := int(position)
	if low+1 >= len(sorted) {
		return sorted[len(sorted)-1]
	}
	return sorted[low] + (position-float64(low))*(sorted[low+1]-sorted[low])
}

func round(value float64, digits int) float64 {
	scale := math.Pow(10, float64(digits))
	return math.Round(value*scale) / scale
}

func floor2(value float64) float64 { return math.Floor(value*100+1e-9) / 100 }
func ceil2(value float64) float64  { return math.Ceil(value*100-1e-9) / 100 }
