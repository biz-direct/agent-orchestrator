package sessionmanager

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

const (
	stepUnset       = domain.PermissionMode("")
	stepAsk         = ports.PermissionModeDefault
	stepAcceptEdits = ports.PermissionModeAcceptEdits
	stepAuto        = ports.PermissionModeAuto
	stepBypass      = ports.PermissionModeBypassPermissions
	stepRefused     = domain.PermissionMode("refused")
)

// TestAStepTakesItsOwnersModeByMeaning is the owner x step table: a step or
// role never runs with more than its owner, whatever agent it runs on.
func TestAStepTakesItsOwnersModeByMeaning(t *testing.T) {
	claude, codex, gemini, unreal := domain.HarnessClaudeCode, domain.HarnessCodex, domain.HarnessGemini, domain.HarnessUnreal
	every := []domain.PermissionMode(nil)
	modes := []domain.PermissionMode{stepUnset, stepAsk, stepAcceptEdits, stepAuto, stepBypass}
	steps := []struct {
		agent     domain.AgentHarness
		available []domain.PermissionMode
	}{
		{claude, every}, {codex, every}, {gemini, every}, {unreal, []domain.PermissionMode{stepBypass}},
		{domain.HarnessKimi, []domain.PermissionMode{stepAsk}},
	}
	want := map[domain.AgentHarness]map[domain.PermissionMode][]domain.PermissionMode{
		// claude-code owner:   claude, codex, gemini, unreal, kimi
		claude: {
			stepUnset:       {stepUnset, stepRefused, stepUnset, stepRefused, stepUnset},
			stepAsk:         {stepAsk, stepRefused, stepAsk, stepRefused, stepAsk},
			stepAcceptEdits: {stepAcceptEdits, stepAcceptEdits, stepAcceptEdits, stepRefused, stepAsk},
			stepAuto:        {stepAuto, stepAuto, stepAuto, stepRefused, stepAsk},
			stepBypass:      {stepBypass, stepBypass, stepBypass, stepBypass, stepAsk},
		},
		// A Codex owner in its default (or with none) has full access.
		codex: {
			stepUnset:       {stepUnset, stepUnset, stepUnset, stepBypass, stepUnset},
			stepAsk:         {stepAsk, stepAsk, stepAsk, stepBypass, stepAsk},
			stepAcceptEdits: {stepAcceptEdits, stepAcceptEdits, stepAcceptEdits, stepRefused, stepAsk},
			stepAuto:        {stepAuto, stepAuto, stepAuto, stepRefused, stepAsk},
			stepBypass:      {stepBypass, stepBypass, stepBypass, stepBypass, stepAsk},
		},
		gemini: {
			stepUnset:       {stepUnset, stepRefused, stepUnset, stepRefused, stepUnset},
			stepAsk:         {stepAsk, stepRefused, stepAsk, stepRefused, stepAsk},
			stepAcceptEdits: {stepAcceptEdits, stepAcceptEdits, stepAcceptEdits, stepRefused, stepAsk},
			stepAuto:        {stepAuto, stepAuto, stepAuto, stepRefused, stepAsk},
			stepBypass:      {stepBypass, stepBypass, stepBypass, stepBypass, stepAsk},
		},
		unreal: {
			stepBypass: {stepBypass, stepBypass, stepBypass, stepBypass, stepAsk},
		},
	}
	var table strings.Builder
	for owner, rows := range want {
		for _, mode := range modes {
			row, ok := rows[mode]
			if !ok {
				continue
			}
			for i, step := range steps {
				got, granted := attachedPermission(owner, mode, step.agent, step.available)
				if !granted {
					got = stepRefused
				}
				fmt.Fprintf(&table, "%s %q -> %s: %q\n", owner, mode, step.agent, got)
				if got != row[i] {
					t.Errorf("owner %s in %q, step on %s: got %q, want %q", owner, mode, step.agent, got, row[i])
				}
				if granted && !effectiveWithin(step.agent, got, domain.PortablePermissionMode(owner, ports.NormalizePermissionMode(mode))) {
					t.Errorf("owner %s in %q, step on %s: %q is wider than the owner", owner, mode, step.agent, got)
				}
			}
		}
	}
	t.Log("\n" + table.String())
}

func TestTheRefusalNamesTheModeTheStepsAgentNeeds(t *testing.T) {
	if got := strictestMeaning(domain.HarnessCodex, nil); got != stepAcceptEdits {
		t.Fatalf("Codex needs %q, want accept-edits", got)
	}
	if got := strictestMeaning(domain.HarnessUnreal, []domain.PermissionMode{stepBypass}); got != stepBypass {
		t.Fatalf("Unreal Agent needs %q, want bypass-permissions", got)
	}
	if got := strictestMeaning(domain.HarnessClaudeCode, nil); got != stepAsk {
		t.Fatalf("Claude Code needs %q, want default", got)
	}
}

