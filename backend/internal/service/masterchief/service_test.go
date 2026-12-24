package masterchief_test

import (
	"context"
	"errors"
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
