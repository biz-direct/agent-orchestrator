package queuedstart

import (
	"context"
	"io"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	"github.com/aoagents/agent-orchestrator/backend/internal/limitrecovery"
	rules "github.com/aoagents/agent-orchestrator/backend/internal/queuedstart"
)

// fakeStore keeps queued starts in memory with the store's compare-and-set.
type fakeStore struct {
	mu       sync.Mutex
	rows     map[string]domain.QueuedStart
	requests map[string][]byte
	sessions map[string]domain.SessionRecord // by client request id
	// onUpdate runs before each update is applied, to race a writer in.
	onUpdate func(q domain.QueuedStart)
	// beforeInsert runs before each insert, to race an identical request in.
	beforeInsert func()
}

func newFakeStore() *fakeStore {
	return &fakeStore{rows: map[string]domain.QueuedStart{}, requests: map[string][]byte{}, sessions: map[string]domain.SessionRecord{}}
}

func (f *fakeStore) InsertQueuedStart(_ context.Context, q domain.QueuedStart, request []byte, maxActive int) (bool, error) {
	if hook := f.beforeInsert; hook != nil {
		f.beforeInsert = nil
		hook()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	active := 0
	for _, row := range f.rows {
		if q.ClientRequestID != "" && row.ClientRequestID == q.ClientRequestID {
			return false, errors.New("UNIQUE constraint failed: queued_starts.client_request_id")
		}
		if row.ProjectID == q.ProjectID && row.State.Active() {
			active++
		}
	}
	if active >= maxActive {
		return false, nil
	}
	q.Revision = 1
	f.rows[q.ID] = q
	f.requests[q.ID] = slices.Clone(request)
	return true, nil
}

func (f *fakeStore) UpdateQueuedStart(_ context.Context, q domain.QueuedStart, revision int64) (bool, error) {
	if hook := f.onUpdate; hook != nil {
		hook(q)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	row, ok := f.rows[q.ID]
	if !ok || row.Revision != revision {
		return false, nil
	}
	q.Revision = revision + 1
	f.rows[q.ID] = q
	if !q.State.Active() {
		delete(f.requests, q.ID)
	}
	return true, nil
}

func (f *fakeStore) DismissQueuedStart(_ context.Context, id string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	row, ok := f.rows[id]
	return ok && !row.State.Active(), nil
}

func (f *fakeStore) GetQueuedStart(_ context.Context, id string) (domain.QueuedStart, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	q, ok := f.rows[id]
	return q, ok, nil
}

func (f *fakeStore) GetQueuedStartByClientRequest(_ context.Context, key string) (domain.QueuedStart, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if key == "" {
		return domain.QueuedStart{}, false, nil
	}
	for _, q := range f.rows {
		if q.ClientRequestID == key {
			return q, true, nil
		}
	}
	return domain.QueuedStart{}, false, nil
}

func (f *fakeStore) GetQueuedStartRequest(_ context.Context, id string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.requests[id]), nil
}

func (f *fakeStore) ListActiveQueuedStarts(context.Context) ([]domain.QueuedStart, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []domain.QueuedStart
	for _, id := range slices.Sorted(maps.Keys(f.rows)) {
		if q := f.rows[id]; q.State.Active() {
			out = append(out, q)
		}
	}
	return out, nil
}

func (f *fakeStore) ListVisibleQueuedStarts(ctx context.Context) ([]domain.QueuedStart, error) {
	return f.ListActiveQueuedStarts(ctx)
}

func (f *fakeStore) CountActiveQueuedStarts(_ context.Context, project domain.ProjectID) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, q := range f.rows {
		if q.ProjectID == project && q.State.Active() {
			n++
		}
	}
	return n, nil
}

func (f *fakeStore) GetSessionByClientRequestID(_ context.Context, key string) (domain.SessionRecord, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	rec, ok := f.sessions[key]
	return rec, ok, nil
}

func (f *fakeStore) GetSession(_ context.Context, id domain.SessionID) (domain.SessionRecord, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, rec := range f.sessions {
		if rec.ID == id {
			return rec, true, nil
		}
	}
	return domain.SessionRecord{}, false, nil
}

func (f *fakeStore) row(t *testing.T, id string) domain.QueuedStart {
	t.Helper()
	q, ok, _ := f.GetQueuedStart(context.Background(), id)
	if !ok {
		t.Fatalf("queued start %s not stored", id)
	}
	return q
}

// fakeStarter previews and starts as told, recording each start.
type fakeStarter struct {
	store    *fakeStore
	preview  func(q domain.QueuedStart) (domain.RoutePreviewResult, error)
	startErr error
	// beforePreview runs inside Preview, to race a cancel in.
	beforePreview func(q domain.QueuedStart)
	// start, when set, makes each start instead of the default.
	start       func(q domain.QueuedStart) (domain.SessionID, error)
	starts      []string
	pipelineErr error
	pipelines   []domain.SessionID
}

func (f *fakeStarter) RecordPipeline(_ context.Context, _ domain.QueuedStart, _ []byte, session domain.SessionID) error {
	f.pipelines = append(f.pipelines, session)
	return f.pipelineErr
}

func (f *fakeStarter) Preview(_ context.Context, q domain.QueuedStart, _ []byte) (domain.RoutePreviewResult, error) {
	if f.beforePreview != nil {
		f.beforePreview(q)
	}
	return f.preview(q)
}

