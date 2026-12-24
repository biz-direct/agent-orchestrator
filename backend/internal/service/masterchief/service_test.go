package masterchief_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	"github.com/aoagents/agent-orchestrator/backend/internal/service/masterchief"
	sessionsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/session"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/sqlitetest"
)

var local = masterchief.Caller{Kind: domain.MasterChiefCallerLocal, RequestID: "req-local"}

type fakeSessions struct {
	sessions []domain.Session
	calls    int
	err      error
}

func (f *fakeSessions) List(_ context.Context, filter sessionsvc.ListFilter) ([]domain.Session, error) {
	f.calls++
	if !filter.OrchestratorOnly {
		panic("inspection must list orchestrators only")
	}
	return f.sessions, f.err
}

func newService(st *sqlite.Store, sessions masterchief.Sessions, live map[domain.SessionID]bool) *masterchief.Service {
	return masterchief.New(masterchief.Deps{Store: st, Sessions: sessions, LiveChat: func(id domain.SessionID) bool { return live[id] }})
}

func TestActivationMakesOneIdentityThatSurvivesRestartAndPause(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := sqlitetest.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	svc := newService(st, &fakeSessions{}, nil)

	before, err := svc.Status(ctx, local)
	if err != nil || before.State != domain.MasterChiefOff || before.Identity != nil {
		t.Fatalf("first run = %+v, %v; want off with no identity", before, err)
	}

	var wg sync.WaitGroup
	results := make([]masterchief.Status, 8)
	errs := make([]error, 8)
	for i := range results {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i], errs[i] = svc.SetActive(ctx, local, true, 0)
		}(i)
	}
	wg.Wait()
	for i := range results {
		if errs[i] != nil {
			t.Fatalf("activation %d: %v", i, errs[i])
		}
		if results[i].Identity.ChiefID != results[0].Identity.ChiefID || results[i].Identity.HomeThreadID != results[0].Identity.HomeThreadID {
			t.Fatalf("activation %d made another identity: %+v vs %+v", i, results[i].Identity, results[0].Identity)
		}
	}
	first := *results[0].Identity

	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	restarted, err := sqlite.OpenPreMigrated(dir)
	if err != nil {
		t.Fatalf("reopen after restart: %v", err)
	}
	t.Cleanup(func() { _ = restarted.Close() })
	reopened := newService(restarted, &fakeSessions{}, nil)
	after, err := reopened.Status(ctx, local)
	if err != nil || after.State != domain.MasterChiefActive || after.Identity.ChiefID != first.ChiefID || after.Identity.HomeThreadID != first.HomeThreadID {
		t.Fatalf("after restart = %+v, %v; want the same active identity", after, err)
	}

	paused, err := reopened.SetActive(ctx, local, false, first.Version)
	if err != nil || paused.State != domain.MasterChiefPaused || paused.Identity.Epoch != first.Epoch+1 || paused.Identity.Version != first.Version+1 {
		t.Fatalf("pause = %+v, %v; want paused with the next epoch and version", paused, err)
	}
	var denied *masterchief.DeniedError
	if _, err := reopened.Authorize(ctx, local, domain.MasterChiefActionInboxUpdate); !errors.As(err, &denied) || denied.Reason != domain.MasterChiefReasonPaused {
		t.Fatalf("an operation while paused = %v, want denied paused", err)
	}
	if _, err := reopened.SetActive(ctx, local, true, first.Version); !isConflict(err) {
		t.Fatalf("resume at a stale version = %v, want a version conflict", err)
	}
	resumed, err := reopened.SetActive(ctx, local, true, paused.Identity.Version)
	if err != nil || resumed.State != domain.MasterChiefActive || resumed.Identity.ChiefID != first.ChiefID || resumed.Identity.Epoch != paused.Identity.Epoch+1 {
		t.Fatalf("resume = %+v, %v; want the same identity on the next epoch", resumed, err)
	}
}

