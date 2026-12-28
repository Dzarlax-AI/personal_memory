package integrationbundle

import (
	"bytes"
	"embed"
	"fmt"
	"strings"
	"sync"
)

// Installations made by these earlier bundles can be upgraded and rolled back.
// Their exact artifacts are reproduced from pinned sources, so an installation
// that differs from what was shipped is refused.
const (
	predecessorV02 = "0.2.0"
	predecessorV03 = "0.3.0"
)

//go:embed bundle/v0.3.0
var predecessorAssets embed.FS

var (
	pinnedPredecessorV02 = sync.OnceValues(loadPinnedPredecessorV02)
	pinnedPredecessorV03 = sync.OnceValues(loadPinnedPredecessorV03)
)

func isPredecessorVersion(version string) bool {
	return version == predecessorV02 || version == predecessorV03
}

func loadPinnedPredecessor(version string) (*Bundle, error) {
	switch version {
	case predecessorV02:
		return pinnedPredecessorV02()
	case predecessorV03:
		return pinnedPredecessorV03()
	default:
		return nil, fmt.Errorf("unsupported predecessor bundle version")
	}
}

var predecessorV03AssetSHA256 = map[string]string{
	"policy.json":                              "a9bafae8da5468b595652b74ab9ac8558c975d8158423f63f20335ee3f75206c",
	"templates/chatgpt-prompt.md.tmpl":         "b06aed821552b436bb336b8d53c01be3f4fc3eb1343fe3c8ff2a1bbd90529aa0",
	"templates/chatgpt-registration.json.tmpl": "2065929d14108f750ae187b6ff8deb6a78e98a2b6d2a9842c29c0be628f64ffe",
	"templates/claude-rules.md.tmpl":           "fe05c64a9fdbaf285843f0f46e11499b28f026cdc7669bb7fb7e68b520d1d872",
	"templates/claude-settings.json.tmpl":      "7b2863b7619e45fe5847fe25961c85410398534c44aadc98c0f5fb7b950174a9",
	"templates/claude-skill.md.tmpl":           "f3094a9be10c7b23aed2995cdab9e818de98b24402bbca3a731e706d85e6a794",
	"templates/codex-agents.md.tmpl":           "2bfbd1b02989decf1dd953e080d77f0d87bff3d0d4b8484e5b537333d78f3e49",
	"templates/codex-skill.md.tmpl":            "fc830793bf7b9d4e7f84dcd5dbca53a43c77ccbe9cef2af25ffc00c731a3b803",
	"templates/generic-policy.json.tmpl":       "968a81fb247a14a78df07419e8aa6728625915da6c7bc840798fad4a601d0aa0",
	"templates/generic-tools.json.tmpl":        "9cffa0107a393be00697694fc527faf521b75f83076962ea622a1ce5d43f5f43",
	"manifest.json":                            "29300fb746a1fdb7d437ded30366929f3a1d1871e2767b4e2ec6ac51d435387d",
}

var predecessorV02AssetSHA256 = map[string]string{
	"policy.json":                              "2afde5195f4e05667bcb23186e89509eb333e9343d1f18c5a2e4df8d60376260",
	"templates/chatgpt-prompt.md.tmpl":         "ba4373c23a16e53516143429a20ffe84377124736a1a61c086ca37f099fb24c1",
	"templates/chatgpt-registration.json.tmpl": "0ff13e7f06484ee05cb5b82be9437ac180ad4345906736352ba8059073bd0fb9",
	"templates/claude-rules.md.tmpl":           "f364efded7ceede5f27bfe5b23bf8d3191bbb3e9027397bd10361ba9f1f03366",
	"templates/claude-settings.json.tmpl":      "7b2863b7619e45fe5847fe25961c85410398534c44aadc98c0f5fb7b950174a9",
	"templates/claude-skill.md.tmpl":           "82c70fee1fd0f63d69021a7499726d236812ba1ff2fa03b51c8eab13ff3e9a6e",
	"templates/codex-agents.md.tmpl":           "b7edb403f6ec2d8b97f6cbc9c8390b160b68edee6deb2af73f0dfb96357b3652",
	"templates/codex-skill.md.tmpl":            "fbb45d987b6ca174121a94ebeb283f4331476ffb4fe12a719034755013de2a62",
	"templates/generic-policy.json.tmpl":       "b97ecbda2395dd8516f3fc33ea1c4ac20d41835dfd7e832979a6aa019f8c6e1b",
	"templates/generic-tools.json.tmpl":        "78a3fa53653720661aedd4a75bf83c0c9314dc217a03ce7f4d24dde350d634e3",
}

// loadPinnedPredecessorV03 loads the frozen copy of the 0.3.0 sources. The
// contract and the public suite did not change in 0.4.0.
func loadPinnedPredecessorV03() (*Bundle, error) {
	current, err := LoadEmbedded()
	if err != nil {
		return nil, err
	}
	sources := make(map[string][]byte, len(predecessorV03AssetSHA256))
	templates := make(map[string][]byte, len(predecessorV03AssetSHA256))
	for name, expected := range predecessorV03AssetSHA256 {
		content, err := predecessorAssets.ReadFile("bundle/v0.3.0/" + name)
		if err != nil {
			return nil, fmt.Errorf("pinned 0.3.0 asset %s is missing", name)
		}
		if digest(content) != expected {
			return nil, fmt.Errorf("pinned 0.3.0 asset %s checksum mismatch", name)
		}
		sources[name] = content
		if strings.HasPrefix(name, "templates/") {
			templates[name] = content
		}
	}
	bundle := &Bundle{suite: current.suite, manifestSource: sources["manifest.json"], policySource: sources["policy.json"], templates: templates, telemetryTuples: current.telemetryTuples, writeRecommendationText: writeRecommendationInstructions}
	if err := decodeStrict(bundle.manifestSource, &bundle.manifest); err != nil {
		return nil, fmt.Errorf("decode pinned 0.3.0 manifest: %w", err)
	}
	if err := decodeStrict(bundle.policySource, &bundle.policy); err != nil {
		return nil, fmt.Errorf("decode pinned 0.3.0 policy: %w", err)
	}
	return bundle, nil
}

