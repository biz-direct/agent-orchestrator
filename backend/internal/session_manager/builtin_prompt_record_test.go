package sessionmanager

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

func readBuiltinRecord(t *testing.T, m *Manager, id domain.SessionID) builtinPromptRecord {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(m.systemPromptDir(id), builtinPromptFile))
	if err != nil {
		t.Fatal(err)
	}
	var record builtinPromptRecord
	if err := json.Unmarshal(data, &record); err != nil {
		t.Fatal(err)
	}
	return record
}

func writeBuiltinRecord(t *testing.T, m *Manager, id domain.SessionID, record builtinPromptRecord) {
	t.Helper()
	data, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(m.systemPromptDir(id), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(m.systemPromptDir(id), builtinPromptFile), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// olderBuiltin turns mer-1's record into one an older built-in text left.
func olderBuiltin(t *testing.T, m *Manager) {
	t.Helper()
	record := readBuiltinRecord(t, m, "mer-1")
	record.Sections[0].SHA256 = strings.Repeat("0", 64)
	writeBuiltinRecord(t, m, "mer-1", record)
}

func TestBuiltinPrompt_FreshLaunchRecordsCurrentShapeWithoutText(t *testing.T) {
	m, _, _, _ := noticeManager(t)
	if m.builtinPromptOutOfDate("mer-1") {
		t.Fatal("a session launched with the current built-in text is out of date")
	}
	record := readBuiltinRecord(t, m, "mer-1")
	if record.Version != builtinPromptRecordVersion || len(record.Sections) == 0 || record.Shape.Role != sessionPromptRoleWorker {
		t.Fatalf("record %+v", record)
	}
	if record.Shape.ProjectID != "<project-id>" {
		t.Fatalf("project id stored as %q, want the placeholder", record.Shape.ProjectID)
	}
	data, err := os.ReadFile(filepath.Join(m.systemPromptDir("mer-1"), builtinPromptFile))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "Old rule.") {
		t.Fatal("the record holds the project's rules")
	}
	for _, section := range buildSystemPromptSections(record.Shape.config()) {
		if section.Layer != PromptLayerBuiltin {
			continue
		}
		for _, line := range strings.Split(section.Text, "\n") {
			if line = strings.TrimSpace(line); len(line) >= 24 && strings.Contains(string(data), line) {
				t.Fatalf("the record holds built-in prompt text: %q", line)
			}
		}
	}
}

func TestBuiltinPrompt_ChangedAddedOrRemovedSectionIsOutOfDate(t *testing.T) {
	cases := map[string]func(*builtinPromptRecord){
		"changed": func(r *builtinPromptRecord) { r.Sections[0].SHA256 = strings.Repeat("0", 64) },
		"added":   func(r *builtinPromptRecord) { r.Sections = r.Sections[1:] },
		"removed": func(r *builtinPromptRecord) {
			r.Sections = append(r.Sections, builtinSectionDigest{Key: "Gone", SHA256: strings.Repeat("1", 64)})
		},
		"renamed": func(r *builtinPromptRecord) { r.Sections[0].Key += " (old)" },
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			m, _, _, _ := noticeManager(t)
			record := readBuiltinRecord(t, m, "mer-1")
			change(&record)
			writeBuiltinRecord(t, m, "mer-1", record)
			if !m.builtinPromptOutOfDate("mer-1") {
				t.Fatal("not out of date")
			}
		})
	}
}

