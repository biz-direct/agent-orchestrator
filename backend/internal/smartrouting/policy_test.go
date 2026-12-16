package smartrouting

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

const samplePolicy = `version: 1
categories:
  - id: visual-ui
    description: Match screenshots and mockups; not ordinary frontend fixes.
    choices:
      - harness: codex
        model: gpt-6.3-astra
        effort: low
        higherEffort: medium
      - harness: claude-code
        model: opus
  - id: general
    choices:
      - harness: codex
        model: gpt-6.2-sol
`

func TestLoadAndPlanRespectCategoryPrecedence(t *testing.T) {
	root := t.TempDir()
	p, err := Load(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	if categories := p.Categories(); len(categories) != 2 || categories[0].ID != Fast || categories[1].ID != General {
		t.Fatalf("default categories = %+v", categories)
	}
	if plan := p.Plan("", ""); plan.Reason != GeneralDefault || len(plan.Category.Choices) != 0 {
		t.Fatalf("empty policy changed project default: %+v", plan)
	}
	writePolicy(t, root, samplePolicy)
	p, err = Load(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, explicit, suggestion, id string
		reason                         Reason
	}{
		{"default", "", "", General, GeneralDefault},
		{"specialty", "", "visual-ui", "visual-ui", CategorySelected},
		{"explicit wins", General, "visual-ui", General, CategorySelected},
		{"unconfigured fast", Fast, "visual-ui", General, UnconfiguredFast},
		{"unknown suggestion", "", "planning", General, UnknownSuggestion},
		{"unknown explicit does not fall back", "planning", "visual-ui", "", UnknownExplicit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plan := p.Plan(tc.explicit, tc.suggestion)
			if plan.Category.ID != tc.id || plan.Reason != tc.reason {
				t.Fatalf("plan = %+v, want category %q (%s)", plan, tc.id, tc.reason)
			}
		})
	}
	choices := p.Plan("", "visual-ui").Category.Choices
	want := Choice{Harness: domain.HarnessCodex, Model: "gpt-6.3-astra", Effort: "low", HigherEffort: "medium"}
	if len(choices) != 2 || choices[0] != want || choices[1].Harness != domain.HarnessClaudeCode || choices[1].Effort != "" {
		t.Fatalf("ordered choices = %+v", choices)
	}
	writePolicy(t, root, samplePolicy+"  - id: fast\n    choices: [{harness: codex, model: quick}]\n")
	p, err = Load(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	if plan := p.Plan(Fast, "visual-ui"); plan.Category.ID != Fast || plan.Reason != CategorySelected ||
		len(plan.Category.Choices) != 1 || plan.Category.Choices[0].Model != "quick" {
		t.Fatalf("configured Fast = %+v", plan)
	}
}

func TestLoadRefusesInvalidPolicyRatherThanKeepingPartialChoices(t *testing.T) {
	for _, tc := range []struct{ name, policy, message string }{
		{"future version", strings.Replace(samplePolicy, "version: 1", "version: 2", 1), "version"},
		{"unknown field", strings.Replace(samplePolicy, "effort: low", "permissions: auto", 1), "field permissions"},
		{"unknown harness", strings.Replace(samplePolicy, "harness: codex", "harness: nonexistent", 1), "unknown harness"},
		{"invalid category ID", strings.Replace(samplePolicy, "visual-ui", "Visual_UI", 1), "invalid category ID"},
		{"invalid model ID", strings.Replace(samplePolicy, "model: gpt-6.3-astra", "model: My Model", 1), "model must be a nonempty model ID"},
		{"invalid effort ID", strings.Replace(samplePolicy, "effort: low", "effort: -low", 1), "effort must be an effort ID"},
		{"higher effort without normal", strings.Replace(samplePolicy, "        effort: low\n", "", 1), "higherEffort requires effort"},
		{"duplicate key", "version: 1\nversion: 1\n", "already defined"},
		{"duplicate category", samplePolicy + "  - id: general\n", "duplicate category"},
		{"duplicate choice", samplePolicy + "      - harness: codex\n        model: gpt-6.2-sol\n        effort: high\n", "duplicate choice"},
		{"specialty cannot be empty", "version: 1\ncategories:\n  - id: architecture\n", "at least one choice"},
		{"anchor", "version: 1\ncategories: &categories []\n", "anchors"},
		{"merge", "version: 1\n<<: {categories: []}\n", "merge"},
		{"multiple documents", samplePolicy + "---\nversion: 1\n", "one YAML document"},
		{"oversized", strings.Repeat(" ", maxPolicyBytes+1), "exceeds"},
		{"non-UTF-8", samplePolicy + "\xff", "must be UTF-8"},
		{"empty", "", "policy is empty"},
		{"comment only", "# placeholder\n", "policy is empty"},
		{"empty document", "---\n", "policy is empty"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			writePolicy(t, root, tc.policy)
			p, err := Load(t.Context(), root)
			if err == nil || !strings.Contains(err.Error(), tc.message) {
				t.Fatalf("Load error = %v, want %q", err, tc.message)
			}
			if len(p.categories) != 0 {
				t.Fatal("invalid policy returned partial choices")
			}
		})
	}
}

func TestLoadRefusesNonRegularAndSymlinkedPolicies(t *testing.T) {
	t.Run("directory", func(t *testing.T) {
		root := t.TempDir()
		if err := os.MkdirAll(filepath.Join(root, PolicyPath), 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(t.Context(), root); err == nil || !strings.Contains(err.Error(), "regular file") {
			t.Fatalf("error = %v, want regular file refusal", err)
		}
	})
	outside := t.TempDir()
	writePolicy(t, outside, samplePolicy)
	for _, rel := range []string{".ao", PolicyPath} {
		t.Run(rel, func(t *testing.T) {
			root := t.TempDir()
			dst := filepath.Join(root, rel)
			if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(outside, rel), dst); err != nil {
				t.Skipf("symlink not available: %v", err)
			}
			if _, err := Load(t.Context(), root); err == nil || !strings.Contains(err.Error(), "symlink") {
				t.Fatalf("error = %v, want symlink refusal", err)
			}
		})
	}
}

func writePolicy(t *testing.T, root, contents string) {
	t.Helper()
	path := filepath.Join(root, PolicyPath)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
}
