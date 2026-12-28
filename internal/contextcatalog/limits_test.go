package contextcatalog

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

// Every project may use the whole registration request, so the entry limit is
// what a full catalog reports.
func TestCatalogHoldsMaxEntriesOfLargeRegistrations(t *testing.T) {
	dir := filepath.Join(canonicalTempDir(t), "registry")
	input := func(i int) RegistrationInput {
		return RegistrationInput{
			ProjectKey: fmt.Sprintf("project-key-%03d", i), Namespace: "projects", Name: fmt.Sprintf("Project %d", i), Tag: fmt.Sprintf("project-%d", i),
			Summary:  strings.Repeat("s", MaxSummaryBytes-1) + "\"",
			Evidence: []Evidence{{Kind: "user_declared", Text: strings.Repeat("e", MaxEvidenceBytes-1700) + strings.Repeat("\"", 1700)}},
		}
	}
	if encoded := len(mustJSON(input(MaxEntries))); encoded > MaxRegistrationBytes || encoded < MaxRegistrationBytes-256 {
		t.Fatalf("test registration is %d bytes, want just under %d", encoded, MaxRegistrationBytes)
	}
	owner := strings.Repeat("o", 128)
	for i := range MaxEntries {
		if result, err := EnsureProject(dir, owner, input(i)); err != nil || result.Status != "created" {
			t.Fatalf("project %d: %+v, %v", i, result, err)
		}
	}
	if _, err := EnsureProject(dir, owner, input(MaxEntries)); err == nil || !strings.Contains(err.Error(), "entry limit") {
		t.Fatalf("project over the limit: %v", err)
	}
	if result, err := EnsureProject(dir, owner, input(0)); err != nil || result.Status != "existing" {
		t.Fatalf("full catalog lost an existing project: %+v, %v", result, err)
	}
}
