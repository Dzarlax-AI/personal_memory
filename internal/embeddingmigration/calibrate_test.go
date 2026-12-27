package embeddingmigration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"math"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/Dzarlax-AI/personal-memory/internal/embeddingidentity"
	"github.com/Dzarlax-AI/personal-memory/internal/embeddings"
	"github.com/Dzarlax-AI/personal-memory/internal/qdrant"
)

// syntheticVector imitates a model: every text shares a common direction, and a
// punctuation change moves the vector only slightly.
func syntheticVector(text string, shared float64) []float32 {
	draw := func(seed string) *rand.Rand {
		h := fnv.New64a()
		h.Write([]byte(seed))
		return rand.New(rand.NewSource(int64(h.Sum64())))
	}
	meaning, surface := draw(strings.TrimRight(text, ".")), draw(text)
	vector := make([]float32, 384)
	for i := range vector {
		vector[i] = float32(shared/math.Sqrt(384) + math.Sqrt(1-shared*shared)*meaning.NormFloat64()/math.Sqrt(384) + .05*surface.NormFloat64()/math.Sqrt(384))
	}
	return vector
}

type calibrationHarness struct {
	points   []map[string]any
	metadata any
	shared   float64
	embedded []string
	failing  bool
	server   *httptest.Server
	config   embeddings.BackendConfig
	backend  *embeddings.Backend
}