func (f *fakeStarter) Start(_ context.Context, q domain.QueuedStart, _ []byte) (domain.SessionID, error) {
	f.starts = append(f.starts, q.StartRequestID())
	if f.start != nil {
		return f.start(q)
	}
	if f.startErr != nil {
		return "", f.startErr
	}
	f.store.mu.Lock()
	defer f.store.mu.Unlock()
	// The spawn's replay: the same request id returns the same session.
	if rec, ok := f.store.sessions[q.StartRequestID()]; ok {
		return rec.ID, nil
	}
	rec := domain.SessionRecord{ID: domain.SessionID("w-" + q.ID), DisplayName: q.DisplayName}
	f.store.sessions[q.StartRequestID()] = rec
	return rec.ID, nil
}

type fakeChecker struct {
	facts rules.Facts
	// keep names sessions EndDeadQueuedAttempt keeps; the rest it ends.
	keep  map[domain.SessionID]bool
	ended []domain.SessionID
}

func (f *fakeChecker) QueuedStartFacts(context.Context, domain.QueuedStart) (rules.Facts, error) {
	return f.facts, nil
}

func (f *fakeChecker) EndDeadQueuedAttempt(_ context.Context, id domain.SessionID) (bool, error) {
	if f.keep[id] {
		return true, nil
	}
	f.ended = append(f.ended, id)
	return false, nil
}

type fakeFiles struct {
	holdErr error
	present bool
	held    map[string]bool
	// holds is what ListHolds names, with when each was written.
	holds    map[string]time.Time
	released []string
}

func (f *fakeFiles) ListHolds() (map[string]time.Time, error) { return maps.Clone(f.holds), nil }

func (f *fakeFiles) HoldUploads(_ context.Context, hold string, _ []string) error {
	if f.holdErr != nil {
		return f.holdErr
	}
	f.held[hold] = true
	return nil
}
func (f *fakeFiles) RestoreHeldUploads(context.Context, string, []string) error { return nil }
func (f *fakeFiles) HeldUploadsPresent(string, []string) bool                   { return f.present }
func (f *fakeFiles) ReleaseHold(hold string) error {
	delete(f.held, hold)
	delete(f.holds, hold)
	f.released = append(f.released, hold)
	return nil
}

type told struct{ session, id, text string }

