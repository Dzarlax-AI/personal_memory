package viz

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Dzarlax-AI/personal-memory/internal/qdrant"
)

func TestFactListAndDetailMarkFactsDueForVerification(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/scroll") {
			mustWriteTestResponse(t, w, `{"result":{"points":[{"id":1,"payload":{"text":"old"}},{"id":2,"payload":{"text":"fresh"}}],"next_page_offset":null}}`)
			return
		}
		mustWriteTestResponse(t, w, `{"result":{"id":1,"payload":{"text":"old"}}}`)
	}))
	defer backend.Close()

	get := func(h *Handler, path string) []byte {
		t.Helper()
		rr := httptest.NewRecorder()
		h.Router().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, path, nil))
		if rr.Code != http.StatusOK {
			t.Fatalf("GET %s: %d (%s)", path, rr.Code, rr.Body.String())
		}
		return rr.Body.Bytes()
	}
	newHandler := func() *Handler { return NewHandler(qdrant.NewClient(backend.URL, "memory"), 0.65) }
	checked := newHandler().WithVerificationCheck(func(_ string, payload map[string]interface{}) (int, bool) {
		return 120, payload["text"] == "old"
	})

	var list struct {
		Nodes []factSummary `json:"nodes"`
	}
	if err := json.Unmarshal(get(checked, "/api/facts"), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Nodes) != 2 || !list.Nodes[0].NeedsVerification || list.Nodes[0].DaysSinceConfirmed != 120 ||
		list.Nodes[1].NeedsVerification || list.Nodes[1].DaysSinceConfirmed != 0 {
		t.Fatalf("list marks = %+v", list.Nodes)
	}
	var detail factDetail
	if err := json.Unmarshal(get(checked, "/api/facts/1"), &detail); err != nil {
		t.Fatal(err)
	}
	if !detail.NeedsVerification || detail.DaysSinceConfirmed != 120 {
		t.Fatalf("detail mark = %+v", detail.factSummary)
	}
	if body := string(get(newHandler(), "/api/facts")); strings.Contains(body, "needs_verification") {
		t.Fatalf("facts are marked without a check: %s", body)
	}
}