func TestBuiltinPrompt_MissingOrUnreadableRecordIsUnknown(t *testing.T) {
	m, _, _, _ := noticeManager(t)
	if m.builtinPromptOutOfDate("mer-2") {
		t.Fatal("a session with no record is out of date")
	}
	for _, body := range []string{"not json", `{"version":99,"sections":[{"key":"a","sha256":"b"}]}`, `{"version":1,"sections":[]}`} {
		if err := os.WriteFile(filepath.Join(m.systemPromptDir("mer-1"), builtinPromptFile), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if m.builtinPromptOutOfDate("mer-1") {
			t.Fatalf("record %q reads as out of date", body)
		}
	}
}

func TestBuiltinPrompt_ValuesAndRulesDoNotCount(t *testing.T) {
	base := systemPromptConfig{
		Role:                  sessionPromptRoleWorker,
		Project:               promptProject{ID: "mer", Name: "Mer", Repo: "o/r", DefaultBranch: "main", Path: "/a"},
		OrchestratorSessionID: "mer-orchestrator", TimeZone: "America/Edmonton", ProjectRules: "One.",
	}
	other := base
	other.Project = promptProject{ID: "zed", Name: "Zed", Repo: "x/y", DefaultBranch: "trunk", Path: "/b"}
	other.OrchestratorSessionID, other.TimeZone, other.ProjectRules = "zed-orchestrator", "Europe/Paris", "Two."
	if a, b := newBuiltinPromptRecord(base), newBuiltinPromptRecord(other); !reflect.DeepEqual(a, b) {
		t.Fatalf("records differ for other values:\n%+v\n%+v", a, b)
	}
	noRepo := base
	noRepo.Project.Repo = ""
	if reflect.DeepEqual(newBuiltinPromptRecord(base).Shape, newBuiltinPromptRecord(noRepo).Shape) {
		t.Fatal("a project without a repository records the same shape as one with")
	}
}

func TestBuiltinPrompt_ResumeKeepsTheLaunchRecord(t *testing.T) {
	m, _, _, _ := noticeManager(t)
	olderBuiltin(t, m)
	stageResume(t, m)
	m.commitAppliedRules("mer-1")
	if !m.builtinPromptOutOfDate("mer-1") {
		t.Fatal("a resume replaced the record of the prompt the agent was launched with")
	}
}

func TestBuiltinPrompt_FreshLaunchReplacesAnOlderRecord(t *testing.T) {
	m, _, _, _ := noticeManager(t)
	olderBuiltin(t, m)
	if _, err := m.buildSystemPrompt(ctx, domain.KindWorker, "mer", "mer-1", "", false); err != nil {
		t.Fatal(err)
	}
	m.commitAppliedRules("mer-1")
	if m.builtinPromptOutOfDate("mer-1") {
		t.Fatal("a fresh launch kept the older record")
	}
}

func TestBuiltinPrompt_PromptSessionsReportsOutOfDate(t *testing.T) {
	m, _, _, _ := noticeManager(t)
	builtinOf := func() bool {
		t.Helper()
		got, err := m.PromptSessions(ctx, "mer", PromptRoleWorker)
		if err != nil {
			t.Fatal(err)
		}
		for _, session := range got {
			if session.SessionID == "mer-1" {
				return session.BuiltinOutOfDate
			}
		}
		t.Fatal("mer-1 not listed")
		return false
	}
	if builtinOf() {
		t.Fatal("current session listed as out of date")
	}
	olderBuiltin(t, m)
	if !builtinOf() {
		t.Fatal("older session not listed as out of date")
	}
}

func TestBuiltinPrompt_NativeForkInheritsItsOriginalsRecord(t *testing.T) {
	m, _, _, _ := noticeManager(t)
	olderBuiltin(t, m)
	native := &ports.SpawnFork{SourceSessionID: "mer-1", PrepareChat: func(context.Context, ports.ForkTarget) (string, error) { return "", nil }}
	if _, err := m.buildSystemPrompt(ctx, domain.KindWorker, "mer", "mer-5", "", false); err != nil {
		t.Fatal(err)
	}
	m.stageForkBuiltinPrompt("mer-5", native)
	m.commitAppliedRules("mer-5")
	if !m.builtinPromptOutOfDate("mer-5") {
		t.Fatal("a native fork continues its original's prompt but did not inherit its record")
	}

	// A native fork of a session with no record has none either.
	if _, err := m.buildSystemPrompt(ctx, domain.KindWorker, "mer", "mer-6", "", false); err != nil {
		t.Fatal(err)
	}
	m.stageForkBuiltinPrompt("mer-6", &ports.SpawnFork{SourceSessionID: "mer-9", PrepareChat: native.PrepareChat})
	m.commitAppliedRules("mer-6")
	if _, ok := m.readBuiltinPrompt("mer-6"); ok {
		t.Fatal("a native fork of an unrecorded session got a record")
	}

	// A text-handoff fork starts fresh and records its own prompt.
	if _, err := m.buildSystemPrompt(ctx, domain.KindWorker, "mer", "mer-7", "", false); err != nil {
		t.Fatal(err)
	}
	m.stageForkBuiltinPrompt("mer-7", &ports.SpawnFork{SourceSessionID: "mer-1", Handoff: func(context.Context, ports.ForkTarget) (string, error) { return "", nil }})
	m.commitAppliedRules("mer-7")
	if _, ok := m.readBuiltinPrompt("mer-7"); !ok || m.builtinPromptOutOfDate("mer-7") {
		t.Fatal("a text-handoff fork did not record its own current prompt")
	}
	if !m.builtinPromptOutOfDate("mer-1") {
		t.Fatal("forking changed the original's record")
	}
}