type harness struct {
	svc      *Service
	store    *fakeStore
	starter  *fakeStarter
	checker  *fakeChecker
	files    *fakeFiles
	pacer    *limitrecovery.Pacer
	now      time.Time
	notified []Outcome
	told     []told
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	h := &harness{
		store:   newFakeStore(),
		checker: &fakeChecker{facts: rules.Facts{ProjectFound: true, ParentLive: true}},
		files:   &fakeFiles{present: true, held: map[string]bool{}},
		pacer:   limitrecovery.NewPacer(),
		now:     time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC),
	}
	h.starter = &fakeStarter{store: h.store, preview: func(domain.QueuedStart) (domain.RoutePreviewResult, error) {
		return roomOn("acct-a"), nil
	}}
	h.svc = New(Config{
		Store: h.store, Checker: h.checker, Files: h.files, Pacer: h.pacer,
		Notify: func(_ context.Context, o Outcome) { h.notified = append(h.notified, o) },
		Tell: func(_ context.Context, session domain.SessionID, id, text string) error {
			h.told = append(h.told, told{string(session), id, text})
			return nil
		},
		Clock:  func() time.Time { return h.now },
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	h.svc.SetStarter(h.starter)
	return h
}

func usedUp(resetsAt *time.Time) domain.RoutePreviewResult {
	return domain.RoutePreviewResult{
		Reason: "no_eligible_choice", EarliestResetAt: resetsAt,
		Candidates: []domain.RouteCandidateUsage{{Weight: 0}, {Weight: 0}},
	}
}

func roomOn(account string) domain.RoutePreviewResult {
	return domain.RoutePreviewResult{Reason: "balanced_choice", Candidate: &domain.RoutePreviewCandidate{Harness: "codex", AccountID: account}}
}

func (h *harness) queue(t *testing.T, start domain.QueuedStart, resetsAt *time.Time) domain.QueuedStart {
	t.Helper()
	if start.ProjectID == "" {
		start.ProjectID = "proj"
	}
	q, err := h.svc.Queue(context.Background(), QueueInput{Start: start, Request: []byte(`{"brief":"x"}`), Decision: usedUp(resetsAt)})
	if err != nil {
		t.Fatalf("Queue: %v", err)
	}
	return q
}

func (h *harness) sweepAt(t *testing.T, at time.Time) {
	t.Helper()
	h.now = at
	if err := h.svc.Sweep(context.Background()); err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	h.svc.serverSteps.Wait()
}

func apiCode(err error) string {
	var api *apierr.Error
	if errors.As(err, &api) {
		return api.Code
	}
	return ""
}

func TestQueueOnlyForUsedUpRefusals(t *testing.T) {
	h := newHarness(t)
	_, err := h.svc.Queue(context.Background(), QueueInput{Start: domain.QueuedStart{ProjectID: "proj"}, Decision: domain.RoutePreviewResult{Reason: "no_eligible_choice"}})
	if apiCode(err) != "QUEUED_START_NOT_USED_UP" {
		t.Fatalf("a refusal that is not used-up accounts: err = %v", err)
	}
}

func TestQueueIsIdempotentAndCappedPerProject(t *testing.T) {
	h := newHarness(t)
	first := h.queue(t, domain.QueuedStart{ClientRequestID: "req-1"}, nil)
	again := h.queue(t, domain.QueuedStart{ClientRequestID: "req-1"}, nil)
	if first.ID != again.ID {
		t.Fatalf("same request id queued twice: %s and %s", first.ID, again.ID)
	}
	for i := 1; i < rules.MaxPerProject; i++ {
		h.queue(t, domain.QueuedStart{}, nil)
	}
	_, err := h.svc.Queue(context.Background(), QueueInput{Start: domain.QueuedStart{ProjectID: "proj"}, Decision: usedUp(nil)})
	if apiCode(err) != "QUEUED_STARTS_FULL" {
		t.Fatalf("21st queued start: err = %v", err)
	}
	// Another project still has room.
	h.queue(t, domain.QueuedStart{ProjectID: "other"}, nil)
}

// (b) Files that cannot be kept refuse the queueing with a clear message.
func TestQueueRefusedWhenFilesCannotBeKept(t *testing.T) {
	h := newHarness(t)
	h.files.holdErr = errors.New("upload expired")
	_, err := h.svc.Queue(context.Background(), QueueInput{Start: domain.QueuedStart{ProjectID: "proj", Uploads: []string{"up-1"}}, Decision: usedUp(nil)})
	if apiCode(err) != "QUEUED_START_FILES_GONE" {
		t.Fatalf("err = %v", err)
	}
	if active, _ := h.store.ListActiveQueuedStarts(context.Background()); len(active) != 0 {
		t.Fatalf("a start without its files was kept: %+v", active)
	}
}

// (b) Files that went missing while it waited fail it; it never starts
// without them.
func TestSweepFailsWhenFilesWentMissing(t *testing.T) {
	h := newHarness(t)
	q := h.queue(t, domain.QueuedStart{ParentSessionID: "orch-1", Uploads: []string{"up-1"}}, nil)
	h.files.present = false
	h.sweepAt(t, q.NextCheckAt)
	got := h.store.row(t, q.ID)
	if got.State != domain.QueuedStartFailed || got.Reason != "the files it was given are no longer there" {
		t.Fatalf("row = %+v", got)
	}
	if len(h.starter.starts) != 0 {
		t.Fatalf("started without its files: %v", h.starter.starts)
	}
	if len(h.notified) != 1 || len(h.told) != 1 || h.told[0].session != "orch-1" {
		t.Fatalf("notified %d, told %+v", len(h.notified), h.told)
	}
	if h.files.held[q.ID] {
		t.Fatal("the hold was not released")
	}
}

func TestSweepStartsOnceThereIsRoomAndTellsTheParent(t *testing.T) {
	h := newHarness(t)
	reset := h.now.Add(40 * time.Minute)
	q := h.queue(t, domain.QueuedStart{ParentSessionID: "orch-1", DisplayName: "fix it"}, &reset)
	// Not due yet: nothing happens.
	h.sweepAt(t, h.now.Add(time.Minute))
	if len(h.starter.starts) != 0 {
		t.Fatal("started before it was due")
	}
	h.sweepAt(t, q.NextCheckAt)
	got := h.store.row(t, q.ID)
	if got.State != domain.QueuedStartStarted || got.SessionID != "w-"+domain.SessionID(q.ID) {
		t.Fatalf("row = %+v", got)
	}
	if len(h.notified) != 1 || h.notified[0].Start.State != domain.QueuedStartStarted {
		t.Fatalf("notified = %+v", h.notified)
	}
	if len(h.told) != 1 || h.told[0].id != "queued-start:"+q.ID+":started" {
		t.Fatalf("told = %+v", h.told)
	}
	if req, _ := h.store.GetQueuedStartRequest(context.Background(), q.ID); len(req) != 0 {
		t.Fatalf("request kept after the start: %s", req)
	}
}

// A reset that moved moves the next look; an account freed before the reset
// starts it at once.
func TestSweepFollowsAMovedResetAndEarlyRoom(t *testing.T) {
	h := newHarness(t)
	reset := h.now.Add(5 * time.Minute)
	q := h.queue(t, domain.QueuedStart{}, &reset)
	later := h.now.Add(3 * time.Hour)
	h.starter.preview = func(domain.QueuedStart) (domain.RoutePreviewResult, error) { return usedUp(&later), nil }
	h.sweepAt(t, q.NextCheckAt)
	got := h.store.row(t, q.ID)
	if got.State != domain.QueuedStartQueued || got.ResetsAt == nil || !got.ResetsAt.Equal(later) || !got.NextCheckAt.Equal(h.now.Add(rules.CheckEvery)) {
		t.Fatalf("after the reset moved: %+v", got)
	}
	// Room appears well before the new reset (a reset credit, say).
	h.starter.preview = func(domain.QueuedStart) (domain.RoutePreviewResult, error) { return roomOn("acct-b"), nil }
	h.sweepAt(t, got.NextCheckAt)
	if got := h.store.row(t, q.ID); got.State != domain.QueuedStartStarted {
		t.Fatalf("early room did not start it: %+v", got)
	}
}

// (a) Just before the start, it checks again that the start still makes sense.
func TestSweepChecksTheStartStillMakesSense(t *testing.T) {
	closed := false
	cases := []struct {
		name   string
		facts  rules.Facts
		state  domain.QueuedStartState
		reason string
	}{
		{"project removed", rules.Facts{}, domain.QueuedStartCancelled, "its project was removed"},
		{"project archived", rules.Facts{ProjectFound: true, ProjectArchived: true, ParentLive: true}, domain.QueuedStartCancelled, "its project was archived"},
		{"issue closed", rules.Facts{ProjectFound: true, IssueOpen: &closed, ParentLive: true}, domain.QueuedStartCancelled, "its issue 42 is closed"},
		{"issue has a live worker", rules.Facts{ProjectFound: true, IssueWorker: "w-9", ParentLive: true}, domain.QueuedStartCancelled, "its issue 42 already has a worker (w-9)"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.checker.facts = tc.facts
			q := h.queue(t, domain.QueuedStart{IssueID: "42", ParentSessionID: "orch-1"}, nil)
			h.sweepAt(t, q.NextCheckAt)
			got := h.store.row(t, q.ID)
			if got.State != tc.state || got.Reason != tc.reason {
				t.Fatalf("row = %+v", got)
			}
			if len(h.starter.starts) != 0 {
				t.Fatalf("started anyway: %v", h.starter.starts)
			}
			if len(h.notified) != 1 || h.notified[0].Start.Reason != tc.reason {
				t.Fatalf("notified = %+v", h.notified)
			}
			if len(h.told) != 1 || h.told[0].id != "queued-start:"+q.ID+":ended" {
				t.Fatalf("told = %+v", h.told)
			}
		})
	}
}

