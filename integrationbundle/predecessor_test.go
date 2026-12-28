package integrationbundle

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Dzarlax-AI/personal-memory/internal/conformance"
)

// shippedInventorySHA256 was recorded from the released bundles, so a change to
// shared rendering code cannot silently alter what a predecessor is.
var shippedInventorySHA256 = map[string]string{
	predecessorV02: "8070de979d85b0c0efb513a6fe7d764b346868448ffba3d335f61fd597e03ff2",
	predecessorV03: "c215bbd9a25cd385253915c6d2ce367f929e3f1af3b1584a29cd898b87227507",
}

func forEachPredecessor(t *testing.T, test func(*testing.T, string, *Bundle)) {
	t.Helper()
	for version := range shippedInventorySHA256 {
		t.Run(version, func(t *testing.T) {
			legacy, err := loadPinnedPredecessor(version)
			if err != nil {
				t.Fatal(err)
			}
			test(t, version, legacy)
		})
	}
}

func TestPinnedPredecessorRenderedInventoryAcrossConfigurations(t *testing.T) {
	forEachPredecessor(t, func(t *testing.T, version string, legacy *Bundle) {
		if got := renderedInventorySHA256(t, legacy); got != shippedInventorySHA256[version] {
			t.Fatalf("rendered inventory checksum = %s, want %s", got, shippedInventorySHA256[version])
		}
	})
}

func renderedInventorySHA256(t *testing.T, legacy *Bundle) string {
	t.Helper()
	type ownedEntry struct {
		Path          string       `json:"path"`
		Kind          artifactKind `json:"kind"`
		ManagedDigest string       `json:"managed_digest"`
	}
	type overrideEntry struct {
		Path      string `json:"path"`
		UserOwned bool   `json:"user_owned"`
	}
	type inventory struct {
		Owned     []ownedEntry    `json:"Owned"`
		Overrides []overrideEntry `json:"Overrides"`
	}
	states := []CapabilityState{CapabilityAvailable, CapabilityDisabled, CapabilityUnavailable}
	all := make(map[string]inventory)
	for _, memory := range states {
		for _, documents := range states {
			for _, todoist := range states {
				config := CapabilityConfig{Memory: memory, Documents: documents, Todoist: todoist}
				sets, err := legacy.renderUnchecked(config)
				if err != nil {
					t.Fatal(err)
				}
				for _, set := range sets {
					active, err := activate(set)
					if err != nil {
						t.Fatal(err)
					}
					entry := inventory{}
					for _, artifact := range active {
						entry.Owned = append(entry.Owned, ownedEntry{artifact.Path, artifact.Kind, artifact.ManagedDigest})
					}
					overrides, err := activeOverridePaths(set)
					if err != nil {
						t.Fatal(err)
					}
					for _, path := range overrides {
						entry.Overrides = append(entry.Overrides, overrideEntry{path, true})
					}
					key := fmt.Sprintf("%s:%s:%s:%s", set.ClientID, memory, documents, todoist)
					all[key] = entry
				}
			}
		}
	}
	if len(all) != 108 {
		t.Fatalf("pinned predecessor inventory cases = %d, want 108", len(all))
	}
	encoded, err := json.Marshal(all)
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%x", sha256.Sum256(encoded))
}

func TestCompatiblePredecessorRequiresExactRenderedOwnedAndOverrideInventory(t *testing.T) {
	forEachPredecessor(t, testPredecessorRequiresExactInventory)
}

func testPredecessorRequiresExactInventory(t *testing.T, _ string, legacy *Bundle) {
	config := CapabilityConfig{Memory: CapabilityDisabled, Documents: CapabilityDisabled, Todoist: CapabilityDisabled}
	sets, err := legacy.renderUnchecked(config)
	if err != nil {
		t.Fatal(err)
	}
	var state installState
	for _, set := range sets {
		if set.ClientID != conformance.ClientCodex {
			continue
		}
		active, err := activate(set)
		if err != nil {
			t.Fatal(err)
		}
		state = stateFor(set, active, "previous")
		break
	}
	if err := compatibleState(state, conformance.ClientCodex); err != nil {
		t.Fatalf("exact shipped predecessor rejected: %v", err)
	}
	tampered := state
	tampered.Owned = append([]ownedState(nil), state.Owned...)
	tampered.Owned[0].ManagedDigest = strings.Repeat("f", 64)
	tampered.DigestSHA256 = stateDigest(tampered)
	if err := compatibleState(tampered, conformance.ClientCodex); err == nil {
		t.Fatal("recomputed state digest allowed noncanonical predecessor artifact")
	}
	tampered = state
	tampered.Overrides = append([]overrideState(nil), state.Overrides...)
	tampered.Overrides[0].Path = "overrides/arbitrary.local.md"
	tampered.DigestSHA256 = stateDigest(tampered)
	if err := compatibleState(tampered, conformance.ClientCodex); err == nil {
		t.Fatal("recomputed state digest allowed noncanonical predecessor override")
	}
	for _, version := range []string{"0.1.0", "0.5.0"} {
		tampered = state
		tampered.BundleVersion = version
		tampered.DigestSHA256 = stateDigest(tampered)
		if err := compatibleState(tampered, conformance.ClientCodex); err == nil {
			t.Errorf("unsupported predecessor version %s was accepted", version)
		}
	}
}

