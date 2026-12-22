package sessionmanager

import (
	"context"
	"strings"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/agent/claudecode"
	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/agent/codex"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// An automatic continue types text and Enter. At a menu Enter picks the
// highlighted option (upgrade, paid extra usage, another model), so only a
// plain empty composer is ready, for each harness.
func TestComposerReadyForAutomaticInputOnlyAtAPlainEmptyComposer(t *testing.T) {
	claudeRule := "\x1b[38;5;244m" + strings.Repeat("─", 48) + "\x1b[39m"
	codexBorder := strings.Repeat("─", 28)
	for _, tc := range []struct {
		name    string
		harness domain.AgentHarness
		agent   ports.Agent
		frame   string
		ready   bool
	}{
		{name: "claude empty composer", harness: domain.HarnessClaudeCode, agent: claudecode.New(),
			frame: "⎿ You've hit your usage limit · resets 4pm\n" + claudeRule + "\n\x1b[39m❯\u00a0\x1b[7m \x1b[0m\n" + claudeRule + "\n⏵⏵ bypass permissions on", ready: true},
		{name: "claude usage-limit options", harness: domain.HarnessClaudeCode, agent: claudecode.New(),
			frame: "You've hit your usage limit · resets 4pm\n\n What do you want to do?\n\n❯ 1. Stop and wait for limit to reset\n  2. Switch to extra usage\n  3. Upgrade your plan\n\n Enter to confirm · Esc to cancel\n"},
		{name: "claude draft", harness: domain.HarnessClaudeCode, agent: claudecode.New(),
			frame: claudeRule + "\n❯ half typed\n" + claudeRule + "\n⏵⏵ bypass permissions on"},
		{name: "codex empty composer", harness: domain.HarnessCodex, agent: codex.New(),
			frame: "■ You've hit your usage limit. Try again at 4:05 PM.\n" + codexBorder + "\n› \n" + codexBorder + "\nmodel · project\n", ready: true},
		{name: "codex model switch", harness: domain.HarnessCodex, agent: codex.New(),
			frame: "Approaching rate limits\n Switch to a smaller model for lower credit usage?\n\n› 1. Switch to the smaller model\n  2. Keep current model\n  3. Keep current model (never show again)\n\n  Press enter to confirm or esc to go back\n"},
		{name: "codex approval", harness: domain.HarnessCodex, agent: codex.New(),
			frame: "Allow this action?\n› 1. Yes\n  2. No\n  Press enter to confirm\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, _, _ := draftProbeManager(tc.agent, tc.frame)
			rec := draftProbeRecord(domain.ActivityIdle)
			rec.Harness = tc.harness
			if got := m.composerReadyForAutomaticInput(context.Background(), rec); got != tc.ready {
				t.Fatalf("ready = %v, want %v", got, tc.ready)
			}
		})
	}
	m, _, _ := draftProbeManager(claudecode.New(), "")
	for _, state := range []domain.ActivityState{domain.ActivityActive, domain.ActivityWaitingInput, domain.ActivityBlocked, domain.ActivityExited} {
		if m.composerReadyForAutomaticInput(context.Background(), draftProbeRecord(state)) {
			t.Fatalf("%s session is ready", state)
		}
	}
}