// (a) A parent that ended does not stop the start: the user is told instead.
func TestSweepStartsWhenOnlyTheParentEnded(t *testing.T) {
	h := newHarness(t)
	h.checker.facts = rules.Facts{ProjectFound: true, ParentLive: false}
	q := h.queue(t, domain.QueuedStart{ParentSessionID: "orch-gone"}, nil)
	h.sweepAt(t, q.NextCheckAt)
	got := h.store.row(t, q.ID)
	if got.State != domain.QueuedStartStarted || !got.ParentEnded {
		t.Fatalf("row = %+v", got)
	}
	if len(h.notified) != 1 || !h.notified[0].Start.ParentEnded {
		t.Fatalf("the user was not told: %+v", h.notified)
	}
	if len(h.told) != 0 {
		t.Fatalf("told the ended parent: %+v", h.told)
	}
}

// (c) A row a crash left in 'starting' is settled through the start's request
// id: made means started, not made means it waits and starts again under the
// same id.
func TestSweepSettlesAStartACrashLeft(t *testing.T) {
	t.Run("made before the crash", func(t *testing.T) {
		h := newHarness(t)
		q := h.queue(t, domain.QueuedStart{ParentSessionID: "orch-1"}, nil)
		claimed := rules.Claim(q, h.now)
		if ok, _ := h.store.UpdateQueuedStart(context.Background(), claimed, q.Revision); !ok {
			t.Fatal("claim")
		}
		h.store.sessions[q.StartRequestID()] = domain.SessionRecord{ID: "w-made"}
		h.sweepAt(t, h.now)
		got := h.store.row(t, q.ID)
		if got.State != domain.QueuedStartStarted || got.SessionID != "w-made" {
			t.Fatalf("row = %+v", got)
		}
		if len(h.starter.starts) != 0 {
			t.Fatalf("started a second time: %v", h.starter.starts)
		}
		if len(h.notified) != 1 {
			t.Fatalf("notified = %+v", h.notified)
		}
	})
	t.Run("not made before the crash", func(t *testing.T) {
		h := newHarness(t)
		q := h.queue(t, domain.QueuedStart{}, nil)
		claimed := rules.Claim(q, h.now)
		if ok, _ := h.store.UpdateQueuedStart(context.Background(), claimed, q.Revision); !ok {
			t.Fatal("claim")
		}
		h.sweepAt(t, h.now)
		if got := h.store.row(t, q.ID); got.State != domain.QueuedStartQueued {
			t.Fatalf("not requeued: %+v", got)
		}
		h.sweepAt(t, h.now)
		got := h.store.row(t, q.ID)
		if got.State != domain.QueuedStartStarted || len(h.starter.starts) != 1 || h.starter.starts[0] != q.StartRequestID() {
			t.Fatalf("row = %+v, starts = %v", got, h.starter.starts)
		}
	})
}

// (d) Queued starts and resumed workers share one pacer: a resumed worker's
// hold on an account makes the queued start wait, and two queued starts on
// one account are spaced by the shared Stagger.
func TestSweepSharesThePacerWithResumedWorkers(t *testing.T) {
	h := newHarness(t)
	q := h.queue(t, domain.QueuedStart{}, nil)
	due := q.NextCheckAt
	h.pacer.Hold("acct-a", due.Add(limitrecovery.Stagger))
	h.sweepAt(t, due)
	got := h.store.row(t, q.ID)
	if got.State != domain.QueuedStartQueued || !got.NextCheckAt.Equal(due.Add(limitrecovery.Stagger)) {
		t.Fatalf("a held account did not make it wait: %+v", got)
	}
	// The resumed worker continues first, on its own pacing.
	if next := h.pacer.NextFor("acct-a", true, due); !next.Equal(due) {
		t.Fatalf("the resumed worker waits until %v", next)
	}
	h.pacer.Started("acct-a", due)
	// The hold ended, but the worker's start spaces the queued one.
	h.sweepAt(t, due.Add(limitrecovery.Stagger))
	if got := h.store.row(t, q.ID); got.State != domain.QueuedStartStarted {
		t.Fatalf("not started after the stagger: %+v", got)
	}

	// Two waiting for one account: the second waits a stagger.
	h2 := newHarness(t)
	a := h2.queue(t, domain.QueuedStart{}, nil)
	b := h2.queue(t, domain.QueuedStart{}, nil)
	h2.sweepAt(t, a.NextCheckAt)
	first, second := h2.store.row(t, a.ID), h2.store.row(t, b.ID)
	if first.State == second.State {
		t.Fatalf("both handled alike in one pass: %v %v", first.State, second.State)
	}
	waiting := first
	if waiting.State != domain.QueuedStartQueued {
		waiting = second
	}
	if !waiting.NextCheckAt.Equal(h2.now.Add(rules.Stagger)) {
		t.Fatalf("second start waits until %v, want %v", waiting.NextCheckAt, h2.now.Add(rules.Stagger))
	}
}