func TestPolicyDenialsWinAndAreRecordedWithoutContent(t *testing.T) {
	ctx := context.Background()
	st := sqlitetest.MustOpen(t)
	svc := newService(st, &fakeSessions{}, nil)

	if _, err := svc.Inspect(ctx, local, "", 0); reasonOf(err) != domain.MasterChiefReasonNotActive {
		t.Fatalf("inspect before activation = %v, want not_active", err)
	}
	grant := masterchief.Caller{Kind: domain.MasterChiefCallerGrant, RequestID: "req-grant"}
	if _, err := svc.SetActive(ctx, grant, true, 0); reasonOf(err) != domain.MasterChiefReasonScopeDenied {
		t.Fatalf("activation by a grant = %v, want scope_denied", err)
	}
	if _, err := svc.SetActive(ctx, local, true, 0); err != nil {
		t.Fatalf("activate: %v", err)
	}
	agent := masterchief.Caller{Kind: domain.MasterChiefCallerAgent, RequestID: "req-agent"}
	if _, err := svc.Status(ctx, agent); reasonOf(err) != domain.MasterChiefReasonAgentCaller {
		t.Fatalf("read by an agent = %v, want agent_caller", err)
	}
	if err := svc.Consult(ctx, local); reasonOf(err) != domain.MasterChiefReasonUnsupportedConsultation {
		t.Fatalf("consult = %v, want unsupported_consultation", err)
	}
	if err := svc.AuthorizeEgress(ctx, local, masterchief.EgressRequest{ProviderAccount: "claude:default", EvidenceCount: 3}); reasonOf(err) != domain.MasterChiefReasonNoCertifiedModel {
		t.Fatalf("egress = %v, want no_certified_model", err)
	}

	decisions, err := st.MasterChiefDecisions(ctx, 50)
	if err != nil {
		t.Fatal(err)
	}
	got := map[domain.MasterChiefReason]domain.MasterChiefDecision{}
	for _, d := range decisions {
		got[d.Reason] = d
	}
	for _, want := range []struct {
		reason    domain.MasterChiefReason
		requestID string
		allowed   bool
	}{
		{domain.MasterChiefReasonNotActive, "req-local", false},
		{domain.MasterChiefReasonScopeDenied, "req-grant", false},
		{domain.MasterChiefReasonAgentCaller, "req-agent", false},
		{domain.MasterChiefReasonUnsupportedConsultation, "req-local", false},
		{domain.MasterChiefReasonNoCertifiedModel, "req-local", false},
		{domain.MasterChiefReasonAllowed, "req-local", true},
	} {
		d, ok := got[want.reason]
		if !ok || d.RequestID != want.requestID || d.Allowed != want.allowed {
			t.Errorf("decision %s = %+v (found %v), want request %s allowed=%v", want.reason, d, ok, want.requestID, want.allowed)
		}
	}
	egress := got[domain.MasterChiefReasonNoCertifiedModel]
	if egress.EgressProvider != "claude:default" || egress.EgressEvidenceCount != 3 {
		t.Errorf("egress decision = %+v, want the provider account and evidence count", egress)
	}
	if len(decisions) != 6 {
		t.Errorf("recorded %d decisions, want 6: allowed reads are not kept", len(decisions))
	}
}

func TestEvaluate(t *testing.T) {
	cases := []struct {
		state  domain.MasterChiefState
		caller domain.MasterChiefCallerKind
		action domain.MasterChiefAction
		want   domain.MasterChiefReason
	}{
		{domain.MasterChiefOff, domain.MasterChiefCallerLocal, domain.MasterChiefActionRead, domain.MasterChiefReasonAllowed},
		{domain.MasterChiefOff, domain.MasterChiefCallerLocal, domain.MasterChiefActionBriefing, domain.MasterChiefReasonNotActive},
		{domain.MasterChiefOff, domain.MasterChiefCallerLocal, domain.MasterChiefActionPause, domain.MasterChiefReasonNotActive},
		{domain.MasterChiefActive, domain.MasterChiefCallerLAN, domain.MasterChiefActionRead, domain.MasterChiefReasonChannelDenied},
		{domain.MasterChiefActive, domain.MasterChiefCallerGrant, domain.MasterChiefActionInspect, domain.MasterChiefReasonScopeDenied},
		{domain.MasterChiefActive, domain.MasterChiefCallerKind("operator"), domain.MasterChiefActionRead, domain.MasterChiefReasonAgentCaller},
		{domain.MasterChiefActive, domain.MasterChiefCallerLocal, domain.MasterChiefActionInboxUpdate, domain.MasterChiefReasonAllowed},
		{domain.MasterChiefActive, domain.MasterChiefCallerLocal, domain.MasterChiefActionConsult, domain.MasterChiefReasonUnsupportedConsultation},
		{domain.MasterChiefPaused, domain.MasterChiefCallerLocal, domain.MasterChiefActionInspect, domain.MasterChiefReasonAllowed},
		{domain.MasterChiefPaused, domain.MasterChiefCallerLocal, domain.MasterChiefActionInboxUpdate, domain.MasterChiefReasonPaused},
		{domain.MasterChiefPaused, domain.MasterChiefCallerLocal, domain.MasterChiefActionModelEgress, domain.MasterChiefReasonNoCertifiedModel},
	}
	for _, c := range cases {
		if got := masterchief.Evaluate(c.state, c.caller, c.action); got != c.want {
			t.Errorf("Evaluate(%s, %s, %s) = %s, want %s", c.state, c.caller, c.action, got, c.want)
		}
	}
}