func writeCodexStepWorkflow(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for name, body := range map[string]string{
		".ao/pipelines/workflows/build-test.yaml": "version: 1\nid: build-test\ndescription: Build then Test\nstages:\n  - {id: build, kind: build}\n  - {id: test, kind: specialist, profile: tester, repairTo: build}\n",
		".ao/pipelines/profiles/tester.yaml":      "version: 1\nid: tester\ndescription: Writes tests\ninstructions: Only change tests.\nharness: codex\n",
	} {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// A worker whose workflow has a step its owner's mode cannot carry is refused
// at spawn, before anything exists, with the step and the mode to set.
func TestASpawnWhoseWorkflowHasAStepItsModeCannotCarryIsRefused(t *testing.T) {
	workflow := &domain.PipelineSelection{Mode: domain.PipelineModeWorkflow, WorkflowID: "build-test"}
	for _, tc := range []struct {
		name     string
		mode     domain.PermissionMode
		pipeline *domain.PipelineSelection
		projectW bool
		refused  bool
	}{
		{name: "named workflow, asks before acting", mode: stepAsk, pipeline: workflow, refused: true},
		{name: "the project's default workflow, asks before acting", mode: stepAsk, projectW: true, refused: true},
		{name: "named workflow, accept-edits", mode: stepAcceptEdits, pipeline: workflow},
		{name: "no workflow", mode: stepAsk, pipeline: &domain.PipelineSelection{Mode: domain.PipelineModeNormalWorker}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			chat := &recordingLauncher{}
			m, st, rt := newChatManager(t, chat)
			project := st.projects["mer"]
			project.Path = writeCodexStepWorkflow(t)
			if tc.projectW {
				project.Config.DefaultPipeline = workflow
			}
			st.projects["mer"] = project
			before := len(st.sessions)
			_, _, _, err := m.Spawn(desktopCaller, ports.SpawnConfig{ProjectID: "mer", Kind: domain.KindWorker, Harness: domain.HarnessClaudeCode,
				RequestedMode: domain.SessionModeChat, RecordsPipeline: true, Pipeline: tc.pipeline, AgentConfig: ports.AgentConfig{Permissions: tc.mode}})
			if !tc.refused {
				if errors.Is(err, ports.ErrAttachedApprovalMode) {
					t.Fatalf("spawn = %v, want no step refusal", err)
				}
				return
			}
			var refusal *ports.AttachedApprovalRefusal
			if !errors.As(err, &refusal) || refusal.Name != "test" || refusal.Agent != "Codex" || refusal.OwnerAgent != "Claude Code" ||
				refusal.Needed != stepAcceptEdits || !strings.Contains(err.Error(), "Accept edits") {
				t.Fatalf("spawn = %v (%+v), want the test step's refusal naming Accept edits", err, refusal)
			}
			if len(st.sessions) != before || len(chat.started) != 0 || rt.created != 0 {
				t.Fatalf("a refused spawn leaves nothing: %d sessions, %d chats, %d runtimes", len(st.sessions)-before, len(chat.started), rt.created)
			}
		})
	}
}

// The owner's mode is read when the step is made, and a mode that cannot be
// read refuses instead of falling back to a default.
func TestAStepReadsItsOwnersModeWhenItIsMadeAndRefusesOneItCannotRead(t *testing.T) {
	m, st, launcher, _, owner := newPipelineStageManager(t)
	owner.Metadata.Permissions = "full-steam"
	st.sessions[owner.ID] = owner
	if _, err := m.StartStage(context.Background(), ports.PipelineStageStart{
		RunID: "r1", StageID: "test", AttemptID: "a1", Owner: owner.ID, Harness: domain.HarnessCodex, Prompt: "PROMPT",
	}); err == nil || !strings.Contains(err.Error(), "full-steam") || len(launcher.started) != 0 {
		t.Fatalf("start = %v, %d controllers; want a refusal for a mode that cannot be read", err, len(launcher.started))
	}
	owner.Metadata.Permissions = stepBypass
	st.sessions[owner.ID] = owner
	mode, err := m.attachedApprovalMode(context.Background(), owner.ID, domain.ProjectConfig{}, domain.HarnessCodex, "step")
	if err != nil || mode != stepBypass {
		t.Fatalf("mode = %q, %v; want the stored bypass", mode, err)
	}
	owner.Metadata.Permissions = stepAsk
	st.sessions[owner.ID] = owner
	if _, err := m.attachedApprovalMode(context.Background(), owner.ID, domain.ProjectConfig{}, domain.HarnessCodex, "step"); !errors.Is(err, ports.ErrAttachedApprovalMode) {
		t.Fatalf("after the owner changed to default the step is refused: %v", err)
	}
}

// When the step agent's list of modes cannot be read, the step is refused
// before anything is created instead of taking every mode.
func TestAStepIsRefusedWhenItsAgentsModesCannotBeRead(t *testing.T) {
	m, st, launcher, _, owner := newPipelineStageManager(t)
	owner.Metadata.Permissions = stepBypass
	st.sessions[owner.ID] = owner
	launcher.permissionModesErr = errors.New("driver busy")
	before := len(st.sessions)
	if err := m.PreflightStage(context.Background(), owner.ID, domain.HarnessUnreal); err == nil || !strings.Contains(err.Error(), "could not check which approval modes Unreal Agent supports") {
		t.Fatalf("preflight = %v, want a refusal to try again", err)
	}
	if _, err := m.StartStage(context.Background(), ports.PipelineStageStart{
		RunID: "r1", StageID: "test", AttemptID: "a1", Owner: owner.ID, Harness: domain.HarnessUnreal, Prompt: "PROMPT",
	}); err == nil || len(st.sessions) != before || len(launcher.started) != 0 {
		t.Fatalf("start = %v, %d new sessions, %d controllers; want a refusal that leaves nothing", err, len(st.sessions)-before, len(launcher.started))
	}
}

func TestAStepWhoseProjectIsGoneIsRefusedWithNotFound(t *testing.T) {
	m, st, _, _, owner := newPipelineStageManager(t)
	delete(st.projects, string(owner.ProjectID))
	if err := m.PreflightStage(context.Background(), owner.ID, domain.HarnessClaudeCode); !errors.Is(err, ErrProjectNotFound) || !strings.Contains(err.Error(), "mer") {
		t.Fatalf("preflight = %v, want project mer not found", err)
	}
}