func TestSweepMakesAtMostStartsPerPassAndNoneUnderPressure(t *testing.T) {
	h := newHarness(t)
	accounts := []string{"a", "b", "c", "d"}
	for range accounts {
		h.queue(t, domain.QueuedStart{}, nil)
	}
	i := 0
	h.starter.preview = func(domain.QueuedStart) (domain.RoutePreviewResult, error) {
		i++
		return roomOn(accounts[(i-1)%len(accounts)]), nil
	}
	pressured := true
	h.svc.cfg.Pressured = func(context.Context) (bool, error) { return pressured, nil }
	h.sweepAt(t, h.now.Add(rules.CheckEvery))
	if len(h.starter.starts) != 0 {
		t.Fatalf("started under memory pressure: %v", h.starter.starts)
	}
	pressured = false
	h.sweepAt(t, h.now.Add(rules.Stagger))
	if len(h.starter.starts) != rules.StartsPerPass {
		t.Fatalf("starts in one pass = %d, want %d", len(h.starter.starts), rules.StartsPerPass)
	}
}

// A cancel that lands while the sweep looks wins: the sweep's claim is
// refused and nothing starts.
func TestCancelWinsOverAClaimInFlight(t *testing.T) {
	h := newHarness(t)
	q := h.queue(t, domain.QueuedStart{}, nil)
	h.starter.beforePreview = func(domain.QueuedStart) {
		if _, err := h.svc.Cancel(context.Background(), q.ID); err != nil {
			t.Errorf("Cancel: %v", err)
		}
	}
	h.sweepAt(t, q.NextCheckAt)
	got := h.store.row(t, q.ID)
	if got.State != domain.QueuedStartCancelled || got.Reason != domain.QueuedStartCancelledByPerson {
		t.Fatalf("row = %+v", got)
	}
	if len(h.starter.starts) != 0 {
		t.Fatalf("started after a cancel: %v", h.starter.starts)
	}
	if len(h.notified) != 0 {
		t.Fatalf("a person's cancel notified: %+v", h.notified)
	}
}

func TestCancelRefusesAStartBeingMade(t *testing.T) {
	h := newHarness(t)
	q := h.queue(t, domain.QueuedStart{}, nil)
	claimed := rules.Claim(q, h.now)
	if ok, _ := h.store.UpdateQueuedStart(context.Background(), claimed, q.Revision); !ok {
		t.Fatal("claim")
	}
	if _, err := h.svc.Cancel(context.Background(), q.ID); apiCode(err) != "QUEUED_START_STARTING" {
		t.Fatalf("err = %v", err)
	}
}

func TestSweepExpiresAStartThatWaitedTooLong(t *testing.T) {
	h := newHarness(t)
	q := h.queue(t, domain.QueuedStart{ParentSessionID: "orch-1"}, nil)
	h.sweepAt(t, q.ExpiresAt)
	got := h.store.row(t, q.ID)
	if got.State != domain.QueuedStartExpired || len(h.notified) != 1 {
		t.Fatalf("row = %+v, notified %d", got, len(h.notified))
	}
}

func TestSweepRetriesATransientStartFailureOnce(t *testing.T) {
	h := newHarness(t)
	q := h.queue(t, domain.QueuedStart{}, nil)
	h.starter.startErr = errors.New("daemon busy")
	h.sweepAt(t, q.NextCheckAt)
	got := h.store.row(t, q.ID)
	if got.State != domain.QueuedStartQueued || !got.NextCheckAt.Equal(h.now.Add(rules.StartRetry)) {
		t.Fatalf("after the first failure: %+v", got)
	}
	h.sweepAt(t, got.NextCheckAt.Add(rules.Stagger))
	if got := h.store.row(t, q.ID); got.State != domain.QueuedStartFailed {
		t.Fatalf("after the second failure: %+v", got)
	}
	if len(h.starter.starts) != 2 {
		t.Fatalf("starts = %v", h.starter.starts)
	}
}

// Routing that refuses again between the look and the start puts it back to
// wait, without counting a failure.
func TestSweepRequeuesWhenTheStartIsRefusedAgain(t *testing.T) {
	h := newHarness(t)
	q := h.queue(t, domain.QueuedStart{}, nil)
	reset := h.now.Add(time.Hour)
	h.starter.startErr = apierr.Conflict("ROUTING_MANUAL_CHOICE_REQUIRED", "used up", map[string]any{"routingDecision": usedUp(&reset)})
	h.sweepAt(t, q.NextCheckAt)
	got := h.store.row(t, q.ID)
	if got.State != domain.QueuedStartQueued || got.StartTries != 0 || got.ResetsAt == nil || !got.ResetsAt.Equal(reset) {
		t.Fatalf("row = %+v", got)
	}
}

// A start nobody's session asked for still tells the user when it fails:
// one notification, with the reason, and no note to any session.
func TestSweepNotifiesAFailureWithNoParent(t *testing.T) {
	h := newHarness(t)
	h.checker.facts = rules.Facts{}
	q := h.queue(t, domain.QueuedStart{DisplayName: "fix it"}, nil)
	h.sweepAt(t, q.NextCheckAt)
	if len(h.notified) != 1 || h.notified[0].Start.ID != q.ID || h.notified[0].Start.Reason != rules.ReasonProjectRemoved {
		t.Fatalf("notified = %+v", h.notified)
	}
	if len(h.told) != 0 {
		t.Fatalf("told = %+v", h.told)
	}
	// A later pass does not notify again.
	h.sweepAt(t, h.now.Add(time.Hour))
	if len(h.notified) != 1 {
		t.Fatalf("notified again: %d", len(h.notified))
	}
}