func TestInspectGivesEveryOrchestratorStateItsOwnReason(t *testing.T) {
	ctx := context.Background()
	st := sqlitetest.MustOpen(t)
	at := time.Date(2026, 12, 24, 5, 0, 0, 0, time.UTC)
	chat := func(id, project string, status domain.SessionStatus) domain.Session {
		s := domain.Session{Status: status, StatusReadiness: "ready"}
		s.ID, s.ProjectID, s.Kind, s.Mode, s.UpdatedAt = domain.SessionID(id), domain.ProjectID(project), domain.KindOrchestrator, domain.SessionModeChat, at
		s.CleanupGeneration = 2
		return s
	}
	hibernated := chat("cold-hib", "p-cold", domain.StatusIdle)
	hibernated.HibernatedAt = &at
	parked := chat("cold-park", "p-parked", domain.StatusParked)
	parked.Parked = &domain.SessionParking{ParkedAt: at, Reason: domain.ParkReasonIdle}
	tui := chat("tui", "p-tui", domain.StatusIdle)
	tui.Mode = domain.SessionModeTUI
	checking := chat("checking", "p-checking", domain.StatusIdle)
	checking.StatusReadiness = "checking"
	ended := chat("ended", "p-stopped", domain.StatusTerminated)
	ended.IsTerminated = true
	sessions := []domain.Session{
		chat("idle", "p-active", domain.StatusIdle),
		chat("busy", "p-busy", domain.StatusWorking),
		hibernated, parked, tui, checking, ended,
		chat("unstarted", "p-nolive", domain.StatusIdle),
		chat("twin-a", "p-twins", domain.StatusIdle), chat("twin-b", "p-twins", domain.StatusIdle),
	}
	want := map[string][2]string{
		"p-absent":   {"absent", "no_orchestrator"},
		"p-active":   {"active", "idle"},
		"p-busy":     {"busy", "working"},
		"p-checking": {"uncertain", "status_checking"},
		"p-cold":     {"cold", "hibernated"},
		"p-nolive":   {"cold", "no_live_controller"},
		"p-parked":   {"cold", "parked"},
		"p-stopped":  {"stopped", "terminated"},
		"p-tui":      {"unsupported", "terminal_mode"},
		"p-twins":    {"uncertain", "ambiguous_candidates"},
	}
	for id := range want {
		if err := st.UpsertProject(ctx, domain.ProjectRecord{ID: id, Path: "/tmp/" + id, RegisteredAt: at}); err != nil {
			t.Fatal(err)
		}
	}
	live := map[domain.SessionID]bool{"idle": true, "busy": true, "twin-a": true, "twin-b": true, "tui": true, "checking": true}
	fake := &fakeSessions{sessions: sessions}
	svc := newService(st, fake, live)
	if _, err := svc.SetActive(ctx, local, true, 0); err != nil {
		t.Fatal(err)
	}

	page, err := svc.Inspect(ctx, local, "", 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Projects) != len(want) || page.NextCursor != "" {
		t.Fatalf("page = %d projects, cursor %q; want %d and no cursor", len(page.Projects), page.NextCursor, len(want))
	}
	for _, p := range page.Projects {
		w := want[string(p.ProjectID)]
		if string(p.Availability) != w[0] || p.Reason != w[1] {
			t.Errorf("%s = %s/%s, want %s/%s", p.ProjectID, p.Availability, p.Reason, w[0], w[1])
		}
		if p.Availability == domain.OrchestratorUncertain && p.Reason == "ambiguous_candidates" && (p.Orchestrator != nil || p.Candidates != 2) {
			t.Errorf("ambiguous candidates must name no target: %+v", p)
		}
		if p.ProjectID == "p-active" && (p.Orchestrator == nil || p.Orchestrator.Generation != "idle:2") {
			t.Errorf("active target = %+v, want generation idle:2", p.Orchestrator)
		}
	}

	first, err := svc.Inspect(ctx, local, "", 4)
	if err != nil || len(first.Projects) != 4 || first.NextCursor != "p-checking" {
		t.Fatalf("first page = %d projects, cursor %q, err %v", len(first.Projects), first.NextCursor, err)
	}
	second, err := svc.Inspect(ctx, local, first.NextCursor, 4)
	if err != nil || len(second.Projects) != 4 || second.Projects[0].ProjectID != "p-cold" {
		t.Fatalf("second page = %+v, err %v", second.Projects, err)
	}

	fake.err = errors.New("read failed")
	partial, err := svc.Inspect(ctx, local, "", 100)
	if err != nil {
		t.Fatalf("a failed session read must give a partial page, got %v", err)
	}
	for _, p := range partial.Projects {
		if p.Availability != domain.OrchestratorUncertain || p.Reason != "sessions_unreadable" {
			t.Errorf("%s = %s/%s, want uncertain/sessions_unreadable", p.ProjectID, p.Availability, p.Reason)
		}
	}
}

func reasonOf(err error) domain.MasterChiefReason {
	var denied *masterchief.DeniedError
	if errors.As(err, &denied) {
		return denied.Reason
	}
	return ""
}

func isConflict(err error) bool {
	var api *apierr.Error
	return errors.As(err, &api) && api.Code == "MASTERCHIEF_VERSION_CONFLICT"
}

