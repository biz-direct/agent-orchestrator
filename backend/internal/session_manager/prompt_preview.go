package sessionmanager

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// ErrUnknownPromptRole is returned for a role other than orchestrator or worker.
var ErrUnknownPromptRole = errors.New("unknown prompt role")

// ErrUnknownPromptProject is returned when the project to preview is not registered.
var ErrUnknownPromptProject = errors.New("unknown project")

// Prompt roles accepted by the preview methods.
const (
	PromptRoleOrchestrator = string(sessionPromptRoleOrchestrator)
	PromptRoleWorker       = string(sessionPromptRoleWorker)
)

// PromptSample are the stand-in project values the built-in view renders with.
type PromptSample struct {
	ProjectID     string `json:"projectId"`
	ProjectName   string `json:"projectName"`
	Repo          string `json:"repo"`
	DefaultBranch string `json:"defaultBranch"`
	Path          string `json:"path"`
	// OrchestratorSessionID is the stand-in used where a worker prompt names its orchestrator.
	OrchestratorSessionID string `json:"orchestratorSessionId"`
}

// BuiltinPrompts is AO's fixed prompt text for each role, rendered with sample
// project values and none of the user's rules.
type BuiltinPrompts struct {
	Sample PromptSample `json:"sample"`
	// Orchestrator is a project orchestrator's prompt.
	Orchestrator []PromptSection `json:"orchestrator"`
	// Worker is a project worker's prompt, with an active orchestrator.
	Worker []PromptSection `json:"worker"`
	// StandaloneWorker is the prompt of a worker not attached to any project.
	StandaloneWorker []PromptSection `json:"standaloneWorker"`
}

// BuiltinPrompts renders the built-in prompts from the same assembly path a
// spawn uses, so what the user reads cannot drift from what agents get.
func (m *Manager) BuiltinPrompts() BuiltinPrompts {
	sample := PromptSample{
		ProjectID:             "sample-project",
		ProjectName:           "Sample Project",
		Repo:                  "https://github.com/example/sample-project",
		DefaultBranch:         "main",
		Path:                  "/path/to/sample-project",
		OrchestratorSessionID: "sample-project-orchestrator-1",
	}
	project := promptProject{ID: sample.ProjectID, Name: sample.ProjectName, Repo: sample.Repo, DefaultBranch: sample.DefaultBranch, Path: sample.Path}
	return BuiltinPrompts{
		Sample:           sample,
		Orchestrator:     builtinOnly(buildSystemPromptSections(systemPromptConfig{Role: sessionPromptRoleOrchestrator, Project: project})),
		Worker:           builtinOnly(buildSystemPromptSections(systemPromptConfig{Role: sessionPromptRoleWorker, Project: project, OrchestratorSessionID: sample.OrchestratorSessionID})),
		StandaloneWorker: builtinOnly(buildSystemPromptSections(systemPromptConfig{Role: sessionPromptRoleWorker, Standalone: true})),
	}
}

func builtinOnly(sections []PromptSection) []PromptSection {
	out := make([]PromptSection, 0, len(sections))
	for _, section := range sections {
		if section.Layer == PromptLayerBuiltin {
			out = append(out, section)
		}
	}
	return out
}

func promptKindForRole(role string) (domain.SessionKind, error) {
	switch role {
	case PromptRoleOrchestrator:
		return domain.KindOrchestrator, nil
	case PromptRoleWorker:
		return domain.KindWorker, nil
	default:
		return "", ErrUnknownPromptRole
	}
}

// ErrUnknownPromptMode is returned for an interface mode other than chat or tui.
var ErrUnknownPromptMode = errors.New("unknown prompt mode")

// effectivePromptMode resolves the interface a new session of kind would get
// when the caller names none: orchestrators default to Chat, workers follow the
// daemon preference, and either falls back to TUI when Chat is unavailable.
func (m *Manager) effectivePromptMode(ctx context.Context, kind domain.SessionKind) domain.SessionMode {
	mode := m.resolveSessionMode(ctx, kind, "")
	if kind == domain.KindOrchestrator {
		mode = domain.SessionModeChat
	}
	if mode == domain.SessionModeChat && m.chat == nil {
		return domain.SessionModeTUI
	}
	return mode
}

// EffectivePrompt assembles the prompt a new session of role would get in the
// project right now: built-in, global rules, project rules, rules file, and the
// per-session runtime blocks. mode is "chat" or "tui"; empty resolves the mode a
// spawn would use by default (it does not probe whether the chosen agent can run
// Chat, which can still make a real spawn fall back to TUI). A broken rules file
// fails the call, exactly as it would fail a spawn. Session-specific values use
// the stand-in id. The resolved mode is returned.
func (m *Manager) EffectivePrompt(ctx context.Context, projectID domain.ProjectID, role, mode string) ([]PromptSection, string, error) {
	kind, err := promptKindForRole(role)
	if err != nil {
		return nil, "", err
	}
	var resolved domain.SessionMode
	switch mode {
	case "":
		resolved = m.effectivePromptMode(ctx, kind)
	case string(domain.SessionModeChat), string(domain.SessionModeTUI):
		resolved = domain.SessionMode(mode)
	default:
		return nil, "", ErrUnknownPromptMode
	}
	if _, ok, err := m.store.GetProject(ctx, string(projectID)); err != nil {
		return nil, "", err
	} else if !ok {
		return nil, "", ErrUnknownPromptProject
	}
	sections, err := m.buildSystemPromptSections(ctx, kind, projectID, "<session-id>", "", resolved == domain.SessionModeChat)
	return sections, string(resolved), err
}