// claim puts q in the state a crash leaves it in: being started.
func (h *harness) claim(t *testing.T, q domain.QueuedStart) domain.QueuedStart {
	t.Helper()
	claimed := rules.Claim(q, h.now)
	if ok, _ := h.store.UpdateQueuedStart(context.Background(), claimed, q.Revision); !ok {
		t.Fatal("claim")
	}
	return h.store.row(t, q.ID)
}

// S1: a start that failed after its session row existed is tried again under
// a fresh request id, so the retry is not answered with the dead session.
func TestSweepRetriesAFailedStartUnderAFreshRequestID(t *testing.T) {
	h := newHarness(t)
	q := h.queue(t, domain.QueuedStart{}, nil)
	h.starter.start = func(q domain.QueuedStart) (domain.SessionID, error) {
		h.store.mu.Lock()
		defer h.store.mu.Unlock()
		id := domain.SessionID("w-" + q.StartRequestID())
		if q.StartTries == 0 {
			// The first attempt's row is left failed, never committed.
			h.store.sessions[q.StartRequestID()] = domain.SessionRecord{ID: id, IsTerminated: true, ProvisionState: domain.SessionProvisionFailed}
			return "", apierr.Internal("SPAWN_INTERNAL", "the agent did not start")
		}
		h.store.sessions[q.StartRequestID()] = domain.SessionRecord{ID: id, ClientRequestCommitted: true}
		return id, nil
	}
	h.sweepAt(t, q.NextCheckAt)
	if got := h.store.row(t, q.ID); got.State != domain.QueuedStartQueued || got.StartTries != 1 {
		t.Fatalf("after the failed attempt: %+v", got)
	}
	h.sweepAt(t, h.now.Add(rules.StartRetry+rules.Stagger))
	got := h.store.row(t, q.ID)
	want := []string{"queued:" + q.ID, "queued:" + q.ID + ":2"}
	if !slices.Equal(h.starter.starts, want) {
		t.Fatalf("starts = %v, want %v", h.starter.starts, want)
	}
	if got.State != domain.QueuedStartStarted || got.SessionID != domain.SessionID("w-queued:"+q.ID+":2") {
		t.Fatalf("row = %+v", got)
	}
	if len(h.notified) != 1 || h.notified[0].Session.ID != got.SessionID {
		t.Fatalf("notified = %+v", h.notified)
	}
}

// S1: a start a crash left half-made is settled by the session its request id
// names: one that runs or is still being set up started; one that failed is
// tried again under a fresh id, then fails with why; one that ended before
// its start was confirmed fails at once.
func TestSweepSettlesACrashMidProvisioning(t *testing.T) {
	for _, tc := range []struct {
		name    string
		rec     domain.SessionRecord
		state   domain.QueuedStartState
		tries   int
		started bool
	}{
		{name: "still provisioning", rec: domain.SessionRecord{ID: "w-1", ProvisionState: domain.SessionProvisionProvisioning}, state: domain.QueuedStartStarted, started: true},
		{name: "running, not yet committed", rec: domain.SessionRecord{ID: "w-1"}, state: domain.QueuedStartStarted, started: true},
		{name: "provisioning failed", rec: domain.SessionRecord{ID: "w-1", ProvisionState: domain.SessionProvisionFailed}, state: domain.QueuedStartQueued, tries: 1},
		{name: "rolled back and terminated", rec: domain.SessionRecord{ID: "w-1", IsTerminated: true}, state: domain.QueuedStartQueued, tries: 1},
		{name: "committed, then ended", rec: domain.SessionRecord{ID: "w-1", IsTerminated: true, ClientRequestCommitted: true}, state: domain.QueuedStartFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			q := h.claim(t, h.queue(t, domain.QueuedStart{}, nil))
			h.store.sessions[q.StartRequestID()] = tc.rec
			h.sweepAt(t, h.now)
			got := h.store.row(t, q.ID)
			if got.State != tc.state || got.StartTries != tc.tries || len(h.starter.starts) != 0 {
				t.Fatalf("row = %+v, starts = %v", got, h.starter.starts)
			}
			if tc.started != (got.SessionID == "w-1") {
				t.Fatalf("session = %q", got.SessionID)
			}
			if tc.state == domain.QueuedStartFailed && (len(h.notified) != 1 || h.notified[0].Start.Reason != rules.DeadReason(tc.rec)) {
				t.Fatalf("notified = %+v", h.notified)
			}
			if tc.state == domain.QueuedStartQueued {
				if next := got.StartRequestID(); next != "queued:"+q.ID+":2" {
					t.Fatalf("next attempt id = %s", next)
				}
			}
		})
	}
	t.Run("a second dead attempt fails it, with the reason and a notification", func(t *testing.T) {
		h := newHarness(t)
		q := h.claim(t, h.queue(t, domain.QueuedStart{}, nil))
		dead := domain.SessionRecord{ID: "w-1", IsTerminated: true, ProvisionState: domain.SessionProvisionFailed}
		h.store.sessions[q.StartRequestID()] = dead
		h.sweepAt(t, h.now)
		retried := h.claim(t, h.store.row(t, q.ID))
		h.store.sessions[retried.StartRequestID()] = domain.SessionRecord{ID: "w-2", IsTerminated: true}
		h.sweepAt(t, h.now)
		got := h.store.row(t, q.ID)
		if got.State != domain.QueuedStartFailed || len(h.notified) != 1 || h.notified[0].Start.Reason != rules.DeadReason(domain.SessionRecord{ID: "w-2"}) {
			t.Fatalf("row = %+v, notified = %+v", got, h.notified)
		}
	})
}