type briefingSeed struct {
	t  *testing.T
	st *sqlite.Store
	at time.Time
}

func (b briefingSeed) project(id, name string) {
	b.t.Helper()
	if err := b.st.UpsertProject(context.Background(), domain.ProjectRecord{ID: id, DisplayName: name, Path: "/tmp/" + id, RegisteredAt: b.at}); err != nil {
		b.t.Fatal(err)
	}
}

func (b briefingSeed) worker(project, name, owner string) domain.SessionID {
	b.t.Helper()
	rec, err := b.st.CreateSession(context.Background(), domain.SessionRecord{
		ProjectID: domain.ProjectID(project), Kind: domain.KindWorker, Harness: domain.HarnessClaudeCode, Mode: domain.SessionModeTUI,
		DisplayName: name,
		Activity:    domain.Activity{State: domain.ActivityIdle, LastActivityAt: b.at}, CreatedAt: b.at, UpdatedAt: b.at,
	})
	if err != nil {
		b.t.Fatal(err)
	}
	if owner != "" {
		if _, err := b.st.SetSessionOwner(context.Background(), rec.ID, "owner-"+owner, owner, b.at); err != nil {
			b.t.Fatal(err)
		}
	}
	return rec.ID
}

func (b briefingSeed) report(id string, session domain.SessionID, project string, state domain.ReportState, at time.Time) {
	b.t.Helper()
	rec := domain.ReportRecord{
		ID: id, SessionID: session, ProjectID: domain.ProjectID(project), State: state, Note: "note of " + id,
		CreatedAt: at, AvailableAt: at, DeliveryState: domain.ReportPending, RepeatCount: 1,
	}
	if state == domain.ReportDone {
		rec.SettlementDeadline = at.Add(time.Minute)
	}
	if _, err := b.st.CreateReport(context.Background(), rec); err != nil {
		b.t.Fatal(err)
	}
}