// Prompt freshness values reported per running session.
const (
	// PromptFreshnessCurrent: the session's prompt equals what a new one would get.
	PromptFreshnessCurrent = "current"
	// PromptFreshnessStale: the session runs an older prompt; it picks up the
	// new rules on its next restore.
	PromptFreshnessStale = "stale"
	// PromptFreshnessUnknown: the session's prompt could not be compared.
	PromptFreshnessUnknown = "unknown"
)

// PromptSession is a running session and whether its prompt matches the rules
// a new session of the same kind would get.
type PromptSession struct {
	SessionID string `json:"sessionId"`
	ProjectID string `json:"projectId"`
	Role      string `json:"role" enum:"orchestrator,worker"`
	Freshness string `json:"freshness" enum:"current,stale,unknown"`
	// BuiltinOutOfDate is true when the session's agent was launched with
	// built-in instructions older than the current ones. False when they are
	// current or unknown, such as for a session launched before this was recorded.
	BuiltinOutOfDate bool `json:"builtinOutOfDate,omitempty"`
}

// PromptSessions lists the live sessions of role (in projectID, or in every
// project when it is empty) with whether each still uses an older prompt. It
// compares the rules digest recorded at the last launch with the saved rules.
func (m *Manager) PromptSessions(ctx context.Context, projectID domain.ProjectID, role string) ([]PromptSession, error) {
	kind, err := promptKindForRole(role)
	if err != nil {
		return nil, err
	}
	recs, err := m.store.ListAllSessions(ctx)
	if err != nil {
		return nil, err
	}
	out := []PromptSession{}
	for _, rec := range recs {
		if rec.Kind != kind || rec.IsTerminated || (projectID != "" && rec.ProjectID != projectID) {
			continue
		}
		out = append(out, PromptSession{
			SessionID:        string(rec.ID),
			ProjectID:        string(rec.ProjectID),
			Role:             role,
			Freshness:        m.promptFreshness(ctx, rec),
			BuiltinOutOfDate: m.builtinPromptOutOfDate(rec.ID),
		})
	}
	return out, nil
}

// rulesFingerprintFile records, per session, a digest of the standing rules in
// the prompt it was last launched with.
const rulesFingerprintFile = "rules.sha256"

