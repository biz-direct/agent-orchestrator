package sessionmanager

import (
	"errors"
	"strings"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// noticeManager is a manager whose worker mer-1 was launched with "Old rule."
// and whose background work is collected, so a test runs it when it chooses.
func noticeManager(t *testing.T) (*Manager, *fakeStore, *fakeMessenger, *[]func()) {
	t.Helper()
	st := newFakeStore()
	st.projects["mer"] = domain.ProjectRecord{ID: "mer", Config: domain.ProjectConfig{AgentRules: "Old rule."}}
	st.sessions["mer-1"] = pastStartupGate(domain.SessionRecord{ID: "mer-1", ProjectID: "mer", Kind: domain.KindWorker,
		Metadata: domain.SessionMetadata{RuntimeHandleID: "tmux-mer-1"}})
	messenger := &fakeMessenger{}
	m := New(Deps{Runtime: &fakeRuntime{}, Store: st, Messenger: messenger, DataDir: t.TempDir()})
	deferred := &[]func(){}
	m.runBackground = func(work func()) { *deferred = append(*deferred, work) }
	if _, err := m.buildSystemPrompt(ctx, domain.KindWorker, "mer", "mer-1", "", false); err != nil {
		t.Fatal(err)
	}
	m.commitAppliedRules("mer-1")
	return m, st, messenger, deferred
}

func setAgentRules(st *fakeStore, rules string) {
	project := st.projects["mer"]
	project.Config.AgentRules = rules
	st.projects["mer"] = project
}

// stageResume builds the prompt a resume launch would, and takes its staged
// rules as the resume paths do.
func stageResume(t *testing.T, m *Manager) string {
	t.Helper()
	if _, err := m.buildSystemPrompt(ctx, domain.KindWorker, "mer", "mer-1", "", false); err != nil {
		t.Fatal(err)
	}
	return m.takeStagedRules("mer-1")
}

func runDeferred(deferred *[]func()) int {
	work := *deferred
	*deferred = nil
	for _, w := range work {
		w()
	}
	return len(work)
}

func TestSettleResumedRules_UnchangedRulesSendNothing(t *testing.T) {
	m, _, messenger, deferred := noticeManager(t)
	m.settleResumedRules("mer-1", stageResume(t, m))
	if n := runDeferred(deferred); n != 0 || len(messenger.msgs) != 0 {
		t.Fatalf("unchanged rules: %d background jobs, sent %q; want none", n, messenger.msgs)
	}
	if got := freshnessOf(t, m, "mer-1"); got != PromptFreshnessCurrent {
		t.Fatalf("freshness = %q, want current", got)
	}
}

func TestSettleResumedRules_ChangedRulesDeliverNoticeOnce(t *testing.T) {
	m, st, messenger, deferred := noticeManager(t)
	setAgentRules(st, "New rule.")

	staged := stageResume(t, m)
	// The resume launch itself records nothing: the agent still has the old rules.
	m.commitAppliedRules("mer-1")
	if got := freshnessOf(t, m, "mer-1"); got != PromptFreshnessStale {
		t.Fatalf("after resume launch = %q, want stale", got)
	}
	m.settleResumedRules("mer-1", staged)
	// A second resume while the notice is in flight does not queue another.
	m.settleResumedRules("mer-1", stageResume(t, m))
	if n := runDeferred(deferred); n != 1 {
		t.Fatalf("background jobs = %d, want 1", n)
	}
	if len(messenger.msgs) != 1 {
		t.Fatalf("sent %d messages, want 1: %q", len(messenger.msgs), messenger.msgs)
	}
	sent := messenger.msgs[0]
	if !strings.Contains(sent, "[AO] Your standing rules changed") || !strings.Contains(sent, "New rule.") || strings.Contains(sent, "Old rule.") {
		t.Fatalf("notice = %q", sent)
	}
	if !strings.Contains(sent, "replace any global rules, project rules, or rules file") {
		t.Fatalf("notice does not say it replaces earlier rules: %q", sent)
	}
	if got := freshnessOf(t, m, "mer-1"); got != PromptFreshnessCurrent {
		t.Fatalf("after confirmed notice = %q, want current", got)
	}
	// Repeated resumes after delivery: nothing more.
	m.settleResumedRules("mer-1", stageResume(t, m))
	if n := runDeferred(deferred); n != 0 || len(messenger.msgs) != 1 {
		t.Fatalf("repeat resume: %d jobs, %d messages; want 0 and 1", n, len(messenger.msgs))
	}
}

func TestSettleResumedRules_FailedDeliveryStaysStale(t *testing.T) {
	m, st, messenger, deferred := noticeManager(t)
	setAgentRules(st, "New rule.")
	messenger.err = errors.New("pane gone")
	m.settleResumedRules("mer-1", stageResume(t, m))
	runDeferred(deferred)
	if got := freshnessOf(t, m, "mer-1"); got != PromptFreshnessStale {
		t.Fatalf("after failed notice = %q, want stale", got)
	}
	// The next resume tries again and records the rules once it is delivered.
	messenger.err = nil
	messenger.msgs = nil
	m.settleResumedRules("mer-1", stageResume(t, m))
	if n := runDeferred(deferred); n != 1 || len(messenger.msgs) != 1 {
		t.Fatalf("retry: %d jobs, %d messages; want 1 and 1", n, len(messenger.msgs))
	}
	if got := freshnessOf(t, m, "mer-1"); got != PromptFreshnessCurrent {
		t.Fatalf("after retried notice = %q, want current", got)
	}
}

func TestSettleResumedRules_ClearedRulesSayThereAreNone(t *testing.T) {
	m, st, messenger, deferred := noticeManager(t)
	setAgentRules(st, "")
	m.settleResumedRules("mer-1", stageResume(t, m))
	runDeferred(deferred)
	if len(messenger.msgs) != 1 {
		t.Fatalf("sent %q, want one notice", messenger.msgs)
	}
	if sent := messenger.msgs[0]; !strings.Contains(sent, "There are no global or project rules and no rules file now") || strings.Contains(sent, "Old rule.") {
		t.Fatalf("cleared-rules notice = %q", sent)
	}
	if got := freshnessOf(t, m, "mer-1"); got != PromptFreshnessCurrent {
		t.Fatalf("after notice = %q, want current", got)
	}
}

func TestSettleResumedRules_UnrecordedSessionWithoutRulesRecordsSilently(t *testing.T) {
	m, st, messenger, deferred := noticeManager(t)
	st.sessions["mer-2"] = pastStartupGate(domain.SessionRecord{ID: "mer-2", ProjectID: "mer", Kind: domain.KindWorker})
	setAgentRules(st, "")
	if _, err := m.buildSystemPrompt(ctx, domain.KindWorker, "mer", "mer-2", "", false); err != nil {
		t.Fatal(err)
	}
	m.settleResumedRules("mer-2", m.takeStagedRules("mer-2"))
	if n := runDeferred(deferred); n != 0 || len(messenger.msgs) != 0 {
		t.Fatalf("no rules to give: %d jobs, sent %q", n, messenger.msgs)
	}
	if got := freshnessOf(t, m, "mer-2"); got != PromptFreshnessCurrent {
		t.Fatalf("freshness = %q, want current", got)
	}
}

func TestSettleResumedRules_UnrecordedSessionWithRulesGetsNotice(t *testing.T) {
	m, st, messenger, deferred := noticeManager(t)
	st.sessions["mer-2"] = pastStartupGate(domain.SessionRecord{ID: "mer-2", ProjectID: "mer", Kind: domain.KindWorker,
		Metadata: domain.SessionMetadata{RuntimeHandleID: "tmux-mer-2"}})
	if _, err := m.buildSystemPrompt(ctx, domain.KindWorker, "mer", "mer-2", "", false); err != nil {
		t.Fatal(err)
	}
	m.settleResumedRules("mer-2", m.takeStagedRules("mer-2"))
	if n := runDeferred(deferred); n != 1 || len(messenger.msgs) != 1 || !strings.Contains(messenger.msgs[0], "Old rule.") {
		t.Fatalf("%d jobs, sent %q; want one notice with the rules", n, messenger.msgs)
	}
}

// A native terminal resume continues the stored conversation, which keeps its
// original prompt (#245): the launch must not record the new rules, and the
// resumed agent gets them as a notice instead.
func TestResumeAgent_NativeResumeDeliversChangedRules(t *testing.T) {
	runtime := &fakeRestartRuntime{fakeRuntime: &fakeRuntime{aliveByHandle: map[string]bool{"tmux-mer-1": true}}}
	agent := supervisedLaunchAgent{launchArgvAgent{argv: []string{"codex", "resume", "agent-x"}}}
	m, st, _ := newExitedResumeManager(t, runtime, agent)
	deferred := &[]func(){}
	m.runBackground = func(work func()) { *deferred = append(*deferred, work) }
	setAgentRules(st, "Old rule.")
	if _, err := m.buildSystemPrompt(ctx, domain.KindWorker, "mer", "mer-1", "", false); err != nil {
		t.Fatal(err)
	}
	m.commitAppliedRules("mer-1")
	setAgentRules(st, "New rule.")

	result, err := m.ResumeAgentWithMode(ctx, "mer-1")
	if err != nil {
		t.Fatal(err)
	}
	if result.Mode != RestoreModeNative {
		t.Fatalf("resume mode = %q, want native", result.Mode)
	}
	if got := freshnessOf(t, m, "mer-1"); got != PromptFreshnessStale {
		t.Fatalf("after native resume = %q, want stale until the notice lands", got)
	}
	if len(*deferred) != 1 {
		t.Fatalf("background jobs = %d, want one rules notice", len(*deferred))
	}

	// Unchanged rules on the next resume schedule nothing.
	m2, st2, _ := newExitedResumeManager(t, &fakeRestartRuntime{fakeRuntime: &fakeRuntime{aliveByHandle: map[string]bool{"tmux-mer-1": true}}}, agent)
	deferred2 := &[]func(){}
	m2.runBackground = func(work func()) { *deferred2 = append(*deferred2, work) }
	setAgentRules(st2, "Same rule.")
	if _, err := m2.buildSystemPrompt(ctx, domain.KindWorker, "mer", "mer-1", "", false); err != nil {
		t.Fatal(err)
	}
	m2.commitAppliedRules("mer-1")
	if _, err := m2.ResumeAgentWithMode(ctx, "mer-1"); err != nil {
		t.Fatal(err)
	}
	if len(*deferred2) != 0 {
		t.Fatalf("unchanged rules scheduled %d notices, want none", len(*deferred2))
	}
	if got := freshnessOf(t, m2, "mer-1"); got != PromptFreshnessCurrent {
		t.Fatalf("unchanged rules after resume = %q, want current", got)
	}
}

func TestRulesChangedNotice_OnlyUserLayers(t *testing.T) {
	notice := rulesChangedNotice([]PromptSection{
		{Layer: PromptLayerBuiltin, Text: "built-in role"},
		{Layer: PromptLayerGlobal, Text: "## Global Worker Rules\nglobal rule"},
		{Layer: PromptLayerProject, Text: "## Project Rules\nproject rule"},
		{Layer: PromptLayerRuntime, Text: "runtime block"},
	})
	if !strings.HasPrefix(notice, "[AO] ") || !strings.Contains(notice, "global rule") || !strings.Contains(notice, "project rule") {
		t.Fatalf("notice = %q", notice)
	}
	if strings.Contains(notice, "built-in role") || strings.Contains(notice, "runtime block") {
		t.Fatalf("notice carries non-rule layers: %q", notice)
	}
}

func chatNoticeManager(t *testing.T, launcher *recordingLauncher) (*Manager, *fakeStore, *[]func()) {
	t.Helper()
	m, st, _ := newChatManager(t, launcher)
	deferred := &[]func(){}
	m.runBackground = func(work func()) { *deferred = append(*deferred, work) }
	seedChatResumeSession(st, domain.ActivityExited)
	setAgentRules(st, "Old rule.")
	if _, err := m.buildSystemPrompt(ctx, domain.KindWorker, "mer", "mer-1", "", true); err != nil {
		t.Fatal(err)
	}
	m.commitAppliedRules("mer-1")
	setAgentRules(st, "New rule.")
	return m, st, deferred
}

// A Chat resume of the stored provider conversation keeps the provider's
// original prompt: the new rules arrive as a queued AO notice.
func TestResumeChat_ContinuedConversationDeliversChangedRules(t *testing.T) {
	launcher := &recordingLauncher{providerConversationID: "thread-existing"}
	m, _, deferred := chatNoticeManager(t, launcher)
	if _, err := m.ResumeAgentWithMode(ctx, "mer-1"); err != nil {
		t.Fatal(err)
	}
	if len(launcher.started) != 1 || !strings.Contains(launcher.started[0].SystemPrompt, "New rule.") {
		t.Fatalf("resume should still pass the rebuilt prompt: %+v", launcher.started)
	}
	if got := freshnessOf(t, m, "mer-1"); got != PromptFreshnessStale {
		t.Fatalf("after resume launch = %q, want stale", got)
	}
	if n := runDeferred(deferred); n != 1 {
		t.Fatalf("background jobs = %d, want one rules notice", n)
	}
	if len(launcher.relayed) != 1 || !strings.Contains(launcher.relayed[0], "New rule.") || !strings.HasPrefix(launcher.relayed[0], "[AO] ") {
		t.Fatalf("relayed = %q, want one AO rules notice", launcher.relayed)
	}
	if got := freshnessOf(t, m, "mer-1"); got != PromptFreshnessCurrent {
		t.Fatalf("after notice = %q, want current", got)
	}
}

// A live reconnect applies nothing and sends nothing: the session stays stale.
func TestResumeChat_LiveReconnectSendsNoNotice(t *testing.T) {
	launcher := &recordingLauncher{providerConversationID: "thread-existing", liveReconnect: true}
	m, _, deferred := chatNoticeManager(t, launcher)
	if _, err := m.ResumeAgentWithMode(ctx, "mer-1"); err != nil {
		t.Fatal(err)
	}
	if n := runDeferred(deferred); n != 0 || len(launcher.relayed) != 0 {
		t.Fatalf("live reconnect: %d jobs, relayed %q; want none", n, launcher.relayed)
	}
	if got := freshnessOf(t, m, "mer-1"); got != PromptFreshnessStale {
		t.Fatalf("after live reconnect = %q, want stale", got)
	}
}