func TestBriefingShowsNewestReportsOnceWithoutChangingDelivery(t *testing.T) {
	ctx := context.Background()
	st := sqlitetest.MustOpen(t)
	at := time.Date(2026, 12, 24, 5, 0, 0, 0, time.UTC)
	seed := briefingSeed{t: t, st: st, at: at}
	seed.project("p-one", "Same name")
	seed.project("p-two", "Same name")
	seed.project("p-quiet", "Quiet")
	resolved := seed.worker("p-one", "Fixer", "Dana")
	silentOne := seed.worker("p-one", "", "")
	blocked := seed.worker("p-two", "Fixer", "")
	seed.report("old-blocker", resolved, "p-one", domain.ReportBlocked, at.Add(1*time.Minute))
	seed.report("resolution", resolved, "p-one", domain.ReportDone, at.Add(2*time.Minute))
	seed.report("blocker", blocked, "p-two", domain.ReportBlocked, at.Add(3*time.Minute))
	seed.report("late-older", blocked, "p-two", domain.ReportCheckpoint, at.Add(30*time.Second))
	if _, ok, err := st.ClaimReport(ctx, "blocker", "claim-1", at.Add(4*time.Minute)); err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	if _, ok, err := st.AcknowledgeReport(ctx, "blocker", "claim-1", at.Add(5*time.Minute)); err != nil || !ok {
		t.Fatalf("acknowledge: %v %v", ok, err)
	}
	before, _, _ := st.GetReport(ctx, "blocker")

	svc := masterchief.New(masterchief.Deps{Store: st, Sessions: &fakeSessions{}, Clock: func() time.Time { return at.Add(10 * time.Minute) }})
	if _, err := svc.Briefing(ctx, local, "", 0); reasonOf(err) != domain.MasterChiefReasonNotActive {
		t.Fatalf("briefing while off = %v, want not_active", err)
	}
	if _, err := svc.SetActive(ctx, local, true, 0); err != nil {
		t.Fatal(err)
	}
	page, err := svc.Briefing(ctx, local, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[domain.ProjectID]masterchief.BriefingProject{}
	for _, p := range page.Projects {
		byID[p.ProjectID] = p
	}
	if p := byID["p-one"]; p.Reports != masterchief.ReportsClear || p.Counts.Informational != 1 || p.Counts.NoReport != 1 || p.Workers != 2 {
		t.Fatalf("p-one = %+v; the newer resolution must win and the silent worker is missing data", p)
	}
	if p := byID["p-two"]; p.Reports != masterchief.ReportsAttention || p.Counts.Decision != 1 || p.LatestReportAt == nil || !p.LatestReportAt.Equal(at.Add(3*time.Minute)) {
		t.Fatalf("p-two = %+v; a late row with an older time must not replace the blocker", p)
	}
	if p := byID["p-quiet"]; p.Reports != masterchief.ReportsNone || p.Workers != 0 {
		t.Fatalf("p-quiet = %+v; want none, not clear", p)
	}
	if len(page.NeedsYou) != 1 || page.NeedsYou[0].SessionID != blocked || page.NeedsYou[0].ProjectID != "p-two" || page.NeedsYou[0].Owner != "" || page.NeedsYou[0].Summary != "note of blocker" {
		t.Fatalf("needs you = %+v; want the delivered blocker once, from p-two, owner unknown", page.NeedsYou)
	}
	if page.Partial {
		t.Fatal("a fully read page must not be partial")
	}
	after, _, _ := st.GetReport(ctx, "blocker")
	if after.DeliveryState != before.DeliveryState || after.ClaimToken != before.ClaimToken || !after.AcknowledgedAt.Equal(before.AcknowledgedAt) {
		t.Fatalf("delivery changed: %+v -> %+v", before, after)
	}
	source, err := svc.Source(ctx, local, blocked)
	if err != nil || len(source) != 2 || source[0].ID != "blocker" || source[1].ID != "late-older" {
		t.Fatalf("source = %+v, %v; want newest first", source, err)
	}
	_ = silentOne

	broken := masterchief.New(masterchief.Deps{Store: st, Sessions: &fakeSessions{err: errors.New("down")}})
	partial, err := broken.Briefing(ctx, local, "", 0)
	if err != nil || !partial.Partial || len(partial.Projects) != 3 || len(partial.NeedsYou) != 1 {
		t.Fatalf("partial = %+v, %v; one unreadable source must give a partial page, not an error or an all-clear", partial, err)
	}
}

func TestInboxTakesEachRevisionOnceAndKeepsHandlingAcrossRestart(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := sqlitetest.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 24, 5, 0, 0, 0, time.UTC)
	now := at.Add(10 * time.Minute)
	clock := func() time.Time { return now }
	seed := briefingSeed{t: t, st: st, at: at}
	seed.project("p", "Project")
	worker := seed.worker("p", "Fixer", "Dana")
	other := seed.worker("p", "Quiet one", "")
	seed.report("r1", worker, "p", domain.ReportBlocked, at.Add(time.Minute))
	seed.report("q1", other, "p", domain.ReportSilent, at.Add(30*time.Second))
	svc := masterchief.New(masterchief.Deps{Store: st, Sessions: &fakeSessions{}, Clock: clock})
	if _, err := svc.SetActive(ctx, local, true, 0); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	for range 6 {
		wg.Add(1)
		go func() { defer wg.Done(); _, _ = svc.Inbox(ctx, local) }()
	}
	wg.Wait()
	page, err := svc.Inbox(ctx, local)
	if err != nil || len(page.Items) != 2 {
		t.Fatalf("inbox = %+v, %v; want one item per source", page.Items, err)
	}
	if page.Items[0].SessionID != other || page.Items[0].Category != domain.MasterChiefCategoryUrgent || page.Items[1].Owner != "Dana" || page.Items[0].Owner != "" {
		t.Fatalf("order = %+v; urgent first, owner unknown kept empty", page.Items)
	}
	item := page.Items[1]
	if item.Version != 1 || item.Revision != "r1" || item.Effective != domain.InboxOpen {
		t.Fatalf("item = %+v; replays of one revision must not bump it", item)
	}

	until := now.Add(time.Hour)
	snoozed, err := svc.UpdateInbox(ctx, local, item.ID, masterchief.InboxSnooze, 1, &until)
	if err != nil || snoozed.State != domain.InboxSnoozed || snoozed.Version != 2 {
		t.Fatalf("snooze = %+v, %v", snoozed, err)
	}
	if _, err := svc.UpdateInbox(ctx, local, item.ID, masterchief.InboxResolve, 1, nil); !isConflict(err) {
		t.Fatalf("stale handling = %v, want a version conflict", err)
	}

	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	st, err = sqlite.OpenPreMigrated(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	seed.st = st
	svc = masterchief.New(masterchief.Deps{Store: st, Sessions: &fakeSessions{}, Clock: clock})
	page, err = svc.Inbox(ctx, local)
	if err != nil || len(page.Items) != 2 || page.Items[1].Effective != domain.InboxSnoozed {
		t.Fatalf("after restart = %+v, %v; the snooze must survive", page.Items, err)
	}

	seed.report("r2", worker, "p", domain.ReportNeedsInput, at.Add(5*time.Minute))
	stale, err := st.LiveWorkerLatestReports(ctx, 100)
	if err != nil {
		t.Fatal(err)
	}
	page, _ = svc.Inbox(ctx, local)
	reopened := find(page.Items, item.ID)
	if reopened.Effective != domain.InboxOpen || reopened.Explanation != domain.InboxExplainNewReport || reopened.Revision != "r2" || reopened.Version != 3 {
		t.Fatalf("new blocker = %+v; it must reopen the item with an explanation", reopened)
	}
	resolvedItem, err := svc.UpdateInbox(ctx, local, item.ID, masterchief.InboxResolve, 3, nil)
	if err != nil || resolvedItem.State != domain.InboxResolved {
		t.Fatalf("resolve = %+v, %v", resolvedItem, err)
	}
	seed.report("r3", worker, "p", domain.ReportDone, at.Add(6*time.Minute))
	page, _ = svc.Inbox(ctx, local)
	if done := find(page.Items, item.ID); done.Effective != domain.InboxResolved || done.Explanation != domain.InboxExplainProgress || done.Category != domain.MasterChiefCategoryInformational {
		t.Fatalf("progress after resolve = %+v; it must stay resolved and say why it changed", done)
	}
	lateReader := masterchief.New(masterchief.Deps{Store: staleSnapshot{Store: st, workers: stale}, Sessions: &fakeSessions{}, Clock: clock})
	before := find(page.Items, item.ID)
	page, _ = lateReader.Inbox(ctx, local)
	if after := find(page.Items, item.ID); after.Revision != "r3" || after.Version != before.Version || after.Explanation != before.Explanation {
		t.Fatalf("stale snapshot = %+v, was %+v; an older report must not replace a newer one", after, before)
	}

	for _, id := range []string{"r1", "r2", "r3", "q1"} {
		if rec, _, _ := st.GetReport(ctx, id); rec.DeliveryState != domain.ReportPending || rec.ClaimToken != "" {
			t.Fatalf("report %s delivery = %+v; handling an item must not touch the report", id, rec)
		}
	}

	status, _ := svc.Status(ctx, local)
	if _, err := svc.SetActive(ctx, local, false, status.Identity.Version); err != nil {
		t.Fatal(err)
	}
	seed.report("r4", worker, "p", domain.ReportStuck, at.Add(7*time.Minute))
	page, err = svc.Inbox(ctx, local)
	if err != nil || page.Ingested || find(page.Items, item.ID).Revision != "r3" {
		t.Fatalf("paused inbox = %+v, %v; it must read without taking in new reports", page, err)
	}
	if _, err := svc.UpdateInbox(ctx, local, item.ID, masterchief.InboxReopen, 4, nil); reasonOf(err) != domain.MasterChiefReasonPaused {
		t.Fatalf("handling while paused = %v, want paused", err)
	}
}

type staleSnapshot struct {
	masterchief.Store
	workers []domain.WorkerLatestReport
}

func (s staleSnapshot) LiveWorkerLatestReports(context.Context, int) ([]domain.WorkerLatestReport, error) {
	return s.workers, nil
}

func find(items []masterchief.InboxEntry, id string) masterchief.InboxEntry {
	for _, item := range items {
		if item.ID == id {
			return item
		}
	}
	return masterchief.InboxEntry{}
}

func apiCode(err error) string {
	var api *apierr.Error
	if errors.As(err, &api) {
		return api.Code
	}
	return ""
}

func TestHomeThreadSavesEachClientKeyOnceInOneOrderAcrossRestart(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := sqlitetest.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	svc := newService(st, &fakeSessions{}, nil)
	on, err := svc.SetActive(ctx, local, true, 0)
	if err != nil {
		t.Fatal(err)
	}
	thread := on.Identity.HomeThreadID

	const authors = 12
	var wg sync.WaitGroup
	receipts := make([]masterchief.MessageReceipt, authors)
	errs := make([]error, authors)
	for i := range authors {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			receipts[i], errs[i] = svc.PostMessage(ctx, local, thread, masterchief.PostMessage{ClientKey: fmt.Sprintf("desktop:key-%02d", i), Text: fmt.Sprintf("message %d", i)})
		}(i)
	}
	wg.Wait()
	seen := map[int64]bool{}
	for i := range authors {
		if errs[i] != nil || !receipts[i].Created {
			t.Fatalf("post %d = %+v, %v; want a new message", i, receipts[i], errs[i])
		}
		if seq := receipts[i].Message.Sequence; seq < 1 || seq > authors || seen[seq] {
			t.Fatalf("post %d got sequence %d; want a distinct position in 1..%d", i, seq, authors)
		}
		seen[receipts[i].Message.Sequence] = true
	}

	again, err := svc.PostMessage(ctx, local, thread, masterchief.PostMessage{ClientKey: "desktop:key-03", Text: "  message 3 "})
	if err != nil || again.Created || again.Message.ID != receipts[3].Message.ID {
		t.Fatalf("retry of a saved message = %+v, %v; want the first receipt", again, err)
	}
	if _, err := svc.PostMessage(ctx, local, thread, masterchief.PostMessage{ClientKey: "desktop:key-03", Text: "changed"}); apiCode(err) != "MASTERCHIEF_MESSAGE_KEY_REUSED" {
		t.Fatalf("the same key with other text = %v, want a conflict", err)
	}
	if _, err := svc.PostMessage(ctx, local, "other-thread", masterchief.PostMessage{ClientKey: "desktop:key-99", Text: "x"}); apiCode(err) != "MASTERCHIEF_THREAD_NOT_FOUND" {
		t.Fatalf("post to another thread = %v, want not found", err)
	}

	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	restarted, err := sqlite.OpenPreMigrated(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = restarted.Close() })
	svc = newService(restarted, &fakeSessions{}, nil)

	newest, err := svc.Messages(ctx, local, thread, masterchief.MessageCursor{Limit: 5})
	if err != nil || newest.Head != authors || len(newest.Messages) != 5 || !newest.HasOlder || newest.Messages[0].Sequence != authors-4 || newest.Messages[4].Sequence != authors {
		t.Fatalf("newest page after restart = %+v, %v; want sequences %d..%d with older ones", newest, err, authors-4, authors)
	}
	older, err := svc.Messages(ctx, local, thread, masterchief.MessageCursor{Before: &newest.Messages[0].Sequence, Limit: 50})
	if err != nil || len(older.Messages) != authors-5 || older.HasOlder || older.Messages[0].Sequence != 1 {
		t.Fatalf("older page = %+v, %v; want 1..%d", older, err, authors-5)
	}
	after := int64(10)
	missed, err := svc.Messages(ctx, local, thread, masterchief.MessageCursor{After: &after})
	if err != nil || missed.Resync || len(missed.Messages) != 2 || missed.Messages[0].Sequence != 11 {
		t.Fatalf("catch-up after 10 = %+v, %v; want 11 and 12", missed, err)
	}
	ahead := int64(authors + 30)
	stale, err := svc.Messages(ctx, local, thread, masterchief.MessageCursor{After: &ahead})
	if err != nil || !stale.Resync || len(stale.Messages) == 0 || stale.Messages[len(stale.Messages)-1].Sequence != authors {
		t.Fatalf("cursor past the head = %+v, %v; want resync with the newest page", stale, err)
	}

	status, err := svc.Status(ctx, local)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SetActive(ctx, local, false, status.Identity.Version); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.PostMessage(ctx, local, thread, masterchief.PostMessage{ClientKey: "desktop:key-paused", Text: "draft"}); reasonOf(err) != domain.MasterChiefReasonPaused {
		t.Fatalf("post while paused = %v, want denied paused", err)
	}
	if page, err := svc.Messages(ctx, local, thread, masterchief.MessageCursor{}); err != nil || page.Head != authors {
		t.Fatalf("read while paused = %+v, %v; want the saved thread", page, err)
	}
}