// S1: a start whose spawn answered with a session that already ended is not
// reported as started.
func TestSweepDoesNotReportADeadSessionAsStarted(t *testing.T) {
	h := newHarness(t)
	q := h.queue(t, domain.QueuedStart{}, nil)
	h.starter.start = func(q domain.QueuedStart) (domain.SessionID, error) {
		h.store.mu.Lock()
		defer h.store.mu.Unlock()
		h.store.sessions[q.StartRequestID()] = domain.SessionRecord{ID: "w-gone", IsTerminated: true, ClientRequestCommitted: true}
		return "w-gone", nil
	}
	h.sweepAt(t, q.NextCheckAt)
	if got := h.store.row(t, q.ID); got.State != domain.QueuedStartFailed || got.SessionID != "" {
		t.Fatalf("row = %+v", got)
	}
}

// S2: the workflow is recorded on the path that settles a crash, as on a
// normal start; one that cannot be recorded is told to the user and to the
// session that asked.
func TestStartedRecordsTheWorkflowAndTellsWhenItCannot(t *testing.T) {
	t.Run("settled after a crash", func(t *testing.T) {
		h := newHarness(t)
		q := h.claim(t, h.queue(t, domain.QueuedStart{}, nil))
		h.store.sessions[q.StartRequestID()] = domain.SessionRecord{ID: "w-made", ClientRequestCommitted: true}
		h.sweepAt(t, h.now)
		if !slices.Equal(h.starter.pipelines, []domain.SessionID{"w-made"}) {
			t.Fatalf("pipelines = %v", h.starter.pipelines)
		}
	})
	t.Run("recording fails", func(t *testing.T) {
		h := newHarness(t)
		h.starter.pipelineErr = apierr.Internal("PIPELINE_INTENT_FAILED", "Failed to record the task's pipeline selection")
		q := h.queue(t, domain.QueuedStart{ParentSessionID: "orch-1"}, nil)
		h.sweepAt(t, q.NextCheckAt)
		got := h.store.row(t, q.ID)
		if got.State != domain.QueuedStartStarted {
			t.Fatalf("row = %+v", got)
		}
		if len(h.notified) != 1 || h.notified[0].PipelineError != "Failed to record the task's pipeline selection" {
			t.Fatalf("notified = %+v", h.notified)
		}
		if len(h.told) != 1 || !strings.Contains(h.told[0].text, "workflow could not be recorded") {
			t.Fatalf("told = %+v", h.told)
		}
	})
}

// S3: a request id names its queued start, and another request under it is
// refused; two identical requests racing at the insert get one queued start.
func TestQueueAnswersTheSameRequestOnce(t *testing.T) {
	h := newHarness(t)
	q := h.queue(t, domain.QueuedStart{ClientRequestID: "req-1", ClientRequestHash: "h1"}, nil)
	got, found, err := h.svc.ForClientRequest(context.Background(), "req-1", "h1")
	if err != nil || !found || got.ID != q.ID {
		t.Fatalf("ForClientRequest = %+v, %v, %v", got, found, err)
	}
	if _, _, err := h.svc.ForClientRequest(context.Background(), "req-1", "other"); apiCode(err) != "CLIENT_REQUEST_CONFLICT" {
		t.Fatalf("another request under the id: err = %v", err)
	}
	if _, found, _ := h.svc.ForClientRequest(context.Background(), "", ""); found {
		t.Fatal("an empty id matched")
	}

	race := newHarness(t)
	var first domain.QueuedStart
	race.store.beforeInsert = func() {
		first = race.queue(t, domain.QueuedStart{ClientRequestID: "req-2", ClientRequestHash: "h2"}, nil)
	}
	second, err := race.svc.Queue(context.Background(), QueueInput{
		Start:   domain.QueuedStart{ProjectID: "proj", ClientRequestID: "req-2", ClientRequestHash: "h2", Uploads: []string{"up-1"}},
		Request: []byte(`{}`), Decision: usedUp(nil),
	})
	if err != nil || second.ID != first.ID {
		t.Fatalf("racing request: %+v, %v; first %s", second, err, first.ID)
	}
	if active, _ := race.store.ListActiveQueuedStarts(context.Background()); len(active) != 1 {
		t.Fatalf("active = %+v", active)
	}
	if len(race.files.held) != 0 {
		t.Fatalf("the losing request kept its files: %v", race.files.held)
	}
}

// S4: a look that cannot ask Smart Routing is logged and tried again; after
// three in a row the row says why, and a look that works clears it.
func TestSweepShowsWhyAfterRepeatedPreviewFailures(t *testing.T) {
	h := newHarness(t)
	q := h.queue(t, domain.QueuedStart{}, nil)
	failing := true
	h.starter.preview = func(domain.QueuedStart) (domain.RoutePreviewResult, error) {
		if failing {
			return domain.RoutePreviewResult{}, errors.New("agent catalog unavailable")
		}
		return usedUp(nil), nil
	}
	at := q.NextCheckAt
	for i := 1; i <= rules.LookFailuresShown; i++ {
		h.sweepAt(t, at)
		got := h.store.row(t, q.ID)
		shown := strings.Contains(got.Reason, "agent catalog unavailable")
		if got.LookFailures != i || shown != (i == rules.LookFailuresShown) || !got.NextCheckAt.Equal(at.Add(rules.StartRetry)) {
			t.Fatalf("after %d failures: %+v", i, got)
		}
		at = got.NextCheckAt
	}
	failing = false
	h.sweepAt(t, at)
	if got := h.store.row(t, q.ID); got.LookFailures != 0 || got.Reason != rules.Waiting(nil) {
		t.Fatalf("after a look that worked: %+v", got)
	}
}