// rulesFingerprint digests only the user-controlled layers (global, project,
// rules file). Built-in and per-session text, and later additions such as an
// agent-switch continuation, are left out so they can never read as a stale rule.
func rulesFingerprint(sections []PromptSection) string {
	h := sha256.New()
	for _, section := range sections {
		switch section.Layer {
		case PromptLayerGlobal, PromptLayerProject, PromptLayerFile:
			h.Write([]byte(section.Layer))
			h.Write([]byte{0})
			h.Write([]byte(section.Text))
			h.Write([]byte{0})
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

// commitAppliedRules makes the rules staged by the last prompt build for id the
// applied ones. It runs only after the launch they were built for succeeded, so a
// preflight failure, cancellation, or rollback leaves the previous digest alone.
// Best effort: a failed write only makes the session report "unknown".
func (m *Manager) commitAppliedRules(id domain.SessionID) {
	m.commitBuiltinPrompt(id)
	staged, ok := m.pendingRules.LoadAndDelete(id)
	if !ok {
		return
	}
	fingerprint, _ := staged.(string)
	m.writeAppliedRules(id, fingerprint)
}

func (m *Manager) writeAppliedRules(id domain.SessionID, fingerprint string) {
	dir := m.systemPromptDir(id)
	if dir == "" || id == "" || fingerprint == "" {
		return
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return
	}
	_ = os.WriteFile(filepath.Join(dir, rulesFingerprintFile), []byte(fingerprint+"\n"), 0o600)
}

// appliedRules reads the rules digest the session's agent last received.
// known is false when none was ever recorded.
func (m *Manager) appliedRules(id domain.SessionID) (fingerprint string, known bool) {
	dir := m.systemPromptDir(id)
	if dir == "" {
		return "", false
	}
	applied, err := os.ReadFile(filepath.Join(dir, rulesFingerprintFile))
	if err != nil {
		return "", false
	}
	fingerprint = strings.TrimSpace(string(applied))
	return fingerprint, fingerprint != ""
}

// noRulesFingerprint is the digest of a prompt with no user-controlled rules.
var noRulesFingerprint = rulesFingerprint(nil)

// rulesNoticeBudget bounds one rules-changed notice: waiting for the resumed
// agent to accept input, then the confirmed send.
var rulesNoticeBudget = 3 * time.Minute

// takeStagedRules removes the rules digest staged by the last prompt build for
// id, so the launch that follows does not record it as applied.
func (m *Manager) takeStagedRules(id domain.SessionID) string {
	m.dropStagedBuiltinPrompt(id)
	staged, ok := m.pendingRules.LoadAndDelete(id)
	if !ok {
		return ""
	}
	fingerprint, _ := staged.(string)
	return fingerprint
}

// settleResumedRules runs after a launch that resumed the session's stored
// native conversation, with the rules digest its prompt build staged. Claude
// Code and Codex keep the system prompt a conversation started with whatever a
// resume passes (Claude Code pins it in the transcript, Codex records developer
// instructions once at thread start), so the rebuilt prompt did not reach the
// agent. When the rules differ from those it last received, the current rules
// are delivered as an AO notice, and recorded as applied only once that
// delivery is confirmed. Unchanged rules send nothing.
func (m *Manager) settleResumedRules(id domain.SessionID, staged string) {
	if staged == "" {
		return
	}
	applied, known := m.appliedRules(id)
	if known && applied == staged {
		return
	}
	if !known && staged == noRulesFingerprint {
		// Nothing recorded and no rules to give: the agent has none to miss.
		m.writeAppliedRules(id, staged)
		return
	}
	if _, inFlight := m.rulesNotices.LoadOrStore(id, struct{}{}); inFlight {
		return
	}
	m.runInBackground(func() {
		defer m.rulesNotices.Delete(id)
		m.deliverRulesNotice(id)
	})
}

// deliverRulesNotice sends a resumed session the rules it should follow now,
// rebuilt at delivery time so a later edit is not lost, and records them as
// applied after the confirmed send.
func (m *Manager) deliverRulesNotice(id domain.SessionID) {
	base := m.backgroundContext
	if base == nil {
		base = context.Background()
	}
	ctx, cancel := context.WithTimeout(base, rulesNoticeBudget)
	defer cancel()
	rec, err := m.getRecord(ctx, id)
	if err != nil || rec.IsTerminated {
		return
	}
	sections, err := m.buildSystemPromptSections(ctx, rec.Kind, rec.ProjectID, rec.ID, rec.RequestedOutput, domain.NormalizeSessionMode(rec.Mode) == domain.SessionModeChat)
	if err != nil {
		m.logger.Warn("rules notice: build current rules", "sessionID", id, "error", err)
		return
	}
	fingerprint := rulesFingerprint(sections)
	if applied, known := m.appliedRules(id); known && applied == fingerprint {
		return
	}
	if err := m.waitForWakeInput(ctx, id); err != nil {
		m.logger.Warn("rules notice: resumed session not ready", "sessionID", id, "error", err)
		return
	}
	notice := rulesChangedNotice(sections)
	if err := m.sendWithConfirmationStop(ctx, id, notice, "", ports.MessageDeliveryOptions{InteractionAt: m.clock()}, nil); err != nil {
		// Not recorded: the session stays stale and the next resume tries again.
		m.logger.Warn("rules notice: delivery not confirmed", "sessionID", id, "error", err)
		return
	}
	m.writeAppliedRules(id, fingerprint)
}

// rulesChangedNotice is the AO message that carries the current user-controlled
// rule layers to a session whose agent still runs an older prompt.
func rulesChangedNotice(sections []PromptSection) string {
	var rules []string
	for _, section := range sections {
		switch section.Layer {
		case PromptLayerGlobal, PromptLayerProject, PromptLayerFile:
			if text := strings.TrimSpace(section.Text); text != "" {
				rules = append(rules, text)
			}
		}
	}
	var b strings.Builder
	b.WriteString("[AO] Your standing rules changed after this conversation started. A resumed conversation keeps the system prompt it began with, so AO delivers the current rules here. ")
	if len(rules) == 0 {
		b.WriteString("There are no global or project rules and no rules file now. Disregard any global rules, project rules, or rules file you were given earlier in this conversation; your built-in AO instructions still apply.")
		return b.String()
	}
	b.WriteString("The rules below replace any global rules, project rules, or rules file you were given earlier in this conversation (including none). Follow them from now on; your built-in AO instructions still apply.\n\n")
	b.WriteString(strings.Join(rules, "\n\n"))
	return b.String()
}

func (m *Manager) promptFreshness(ctx context.Context, rec domain.SessionRecord) string {
	dir := m.systemPromptDir(rec.ID)
	if dir == "" {
		return PromptFreshnessUnknown
	}
	applied, err := os.ReadFile(filepath.Join(dir, rulesFingerprintFile))
	if err != nil {
		return PromptFreshnessUnknown
	}
	sections, err := m.buildSystemPromptSections(ctx, rec.Kind, rec.ProjectID, rec.ID, rec.RequestedOutput, domain.NormalizeSessionMode(rec.Mode) == domain.SessionModeChat)
	if err != nil {
		return PromptFreshnessUnknown
	}
	if strings.TrimSpace(string(applied)) == rulesFingerprint(sections) {
		return PromptFreshnessCurrent
	}
	return PromptFreshnessStale
}