func TestAdmissionReservesOnceFencesPausesAndSurvivesRestart(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := sqlitetest.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 24, 10, 10, 0, 0, time.UTC)
	var clockMu sync.Mutex
	clock := func() time.Time { clockMu.Lock(); defer clockMu.Unlock(); return now }
	advance := func(d time.Duration) { clockMu.Lock(); now = now.Add(d); clockMu.Unlock() }
	open := func(st *sqlite.Store) *masterchief.Service {
		return masterchief.New(masterchief.Deps{Store: st, Sessions: &fakeSessions{}, Clock: clock})
	}
	svc := open(st)
	on, err := svc.SetActive(ctx, local, true, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SetCapacity(ctx, local, domain.MasterChiefCapacity{MaxConcurrent: 1, WindowUnits: 3, Window: time.Hour}, 0); err != nil {
		t.Fatalf("save limits: %v", err)
	}

	const racers = 8
	var wg sync.WaitGroup
	admitted := make([]bool, racers)
	holds := make([]domain.MasterChiefHoldReason, racers)
	for i := range racers {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, _, err := svc.Admit(ctx, local, masterchief.AdmitRequest{RequestKey: fmt.Sprintf("race-%d", i), Purpose: "briefing_answer", Units: 1})
			var held *masterchief.HeldError
			switch {
			case err == nil:
				admitted[i] = true
			case errors.As(err, &held):
				holds[i] = held.Reason
			default:
				t.Errorf("admit %d: %v", i, err)
			}
		}(i)
	}
	wg.Wait()
	winner := -1
	for i := range racers {
		if admitted[i] {
			if winner >= 0 {
				t.Fatalf("racers %d and %d both took the only slot", winner, i)
			}
			winner = i
		} else if holds[i] != domain.HoldConcurrencyFull {
			t.Fatalf("racer %d held for %q, want concurrency_full", i, holds[i])
		}
	}
	if winner < 0 {
		t.Fatal("no racer was admitted")
	}
	first, dup, err := svc.Admit(ctx, local, masterchief.AdmitRequest{RequestKey: fmt.Sprintf("race-%d", winner), Purpose: "briefing_answer", Units: 1})
	if err != nil || !dup {
		t.Fatalf("the winner asking again = %+v dup=%v, %v; want its own reservation", first, dup, err)
	}
	view, err := svc.Capacity(ctx, local)
	if err != nil || view.Active != 1 || view.WindowUsed != 1 || view.Hold != domain.HoldConcurrencyFull {
		t.Fatalf("capacity after the race = %+v, %v; want one reservation, held for concurrency", view, err)
	}

	paused, err := svc.SetActive(ctx, local, false, on.Identity.Version)
	if err != nil {
		t.Fatal(err)
	}
	var held *masterchief.HeldError
	if err := svc.BeginWork(ctx, first.ID); !errors.As(err, &held) || held.Reason != domain.HoldPaused {
		t.Fatalf("start after a pause = %v, want fenced as paused", err)
	}
	if again, dup, err := svc.Admit(ctx, local, masterchief.AdmitRequest{RequestKey: first.RequestKey, Purpose: "briefing_answer", Units: 1}); reasonOf(err) != domain.MasterChiefReasonPaused {
		t.Fatalf("admit while paused = %+v dup=%v, %v; want denied paused", again, dup, err)
	}
	if _, err := svc.SetActive(ctx, local, true, paused.Identity.Version); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.Admit(ctx, local, masterchief.AdmitRequest{RequestKey: first.RequestKey, Purpose: "briefing_answer", Units: 1}); !errors.As(err, &held) {
		t.Fatalf("a fenced request asked again after resume = %v, want it held, not run", err)
	}

	work, _, err := svc.Admit(ctx, local, masterchief.AdmitRequest{RequestKey: "after-resume", Purpose: "briefing_answer", Units: 1})
	if err != nil {
		t.Fatalf("admit after resume: %v", err)
	}
	if err := svc.BeginWork(ctx, work.ID); err != nil {
		t.Fatalf("start: %v", err)
	}

	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	restarted, err := sqlite.OpenPreMigrated(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = restarted.Close() })
	svc = open(restarted)
	if err := svc.RecoverWork(ctx); err != nil {
		t.Fatal(err)
	}
	interrupted, _, err := restarted.MasterChiefReservation(ctx, work.ID)
	if err != nil || interrupted.State != domain.ReservationUncertain {
		t.Fatalf("running work after restart = %+v, %v; want uncertain", interrupted, err)
	}
	view, err = svc.Capacity(ctx, local)
	if err != nil || view.Active != 0 || view.WindowUsed != 1 {
		t.Fatalf("capacity after restart = %+v, %v; want no slot held, the interrupted unit still counted and the fenced one not", view, err)
	}
	if err := svc.SettleWork(ctx, work.ID, masterchief.Usage{}, "late_result"); err != nil {
		t.Fatalf("settle late: %v", err)
	}
	if err := svc.SettleWork(ctx, work.ID, masterchief.Usage{}, "late_result"); apiCode(err) != "MASTERCHIEF_WORK_SETTLED" {
		t.Fatalf("second settlement = %v, want refused", err)
	}
	settled, _, _ := restarted.MasterChiefReservation(ctx, work.ID)
	if settled.UsageKnown || settled.InputTokens != nil || settled.OutputTokens != nil {
		t.Fatalf("settled without provider usage = %+v; want unknown, not zero", settled)
	}

	last, _, err := svc.Admit(ctx, local, masterchief.AdmitRequest{RequestKey: "third", Purpose: "briefing_answer", Units: 1})
	if err != nil {
		t.Fatalf("third unit: %v", err)
	}
	if err := svc.ReleaseWork(ctx, last.ID, "not_needed"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.Admit(ctx, local, masterchief.AdmitRequest{RequestKey: "fourth", Purpose: "briefing_answer", Units: 3}); !errors.As(err, &held) || held.Reason != domain.HoldWindowExhausted || held.ResumesAt == nil || !held.ResumesAt.Equal(time.Date(2026, 12, 24, 11, 0, 0, 0, time.UTC)) {
		t.Fatalf("over the window = %v, want held until the next window", err)
	}
	advance(time.Hour)
	if _, _, err := svc.Admit(ctx, local, masterchief.AdmitRequest{RequestKey: "fourth", Purpose: "briefing_answer", Units: 3}); err != nil {
		t.Fatalf("the same request in the next window = %v, want admitted", err)
	}

	capacity, _, _ := restarted.MasterChiefCapacity(ctx)
	ceiling := int64(500)
	if _, err := svc.SetCapacity(ctx, local, domain.MasterChiefCapacity{MaxConcurrent: 3, WindowUnits: 20, Window: time.Hour, SpendCeilingCents: &ceiling}, capacity.Version); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.Admit(ctx, local, masterchief.AdmitRequest{RequestKey: "priced", Purpose: "briefing_answer", Units: 1}); !errors.As(err, &held) || held.Reason != domain.HoldNoEnforceableCost {
		t.Fatalf("admit under a spend ceiling = %v, want refused: no enforceable bound", err)
	}
	if _, err := svc.SetCapacity(ctx, local, domain.MasterChiefCapacity{MaxConcurrent: 4, WindowUnits: 20, Window: time.Hour}, capacity.Version+1); apiCode(err) != "INVALID_CAPACITY" {
		t.Fatalf("limits past the hard bound = %v, want refused", err)
	}
}
