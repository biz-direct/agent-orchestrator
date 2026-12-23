package sessionmanager

import (
	"fmt"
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