// loadPinnedPredecessorV02 reconstructs 0.2.0 from the pinned 0.3.0 sources by
// undoing the changes 0.3.0 made.
func loadPinnedPredecessorV02() (*Bundle, error) {
	v03, err := pinnedPredecessorV03()
	if err != nil {
		return nil, err
	}
	manifest := v03.manifest
	manifest.BundleVersion = predecessorV02
	manifest.WorkflowSuiteVersion = "1.0.0"
	manifest.OptionalWorkflows = append([]ClientWorkflow(nil), manifest.OptionalWorkflows[:1]...)
	policy := v03.policy
	policy.BundleVersion = predecessorV02
	policySource := bytes.Replace(v03.policySource, []byte(`"bundle_version": "0.3.0"`), []byte(`"bundle_version": "0.2.0"`), 1)
	if digest(policySource) != predecessorV02AssetSHA256["policy.json"] {
		return nil, fmt.Errorf("pinned 0.2.0 policy source mismatch")
	}
	templates := cloneBytesMap(v03.templates)
	removeOnce := func(name, old string) bool {
		content := templates[name]
		if !bytes.Contains(content, []byte(old)) {
			return false
		}
		templates[name] = bytes.Replace(content, []byte(old), nil, 1)
		return true
	}
	for _, name := range []string{
		"templates/chatgpt-prompt.md.tmpl", "templates/claude-rules.md.tmpl", "templates/claude-skill.md.tmpl",
		"templates/codex-agents.md.tmpl", "templates/codex-skill.md.tmpl",
	} {
		if !removeOnce(name, "{{.WriteRecommendationText}}\n") {
			return nil, fmt.Errorf("pinned 0.2.0 template %s cannot be reconstructed", name)
		}
	}
	const recommendationRegistration = ",\n    \"Use get_write_recommendation only when that exact tool is discovered and enabled, and a successful eligible store_fact result returned its operation reference.\""
	if !removeOnce("templates/chatgpt-registration.json.tmpl", recommendationRegistration) {
		return nil, fmt.Errorf("pinned 0.2.0 ChatGPT registration template cannot be reconstructed")
	}
	const currentGenericPolicy = "{{.WorkflowInstructionsJSON}}"
	if !bytes.Contains(templates["templates/generic-policy.json.tmpl"], []byte(currentGenericPolicy)) {
		return nil, fmt.Errorf("pinned 0.2.0 generic policy template cannot be reconstructed")
	}
	templates["templates/generic-policy.json.tmpl"] = bytes.Replace(templates["templates/generic-policy.json.tmpl"], []byte(currentGenericPolicy), []byte(`{{printf "%q" .ProjectRegistrationText}}`), 1)
	const genericToolsAppend = ",\n  \"workflow_instructions\": {{.WorkflowInstructionsJSON}}"
	if !removeOnce("templates/generic-tools.json.tmpl", genericToolsAppend) {
		return nil, fmt.Errorf("pinned 0.2.0 generic tools template cannot be reconstructed")
	}
	for name, expected := range predecessorV02AssetSHA256 {
		if name == "policy.json" {
			continue // The policy is pinned and checked from policySource above.
		}
		content, ok := templates[name]
		if !ok {
			return nil, fmt.Errorf("pinned 0.2.0 asset %s is missing", name)
		}
		if digest(content) != expected {
			return nil, fmt.Errorf("pinned 0.2.0 asset %s checksum mismatch", name)
		}
	}
	return &Bundle{manifest: manifest, policy: policy, suite: v03.suite, policySource: policySource, manifestSource: v03.manifestSource, templates: templates, telemetryTuples: v03.telemetryTuples}, nil
}

// writeRecommendationInstructions is the text 0.3.0 installed. The server tool
// it describes no longer exists, so current bundles do not render it.
const writeRecommendationInstructions = `

## Optional shadow write recommendation

Discover the exact get_write_recommendation tool and its operation_ref schema in the current MCP session before using this workflow. If it is absent or disabled, say recommendation lookup is unavailable and follow the baseline memory workflow. After store_fact succeeds, use this tool only when that result includes ai.operation_ref (or the text fallback ai_operation_ref). Do not infer eligibility from a shadow status, duplicate, bypass, or missing reference. Pass the exact returned 32-character lowercase hexadecimal reference as operation_ref and read once. If the result is pending, wait briefly and make at most one delayed read with the same reference; if it is still pending, stop and retain the reference for a later explicit user-requested check. Never retry inference automatically.

Keep the response status distinct: pending, decided, abstained, failed, outdated, not_found, and unavailable are different outcomes. For decided, present suggested_primary_tag and recommended_related_tags as recommendations only. Preserve abstention subject_decision distinctions, including non_project, multiple_projects, other_project, and insufficient_context. Report finite failure reason codes without inventing a classification. Every result has applied=false. Do not apply suggested or related tags automatically, edit fact content, namespaces, or lifecycle fields, infer consent, or add allow_ai_processing. Explicit client tags and primary tags remain authoritative. This lookup is read-only and does not itself grant permission for AI processing.`
