package smartrouting

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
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
			description := "Plan the work."
			choices := []Choice{{Harness: "codex", Model: "planner"}}
			for _, revision := range []string{NoPolicyRevision, revisionOf([]byte(samplePolicy), true)} {
				_, err := Edit(t.Context(), root, EditInput{Action: EditAdd, Category: "planning", Description: &description, Choices: &choices, ExpectedRevision: revision})
				if !errors.Is(err, ErrUnreadablePolicy) {
					t.Fatalf("edit through %s = %v, want refusal", rel, err)
				}
			}
			if data, err := os.ReadFile(filepath.Join(outside, PolicyPath)); err != nil || string(data) != samplePolicy {
				t.Fatalf("edit escaped the project root: %q %v", data, err)
			}
		})
	}
}

func TestEditAppliesOneValidatedChangeAndPreservesTheRest(t *testing.T) {
	root := t.TempDir()
	original := "# Team routing policy\n" + samplePolicy
	writePolicy(t, root, original)
	state, err := ReadState(t.Context(), root)
	if err != nil || !state.Exists || len(state.Categories) != 3 || !state.Categories[0].BuiltIn || state.Categories[2].ID != "visual-ui" {
		t.Fatalf("state = %+v %v", state, err)
	}
	planning, choices := "Plan multi-step work.", []Choice{{Harness: "claude-code", Model: "opus", Effort: "high"}}
	add := EditInput{Action: EditAdd, Category: "planning", Description: &planning, Choices: &choices, ExpectedRevision: state.Revision}
	dry := add
	dry.DryRun = true
	result, err := Edit(t.Context(), root, dry)
	if err != nil || result.Applied || result.Revision != state.Revision || !strings.Contains(result.Diff, "+  - id: planning") || len(result.Changes) != 1 {
		t.Fatalf("dry run = %+v %v", result, err)
	}
	assertPolicy(t, root, original)
	result, err = Edit(t.Context(), root, add)
	if err != nil || !result.Applied || result.PreviousRevision != state.Revision || result.Revision == state.Revision {
		t.Fatalf("add = %+v %v", result, err)
	}
	if _, err := Edit(t.Context(), root, add); !errors.Is(err, ErrStaleRevision) {
		t.Fatalf("stale edit = %v", err)
	}
	data, err := os.ReadFile(filepath.Join(root, PolicyPath))
	if err != nil || !strings.HasPrefix(string(data), "# Team routing policy\n") {
		t.Fatalf("comment lost: %q %v", data, err)
	}
	policy, err := Load(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	before, _ := parse([]byte(samplePolicy))
	if got := policy.Categories(); len(got) != 4 || !reflect.DeepEqual(got[:3], before.Categories()) || got[3].ID != "planning" {
		t.Fatalf("categories after add = %+v", got)
	}

	revision := result.Revision
	edit := func(in EditInput) EditResult {
		t.Helper()
		in.ExpectedRevision = revision
		result, err := Edit(t.Context(), root, in)
		if err != nil || !result.Applied {
			t.Fatalf("edit %+v = %+v %v", in, result, err)
		}
		revision = result.Revision
		return result
	}
	guidance, none, quick := "Screenshots and mockups only.", []Choice{}, []Choice{{Harness: "codex", Model: "quick"}}
	if result := edit(EditInput{Action: EditUpdate, Category: "visual-ui", Description: &guidance}); !strings.Contains(result.Changes[0], "guidance") {
		t.Fatalf("update changes = %v", result.Changes)
	}
	edit(EditInput{Action: EditUpdate, Category: General, Choices: &none})
	edit(EditInput{Action: EditUpdate, Category: Fast, Choices: &quick})
	edit(EditInput{Action: EditRemove, Category: "planning"})
	policy, err = Load(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	got := policy.Categories()
	if len(got) != 3 || got[0].Choices[0].Model != "quick" || len(got[1].Choices) != 0 ||
		got[2].Description != guidance || !reflect.DeepEqual(got[2].Choices, before.Categories()[2].Choices) {
		t.Fatalf("categories after edits = %+v", got)
	}
	settled, _ := os.ReadFile(filepath.Join(root, PolicyPath))

	empty, unknown := "", []Choice{{Harness: "nonexistent", Model: "x"}}
	for _, tc := range []struct {
		name string
		in   EditInput
		want error
	}{
		{"remove built-in", EditInput{Action: EditRemove, Category: General}, ErrInvalidEdit},
		{"add built-in", EditInput{Action: EditAdd, Category: Fast, Description: &guidance, Choices: &quick}, ErrInvalidEdit},
		{"add existing", EditInput{Action: EditAdd, Category: "visual-ui", Description: &guidance, Choices: &quick}, ErrInvalidEdit},
		{"update missing", EditInput{Action: EditUpdate, Category: "planning", Description: &guidance}, ErrInvalidEdit},
		{"empty specialty choices", EditInput{Action: EditUpdate, Category: "visual-ui", Choices: &none}, ErrInvalidEdit},
		{"empty specialty guidance", EditInput{Action: EditUpdate, Category: "visual-ui", Description: &empty}, ErrInvalidEdit},
		{"unknown harness", EditInput{Action: EditAdd, Category: "planning", Description: &planning, Choices: &unknown}, ErrInvalidEdit},
		{"bad ID", EditInput{Action: EditAdd, Category: "Planning", Description: &planning, Choices: &quick}, ErrInvalidEdit},
		{"missing revision", EditInput{Action: EditRemove, Category: "visual-ui"}, ErrInvalidEdit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.name != "missing revision" {
				tc.in.ExpectedRevision = revision
			}
			if _, err := Edit(t.Context(), root, tc.in); !errors.Is(err, tc.want) {
				t.Fatalf("error = %v, want %v", err, tc.want)
			}
			assertPolicy(t, root, string(settled))
		})
	}
}

func TestEditCreatesPolicyAndRefusesInvalidCurrentFile(t *testing.T) {
	root := t.TempDir()
	state, err := ReadState(t.Context(), root)
	if err != nil || state.Exists || state.Revision != NoPolicyRevision || len(state.Categories) != 2 {
		t.Fatalf("empty state = %+v %v", state, err)
	}
	guidance, choices := "Match mockups.", []Choice{{Harness: "codex", Model: "astra", Effort: "low", HigherEffort: "medium"}}
	result, err := Edit(t.Context(), root, EditInput{Action: EditAdd, Category: "visual-ui", Description: &guidance, Choices: &choices, ExpectedRevision: NoPolicyRevision})
	if err != nil || !result.Applied || !strings.HasPrefix(result.Diff, "--- /dev/null") {
		t.Fatalf("create = %+v %v", result, err)
	}
	if policy, err := Load(t.Context(), root); err != nil || len(policy.Categories()) != 3 {
		t.Fatalf("created policy = %+v %v", policy, err)
	}
	broken := strings.Replace(samplePolicy, "version: 1", "version: 2", 1)
	writePolicy(t, root, broken)
	if _, err := ReadState(t.Context(), root); !errors.Is(err, ErrUnreadablePolicy) {
		t.Fatalf("read invalid = %v", err)
	}
	_, err = Edit(t.Context(), root, EditInput{Action: EditRemove, Category: "visual-ui", ExpectedRevision: revisionOf([]byte(broken), true)})
	if !errors.Is(err, ErrUnreadablePolicy) {
		t.Fatalf("edit invalid = %v", err)
	}
	assertPolicy(t, root, broken)
}

func assertPolicy(t *testing.T, root, want string) {
	t.Helper()
	if data, err := os.ReadFile(filepath.Join(root, PolicyPath)); err != nil || string(data) != want {
		t.Fatalf("policy file = %q %v, want unchanged", data, err)
	}
	entries, err := os.ReadDir(filepath.Join(root, ".ao"))
	if err != nil || len(entries) != 1 {
		t.Fatalf(".ao holds %v %v, want only the policy", entries, err)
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

func TestEditReportsAnAppliedChangeWhoseFlushFailed(t *testing.T) {
	var flushed []string
	syncDir = func(_ *os.Root, name string) error {
		flushed = append(flushed, name)
		if name == "." {
			return errors.New("policy replaced, but flushing . to disk failed: disk gone")
		}
		return nil
	}
	t.Cleanup(func() { syncDir = syncDirOnDisk })
	root := t.TempDir()
	guidance, choices := "Match mockups.", []Choice{{Harness: "codex", Model: "astra"}}
	result, err := Edit(t.Context(), root, EditInput{Action: EditAdd, Category: "visual-ui", Description: &guidance, Choices: &choices, ExpectedRevision: NoPolicyRevision})
	if err != nil || !result.Applied || result.Revision == NoPolicyRevision || !strings.Contains(result.Warning, "disk gone") {
		t.Fatalf("result = %+v %v, want applied with the new revision and a warning", result, err)
	}
	if strings.Join(flushed, ",") != ".ao,." {
		t.Fatalf("flushed %v, want .ao and then the project root it was created in", flushed)
	}
	if state, err := ReadState(t.Context(), root); err != nil || state.Revision != result.Revision {
		t.Fatalf("state = %+v %v, want the reported revision on disk", state, err)
	}
}