// S5: at startup, kept files no active queued start names are removed; those
// of an active one, and fresh ones that may be a start being queued, stay.
func TestReleaseOrphanHolds(t *testing.T) {
	h := newHarness(t)
	q := h.queue(t, domain.QueuedStart{Uploads: []string{"up-1"}}, nil)
	old := h.now.Add(-time.Hour)
	ended := h.queue(t, domain.QueuedStart{Uploads: []string{"up-2"}}, nil)
	if ok, _ := h.store.UpdateQueuedStart(context.Background(), rules.End(ended, domain.QueuedStartFailed, "x", h.now), ended.Revision); !ok {
		t.Fatal("end")
	}
	h.files.holds = map[string]time.Time{
		q.ID:         old,
		ended.ID:     old,
		"qs-orphan":  old,
		"qs-queuing": h.now.Add(-time.Minute),
	}
	if err := h.svc.ReleaseOrphanHolds(context.Background()); err != nil {
		t.Fatal(err)
	}
	released := slices.Sorted(slices.Values(h.files.released))
	if want := slices.Sorted(slices.Values([]string{ended.ID, "qs-orphan"})); !slices.Equal(released, want) {
		t.Fatalf("released = %v, want %v", released, want)
	}
	if _, kept := h.files.holds[q.ID]; !kept {
		t.Fatal("an active queued start's files were removed")
	}
}

// R4: when a later attempt starts, the session an earlier one left as a
// failed start is ended, so it cannot be started again beside it; one with
// work in its worktree is kept and named to the user and the asking session.
func TestStartedEndsTheDeadAttemptsItLeft(t *testing.T) {
	for _, keep := range []bool{false, true} {
		h := newHarness(t)
		q := h.claim(t, h.queue(t, domain.QueuedStart{ParentSessionID: "orch-1"}, nil))
		dead := domain.SessionRecord{ID: "w-dead", ProvisionState: domain.SessionProvisionFailed}
		h.store.sessions[q.StartRequestID()] = dead
		h.checker.keep = map[domain.SessionID]bool{"w-dead": keep}
		h.sweepAt(t, h.now) // the crash's attempt is dead: tried again
		h.sweepAt(t, h.now.Add(rules.StartRetry+rules.Stagger))
		got := h.store.row(t, q.ID)
		if got.State != domain.QueuedStartStarted || got.SessionID == "w-dead" {
			t.Fatalf("keep=%v: row = %+v", keep, got)
		}
		if ended := slices.Contains(h.checker.ended, "w-dead"); ended == keep {
			t.Fatalf("keep=%v: ended = %v", keep, h.checker.ended)
		}
		wantKept := []domain.SessionID(nil)
		if keep {
			wantKept = []domain.SessionID{"w-dead"}
		}
		if len(h.notified) != 1 || !slices.Equal(h.notified[0].KeptAttempts, wantKept) {
			t.Fatalf("keep=%v: notified = %+v", keep, h.notified)
		}
		if named := len(h.told) == 1 && strings.Contains(h.told[0].text, "w-dead"); named != keep {
			t.Fatalf("keep=%v: told = %+v", keep, h.told)
		}
	}
}

// R3: starts queued at once for one project never pass its cap.
func TestQueueAtTheCapConcurrently(t *testing.T) {
	h := newHarness(t)
	for i := 1; i < rules.MaxPerProject; i++ {
		h.queue(t, domain.QueuedStart{}, nil)
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	queued, full := 0, 0
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := h.svc.Queue(context.Background(), QueueInput{Start: domain.QueuedStart{ProjectID: "proj"}, Request: []byte(`{}`), Decision: usedUp(nil)})
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				queued++
			case apiCode(err) == "QUEUED_STARTS_FULL":
				full++
			default:
				t.Errorf("Queue: %v", err)
			}
		}()
	}
	wg.Wait()
	if queued != 1 || full != 7 {
		t.Fatalf("queued %d, refused %d; want 1 and 7", queued, full)
	}
}

// R4: a person who retries an earlier attempt's failed session before the
// next attempt makes it the start: no second worker is made beside it.
func TestARetriedEarlierAttemptIsTheStart(t *testing.T) {
	h := newHarness(t)
	q := h.claim(t, h.queue(t, domain.QueuedStart{}, nil))
	first := q.StartRequestID()
	h.store.sessions[first] = domain.SessionRecord{ID: "w-1", ProvisionState: domain.SessionProvisionFailed}
	h.sweepAt(t, h.now)
	if got := h.store.row(t, q.ID); got.State != domain.QueuedStartQueued {
		t.Fatalf("row = %+v", got)
	}
	// The person pressed retry on w-1, and it runs.
	h.store.sessions[first] = domain.SessionRecord{ID: "w-1", ProvisionState: domain.SessionProvisionReady}
	h.sweepAt(t, h.now.Add(rules.StartRetry+rules.Stagger))
	got := h.store.row(t, q.ID)
	if got.State != domain.QueuedStartStarted || got.SessionID != "w-1" || len(h.starter.starts) != 0 || len(h.checker.ended) != 0 {
		t.Fatalf("row = %+v, starts = %v, ended = %v", got, h.starter.starts, h.checker.ended)
	}
}
