package sessionmanager

import (
	"context"
	"regexp"
	"strings"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// automaticInputMenuLines is how many of the screen's last lines are searched
// for a selection menu.
const automaticInputMenuLines = 16

var (
	terminalEscape = regexp.MustCompile(`\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)|\x1b\[[0-9;?<=>]*[ -/]*[@-~]|\x1b[@-Z\\-_]`)
	// selectedMenuOption is a numbered option under a selection cursor: Claude
	// Code's usage-limit options and Codex's pickers draw one this way.
	selectedMenuOption = regexp.MustCompile(`^\s*[❯›>▶]\s*\d+[.)]\s`)
)

// ComposerReadyForAutomaticInput reports whether a terminal session's screen
// positively shows its agent idle at an empty composer, in every one of
// sendComposerDraftSamples captures, so a message AO types with Enter can only
// become a prompt. Unlike the draft guard it fails closed: a menu (an
// agent's usage-limit options, a model switch, an approval), a decision, a
// draft, a frame it cannot classify, or a screen it cannot read is not ready.
func (m *Manager) ComposerReadyForAutomaticInput(ctx context.Context, id domain.SessionID) (bool, error) {
	rec, ok, err := m.store.GetSession(ctx, id)
	if err != nil || !ok {
		return false, err
	}
	return m.composerReadyForAutomaticInput(ctx, rec), nil
}

func (m *Manager) composerReadyForAutomaticInput(ctx context.Context, rec domain.SessionRecord) bool {
	if rec.IsTerminated || domain.NormalizeSessionMode(rec.Mode) != domain.SessionModeTUI || rec.Activity.State != domain.ActivityIdle || m.agents == nil {
		return false
	}
	agent, ok := m.agents.Agent(rec.Harness)
	if !ok {
		return false
	}
	inspector, ok := agent.(ports.TerminalSurfaceInspector)
	if !ok {
		return false
	}
	styled, ok := m.runtime.(ports.StyledTerminalOutputReader)
	if !ok {
		return false
	}
	handle := runtimeHandle(rec.Metadata)
	if handle.ID == "" {
		return false
	}
	poll, settle, limit := m.composerProbeTiming()
	probeCtx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	if !settleAfterInput(probeCtx, m.lastTerminalInputAt(rec), settle) {
		return false
	}
	for i := 0; i < sendComposerDraftSamples; i++ {
		if i > 0 {
			select {
			case <-probeCtx.Done():
				return false
			case <-time.After(poll):
			}
		}
		output, err := styled.GetStyledOutput(probeCtx, handle, sendComposerProbeLines)
		if err != nil {
			return false
		}
		observation := inspector.InspectTerminalSurface(output)
		if observation.Work != ports.TerminalSurfaceWorkIdle || observation.Composer != ports.TerminalComposerEmpty || selectionMenuVisible(output) {
			return false
		}
	}
	return true
}

// selectionMenuVisible reports a numbered option under a selection cursor in
// the screen's last lines.
func selectionMenuVisible(output string) bool {
	lines := strings.Split(terminalEscape.ReplaceAllString(output, ""), "\n")
	for _, line := range lines[max(0, len(lines)-automaticInputMenuLines):] {
		if selectedMenuOption.MatchString(strings.ReplaceAll(line, "\u00a0", " ")) {
			return true
		}
	}
	return false
}