func newCalibrationHarness(t *testing.T, facts int, shared float64) *calibrationHarness {
	t.Helper()
	h := &calibrationHarness{shared: shared}
	h.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		write := func(value any) { _ = json.NewEncoder(w).Encode(value) }
		switch {
		case r.URL.Path == "/info":
			write(map[string]any{"model_id": "intfloat/multilingual-e5-small", "model_sha": strings.Repeat("a", 40), "model_dtype": "float32", "model_type": map[string]any{"embedding": map[string]any{"pooling": "mean"}}})
		case r.URL.Path == "/embed":
			var input struct {
				Inputs []string `json:"inputs"`
			}
			_ = json.NewDecoder(r.Body).Decode(&input)
			vectors := make([][]float32, len(input.Inputs))
			for i, text := range input.Inputs {
				if h.failing && strings.Contains(text, "private fact") {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				h.embedded = append(h.embedded, text)
				vectors[i] = syntheticVector(text, h.shared)
			}
			write(vectors)
		case strings.HasSuffix(r.URL.Path, "/scroll"):
			write(map[string]any{"result": map[string]any{"points": h.points, "next_page_offset": nil}})
		case r.Method == http.MethodGet:
			write(map[string]any{"result": map[string]any{"points_count": len(h.points), "config": map[string]any{"params": map[string]any{"vectors": map[string]any{"size": 384}}, "metadata": map[string]any{embeddingidentity.MetadataKey: h.metadata}}}})
		default:
			t.Errorf("calibration must only read, got %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	t.Cleanup(h.server.Close)
	h.config = embeddings.BackendConfig{Provider: "tei", Model: "intfloat/multilingual-e5-small", InputProfile: embeddings.LegacyRawV1, Dimensions: 384, URL: h.server.URL, Revision: strings.Repeat("a", 40)}
	var err error
	if h.backend, err = embeddings.NewBackend(h.config); err != nil {
		t.Fatal(err)
	}
	if h.metadata, _, err = embeddingidentity.BindingRecord(context.Background(), h.backend, h.config); err != nil {
		t.Fatal(err)
	}
	for i := range facts {
		text := fmt.Sprintf("private fact %d.", i)
		h.points = append(h.points, map[string]any{"id": i + 1, "vector": syntheticVector(text, shared), "payload": map[string]any{"text": text}})
	}
	return h
}

func (h *calibrationHarness) run() (Calibration, error) {
	h.embedded = nil
	return Calibrate(context.Background(), qdrant.NewClient(h.server.URL, "facts"), h.backend, h.config)
}

func TestCalibrateFollowsTheModelScale(t *testing.T) {
	var low, high Calibration
	for _, tt := range []struct {
		shared float64
		out    *Calibration
	}{{.4, &low}, {.8, &high}} {
		h := newCalibrationHarness(t, 260, tt.shared)
		first, err := h.run()
		if err != nil {
			t.Fatal(err)
		}
		for i, j := 0, len(h.points)-1; i < j; i, j = i+1, j-1 {
			h.points[i], h.points[j] = h.points[j], h.points[i]
		}
		second, err := h.run()
		if err != nil || !reflect.DeepEqual(first, second) {
			t.Fatalf("storage order changed the result: %+v, %+v, %v", first, second, err)
		}
		got := first.Thresholds
		if !(got.Related > 0 && got.Related <= got.Viz && got.Viz < got.Dedup && got.Dedup <= 1 && got.Mutation <= first.Evidence.OwnText) {
			t.Fatalf("inconsistent thresholds: %+v", first)
		}
		if first.Evidence.Facts != 260 || first.Evidence.Samples != 260 || got.Basis == "" {
			t.Fatalf("evidence = %+v basis %q", first.Evidence, got.Basis)
		}
		encoded, _ := json.Marshal(first)
		if strings.Contains(string(encoded), "private fact") {
			t.Fatalf("output contains stored text: %s", encoded)
		}
		*tt.out = first
	}
	if high.Thresholds.Related < low.Thresholds.Related+.2 {
		t.Fatalf("related did not follow the model scale: %v, %v", low.Thresholds, high.Thresholds)
	}
}

func TestCalibrateRefusesUnsafeInput(t *testing.T) {
	for _, tt := range []struct {
		name   string
		facts  int
		change func(*calibrationHarness)
		want   string
	}{
		{"too few facts", calibrationMinFacts - 1, func(*calibrationHarness) {}, "not enough data"},
		{"quarantined facts do not count", calibrationMinFacts, func(h *calibrationHarness) {
			h.points[0]["payload"].(map[string]any)["maintenance_status"] = "quarantined"
		}, "not enough data"},
		{"another model", 260, func(h *calibrationHarness) { h.metadata = map[string]any{"model_id": "other"} }, "not built with this profile"},
		{"no separation", 260, func(h *calibrationHarness) {
			for _, point := range h.points {
				point["vector"] = syntheticVector("same", h.shared)
			}
		}, "does not separate"},
		{"provider failure", 260, func(h *calibrationHarness) { h.failing = true }, "embedding request failed"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := newCalibrationHarness(t, tt.facts, .5)
			tt.change(h)
			result, err := h.run()
			var safe CalibrationError
			if !errors.As(err, &safe) || !strings.Contains(err.Error(), tt.want) || strings.Contains(err.Error(), "private fact") {
				t.Fatalf("error = %v, want %q", err, tt.want)
			}
			if !reflect.DeepEqual(result, Calibration{}) {
				t.Fatalf("refusal returned thresholds: %+v", result)
			}
		})
	}
}

func TestAcceptedWrongTargetChecksEveryNamespace(t *testing.T) {
	fact := func(namespace string, score float64) calibrationFact {
		return calibrationFact{namespace: namespace, vector: []float32{float32(score), 0}}
	}
	for _, tt := range []struct {
		name  string
		facts []calibrationFact
		want  float64
	}{
		{"clear match", []calibrationFact{fact("a", .9), fact("a", .8)}, .9},
		{"ambiguous in one namespace", []calibrationFact{fact("a", .9), fact("a", .895)}, -1},
		{"rival in another namespace", []calibrationFact{fact("a", .9), fact("b", .895)}, .9},
		{"weaker namespace is clear", []calibrationFact{fact("a", .9), fact("a", .895), fact("b", .7)}, .7},
		{"only the absent fact", nil, -1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			facts := append([]calibrationFact{fact("a", 1)}, tt.facts...)
			if got := acceptedWrongTarget([]float32{1, 0}, facts, 0); math.Abs(got-tt.want) > 1e-6 {
				t.Fatalf("accepted = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestEditPunctuationKeepsWords(t *testing.T) {
	for text, want := range map[string]string{"Uses Go 1.27": "Uses Go 1.27.", "Uses Go 1.27.": "Uses Go 1.27", " Ready?! ": "Ready", "...": ""} {
		if got := editPunctuation(text); got != want {
			t.Errorf("editPunctuation(%q) = %q, want %q", text, got, want)
		}
	}
}