func TestCurrentBundleDropsRemovedRecommendationTool(t *testing.T) {
	b := loadTestBundle(t)
	if workflows := b.Manifest().OptionalWorkflows; len(workflows) != 1 || workflows[0].ID != "project_registration" {
		t.Fatalf("optional workflows = %+v", workflows)
	}
	sets, err := b.Render(CapabilityConfig{Memory: CapabilityAvailable, Documents: CapabilityAvailable, Todoist: CapabilityAvailable})
	if err != nil {
		t.Fatal(err)
	}
	for _, set := range sets {
		for _, artifact := range set.Artifacts {
			if strings.Contains(string(artifact.Content), "write_recommendation") || strings.Contains(string(artifact.Content), "operation_ref") {
				t.Errorf("%s still describes the removed tool", artifact.Path)
			}
		}
	}
}

func TestPinnedPredecessorUpgradeRollbackRestoresExactPredecessor(t *testing.T) {
	forEachPredecessor(t, testPredecessorUpgradeRollback)
}

func testPredecessorUpgradeRollback(t *testing.T, version string, legacy *Bundle) {
	current := loadTestBundle(t)
	config := CapabilityConfig{Memory: CapabilityUnavailable, Documents: CapabilityUnavailable, Todoist: CapabilityDisabled}
	oldSets, err := legacy.renderUnchecked(config)
	if err != nil {
		t.Fatal(err)
	}
	for _, oldSet := range oldSets {
		t.Run(string(oldSet.ClientID), func(t *testing.T) {
			root := t.TempDir()
			newSet, err := renderClient(current, oldSet.ClientID, config)
			if err != nil {
				t.Fatal(err)
			}
			// Create installer directories, then seed the independently pinned old artifacts.
			if _, err = Install(InstallOptions{TargetRoot: root, set: newSet}); err != nil {
				t.Fatal(err)
			}
			active, err := activate(oldSet)
			if err != nil {
				t.Fatal(err)
			}
			before := make(map[string][]byte)
			for _, artifact := range active {
				data, err := mergeActive(artifact, nil, false)
				if err != nil {
					t.Fatal(err)
				}
				path := filepath.Join(root, filepath.FromSlash(artifact.Path))
				if err := os.WriteFile(path, data, 0o600); err != nil {
					t.Fatal(err)
				}
				before[artifact.Path] = data
			}
			oldState := stateFor(oldSet, active, "")
			rewriteStateForTest(t, root, oldState)
			installedConfig, err := LoadInstalledConfig(root, current, oldSet.ClientID, nil)
			if err != nil || installedConfig != config {
				t.Fatalf("preserve predecessor config = %#v, %v", installedConfig, err)
			}
			if result, err := Update(InstallOptions{TargetRoot: root, set: newSet}); err != nil || !result.Changed {
				t.Fatalf("upgrade = %#v, %v", result, err)
			}
			if result, err := Verify(VerifyOptions{TargetRoot: root, set: newSet}); err != nil || (result.Status != StatusInstalled && result.Status != StatusManualActionRequired) {
				t.Fatalf("verify upgrade = %#v, %v", result, err)
			}
			if _, err := Rollback(RollbackOptions{TargetRoot: root, Client: oldSet.ClientID, Bundle: current, Config: config}); err != nil {
				t.Fatal(err)
			}
			for path, expected := range before {
				got, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(path)))
				if err != nil || string(got) != string(expected) {
					t.Fatalf("rollback did not restore %s: %v", path, err)
				}
			}
			r, err := openValidatedRoot(root)
			if err != nil {
				t.Fatal(err)
			}
			defer r.Close()
			restored, exists, err := readState(r, oldSet.ClientID)
			if err != nil || !exists || restored.BundleVersion != version {
				t.Fatalf("old state not restored: %v", err)
			}
			if err := compatibleState(restored, oldSet.ClientID); err != nil {
				t.Fatal(err)
			}
			if err := verifyOwned(r, restored); err != nil {
				t.Fatal(err)
			}
			if _, err := Update(InstallOptions{TargetRoot: root, set: newSet}); err != nil {
				t.Fatal(err)
			}
		})
	}
}
