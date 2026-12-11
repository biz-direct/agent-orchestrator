package lifecycle

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// fakeParked stands in for Session Manager's parked workers. Its wakes run
// on lifecycle's background goroutine, so it only records what happened;
// settle applies a successful wake to the store, as the real one would.
type fakeParked struct {
	mu        sync.Mutex
	parked    map[domain.SessionID]bool
	failWakes int
	wakes     int
	delivered []string
	clientIDs []string
	woken     []domain.SessionID
	// gate, when set, holds every wake until it is closed: a slow resume.
	gate chan struct{}
}

func (f *fakeParked) IsParked(_ context.Context, id domain.SessionID) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.parked[id], nil
}

func (f *fakeParked) WakeParkedForNudge(ctx context.Context, id domain.SessionID, msg string) (bool, error) {
	if f.gate != nil {
		<-f.gate
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.parked[id] {
		return false, nil
	}
	f.wakes++
	if f.failWakes > 0 {
		f.failWakes--
		return true, errors.New("could not resume the parked session's conversation")
	}
	delete(f.parked, id)
	f.woken = append(f.woken, id)
	f.delivered = append(f.delivered, msg)
	f.clientIDs = append(f.clientIDs, ports.ClientMessageIDFromContext(ctx))
	return true, nil
}

func (f *fakeParked) counts() (wakes, delivered int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.wakes, len(f.delivered)
}

// settle waits for lifecycle's running wakes and marks woken sessions live.
func settle(m *Manager, st *fakeStore, f *fakeParked) {
	m.parkedWakes.wait()
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, id := range f.woken {
		rec := st.sessions[id]
		rec.Activity.State = domain.ActivityIdle
		st.sessions[id] = rec
	}
	f.woken = nil
}

func parkedWorker(id domain.SessionID) domain.SessionRecord {
	rec := working(id)
	rec.Activity.State = domain.ActivityExited
	return rec
}

func newParkedManager(t *testing.T) (*Manager, *fakeStore, *fakeMessenger, *fakeParked) {
	t.Helper()
	m, st, msg := newManager()
	st.sessions["mer-1"] = parkedWorker("mer-1")
	parked := &fakeParked{parked: map[domain.SessionID]bool{"mer-1": true}}
	m.SetParkedSessions(parked)
	return m, st, msg, parked
}

func TestPRObservation_ParkedWorkerWakesForEachNudge(t *testing.T) {
	failingCI := []ports.PRCheckObservation{{Name: "build", CommitHash: "c1", Status: domain.PRCheckFailed, LogTail: "boom"}}
	for _, tc := range []struct {
		name     string
		comments []domain.PullRequestComment
		o        ports.PRObservation
		want     string
	}{
		{name: "ci failure", o: ports.PRObservation{Fetched: true, URL: "pr1", CI: domain.CIFailing, Checks: failingCI}, want: "CI is failing on your PR."},
		{
			name:     "review comments",
			comments: []domain.PullRequestComment{{ID: "1", Author: "alice", Body: "fix this", AutoInjectReview: true}},
			o:        ports.PRObservation{Fetched: true, URL: "pr1", Review: domain.ReviewChangesRequest},
			want:     "fix this",
		},
		{name: "merge conflict", o: ports.PRObservation{Fetched: true, URL: "pr1", Mergeability: domain.MergeConflicting}, want: "merge conflicts"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, st, msg, parked := newParkedManager(t)
			st.comments["pr1"] = tc.comments
			if err := m.ApplyPRObservation(ctx, "mer-1", tc.o); err != nil {
				t.Fatal(err)
			}
			settle(m, st, parked)
			if len(msg.msgs) != 0 {
				t.Fatalf("a nudge was written to the parked worker's pane: %v", msg.msgs)
			}
			if len(parked.delivered) != 1 || !strings.Contains(parked.delivered[0], tc.want) {
				t.Fatalf("woken worker received %q, want one nudge containing %q", parked.delivered, tc.want)
			}
			// The worker is awake now. The next observations record the nudge
			// the wake delivered; none delivers it again.
			for range 2 {
				if err := m.ApplyPRObservation(ctx, "mer-1", tc.o); err != nil {
					t.Fatal(err)
				}
			}
			if len(parked.delivered)+len(msg.msgs) != 1 || parked.wakes != 1 {
				t.Fatalf("nudge delivered again after the wake: woken=%v pane=%v wakes=%d", parked.delivered, msg.msgs, parked.wakes)
			}
		})
	}
}

// An agent that crashed or was exited on purpose is not parked: it gets no
// nudge and is not woken, as before parking existed.
func TestPRObservation_ExitedWorkerThatIsNotParkedIsNotWoken(t *testing.T) {
	m, st, msg, parked := newParkedManager(t)
	delete(parked.parked, "mer-1")
	o := ports.PRObservation{Fetched: true, URL: "pr1", Mergeability: domain.MergeConflicting, CI: domain.CIFailing,
		Checks: []ports.PRCheckObservation{{Name: "build", CommitHash: "c1", Status: domain.PRCheckFailed}}}
	if err := m.ApplyPRObservation(ctx, "mer-1", o); err != nil {
		t.Fatal(err)
	}
	settle(m, st, parked)
	if len(msg.msgs) != 0 || parked.wakes != 0 {
		t.Fatalf("exited worker was nudged: pane=%v wakes=%d", msg.msgs, parked.wakes)
	}
	// Its re-arm still runs: conflict cleared while exited, then the agent is
	// resumed by hand and conflicts again.
	if err := m.ApplyPRObservation(ctx, "mer-1", ports.PRObservation{Fetched: true, URL: "pr1", Mergeability: domain.MergeMergeable}); err != nil {
		t.Fatal(err)
	}
	st.sessions["mer-1"] = working("mer-1")
	if err := m.ApplyPRObservation(ctx, "mer-1", ports.PRObservation{Fetched: true, URL: "pr1", Mergeability: domain.MergeConflicting}); err != nil {
		t.Fatal(err)
	}
	if len(msg.msgs) != 1 || !strings.Contains(msg.msgs[0], "merge conflicts") {
		t.Fatalf("resumed worker messages = %v, want the merge-conflict nudge", msg.msgs)
	}
}

// A failed wake is retried on a later observation, no sooner than a backoff
// that doubles with each failure, and the nudge is delivered exactly once.
func TestPRObservation_FailedWakeBacksOffAndRetries(t *testing.T) {
	m, st, msg, parked := newParkedManager(t)
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	m.clock = func() time.Time { return now }
	parked.failWakes = 2
	o := ports.PRObservation{Fetched: true, URL: "pr1", CI: domain.CIFailing,
		Checks: []ports.PRCheckObservation{{Name: "build", CommitHash: "c1", Status: domain.PRCheckFailed, LogTail: "boom"}}}
	observe := func(at time.Duration) {
		t.Helper()
		now = time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC).Add(at)
		if err := m.ApplyPRObservation(ctx, "mer-1", o); err != nil {
			t.Fatal(err)
		}
		settle(m, st, parked)
	}
	expectWakes := func(want int) {
		t.Helper()
		if wakes, _ := parked.counts(); wakes != want {
			t.Fatalf("at %s: %d wakes, want %d", now.Format(time.TimeOnly), wakes, want)
		}
	}

	observe(0) // first wake fails: back off 30s
	expectWakes(1)
	observe(29 * time.Second)
	expectWakes(1)
	observe(30 * time.Second) // second wake fails: back off 60s
	expectWakes(2)
	observe(89 * time.Second)
	expectWakes(2)
	observe(90 * time.Second) // third wake succeeds
	expectWakes(3)
	observe(91 * time.Second) // records the delivered nudge
	observe(200 * time.Second)
	if len(parked.delivered) != 1 || len(msg.msgs) != 0 {
		t.Fatalf("woken=%v pane=%v, want the nudge delivered once by the third wake", parked.delivered, msg.msgs)
	}
	if got := []time.Duration{parkedWakeBackoff(1), parkedWakeBackoff(2), parkedWakeBackoff(3), parkedWakeBackoff(20)}; got[0] != 30*time.Second || got[1] != time.Minute || got[2] != 2*time.Minute || got[3] != parkedWakeBackoffMax {
		t.Fatalf("backoff = %v, want 30s, 1m, 2m and a cap of %s", got, parkedWakeBackoffMax)
	}
}

// A parked worker's slow wake runs in the background: neither its own PR
// poll nor another session's poll or review notice waits for it.
func TestParkedWakeDoesNotHoldUpOtherSessions(t *testing.T) {
	st := &noticeStore{fakeStore: newFakeStore()}
	msg := &fakeMessenger{}
	m := New(st, msg)
	st.sessions["mer-1"] = parkedWorker("mer-1")
	st.sessions["w-1"] = working("w-1")
	parked := &fakeParked{parked: map[domain.SessionID]bool{"mer-1": true}, gate: make(chan struct{})}
	m.SetParkedSessions(parked)
	// Both sessions have a review-done notice waiting.
	slowRun := doneRun("run-slow", domain.ReviewRunFailed, domain.VerdictNone, "", "reviewer exited")
	slowRun.RequesterSessionID, slowRun.SessionID = "mer-1", "mer-1"
	st.runs = []domain.ReviewRun{slowRun, doneRun("run-live", domain.ReviewRunFailed, domain.VerdictNone, "", "reviewer exited")}
	conflict := ports.PRObservation{Fetched: true, URL: "pr1", Mergeability: domain.MergeConflicting}

	done := make(chan error, 1)
	go func() {
		err := m.ApplyPRObservation(ctx, "mer-1", conflict)
		if err == nil {
			err = m.DeliverReviewDoneNotices(ctx, "mer-1")
		}
		if err == nil {
			err = m.ApplyPRObservation(ctx, "w-1", ports.PRObservation{Fetched: true, URL: "pr2", Mergeability: domain.MergeConflicting})
		}
		if err == nil {
			err = m.DeliverReviewDoneNotices(ctx, "w-1")
		}
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		close(parked.gate)
		t.Fatal("a parked worker's slow wake held up the polls")
	}
	if len(msg.msgs) != 2 || st.notice("run-live") != domain.ReviewWorkerNoticeSent || st.notice("run-slow") != domain.ReviewWorkerNoticePending {
		t.Fatalf("while the wake runs: pane=%v live notice=%q parked notice=%q", msg.msgs, st.notice("run-live"), st.notice("run-slow"))
	}
	close(parked.gate)
	settle(m, st.fakeStore, parked)
	if _, delivered := parked.counts(); delivered != 1 {
		t.Fatalf("the slow wake delivered %d nudges, want 1", delivered)
	}
}

func TestReviewDoneNotice_ParkedWorkerWakesForIt(t *testing.T) {
	m, st, msg := newNoticeManager(t)
	st.sessions["w-1"] = parkedWorker("w-1")
	parked := &fakeParked{parked: map[domain.SessionID]bool{"w-1": true}, failWakes: 1}
	m.SetParkedSessions(parked)
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	m.clock = func() time.Time { return now }
	st.runs = []domain.ReviewRun{doneRun("run-f", domain.ReviewRunFailed, domain.VerdictNone, "", "reviewer exited")}
	deliver := func() {
		t.Helper()
		if err := m.DeliverReviewDoneNotices(ctx, "w-1"); err != nil {
			t.Fatal(err)
		}
		settle(m, st.fakeStore, parked)
	}

	// A failed wake keeps the notice pending without spending an attempt.
	deliver()
	if got := st.run("run-f"); got.WorkerNotice != domain.ReviewWorkerNoticePending || got.WorkerNoticeAttempts != 0 {
		t.Fatalf("after a failed wake the notice is %q with %d attempts, want pending with none", got.WorkerNotice, got.WorkerNoticeAttempts)
	}
	now = now.Add(parkedWakeBackoffBase)
	deliver() // the second wake delivers it
	deliver() // the next pass records it
	if len(msg.msgs) != 0 || len(parked.delivered) != 1 {
		t.Fatalf("pane=%v woken=%v, want the notice delivered by the wake", msg.msgs, parked.delivered)
	}
	assertContains(t, parked.delivered[0], "AO review done: failed", "Run: run-f")
	if got := st.notice("run-f"); got != domain.ReviewWorkerNoticeSent {
		t.Fatalf("notice = %q, want sent", got)
	}
	deliver()
	if len(parked.delivered)+len(msg.msgs) != 1 {
		t.Fatalf("notice repeated: woken=%v pane=%v", parked.delivered, msg.msgs)
	}
}

func TestReviewDoneNotice_ExitedWorkerThatIsNotParkedWaits(t *testing.T) {
	m, st, msg := newNoticeManager(t)
	st.sessions["w-1"] = parkedWorker("w-1")
	parked := &fakeParked{parked: map[domain.SessionID]bool{}}
	m.SetParkedSessions(parked)
	st.runs = []domain.ReviewRun{doneRun("run-f", domain.ReviewRunFailed, domain.VerdictNone, "", "reviewer exited")}
	if err := m.DeliverReviewDoneNotices(ctx, "w-1"); err != nil {
		t.Fatal(err)
	}
	settle(m, st.fakeStore, parked)
	if len(msg.msgs) != 0 || parked.wakes != 0 || st.notice("run-f") != domain.ReviewWorkerNoticePending {
		t.Fatalf("exited worker: pane=%v wakes=%d notice=%q", msg.msgs, parked.wakes, st.notice("run-f"))
	}
}

// A review-done notice is rebuilt from the SCM snapshot on every pass, so its
// text can change between the wake that delivered it and the pass that
// records it. It is still recorded once, not pasted again.
func TestReviewDoneNotice_TextChangedAfterTheWakeIsNotPastedAgain(t *testing.T) {
	m, st, msg := newNoticeManager(t)
	st.sessions["w-1"] = parkedWorker("w-1")
	parked := &fakeParked{parked: map[domain.SessionID]bool{"w-1": true}}
	m.SetParkedSessions(parked)
	st.runs = []domain.ReviewRun{doneRun("run-1", domain.ReviewRunCompleted, domain.VerdictChangesRequested, "555", "Two issues.")}

	// The posted review is not in the snapshot yet: the wake delivers text A.
	if err := m.DeliverReviewDoneNotices(ctx, "w-1"); err != nil {
		t.Fatal(err)
	}
	settle(m, st.fakeStore, parked)
	if len(parked.delivered) != 1 || !strings.Contains(parked.delivered[0], "Inline comments: unknown") {
		t.Fatalf("wake delivered %q, want the notice without observed comments", parked.delivered)
	}
	// Meanwhile the poll stores the review and its comments, so the next pass
	// builds text B.
	st.reviews[donePR] = []domain.PullRequestReview{observedReview("555")}
	st.comments[donePR] = changesRequestedComments()
	if err := m.DeliverReviewDoneNotices(ctx, "w-1"); err != nil {
		t.Fatal(err)
	}
	if len(msg.msgs) != 0 || len(parked.delivered) != 1 {
		t.Fatalf("notice pasted again after its text changed: pane=%q woken=%d", msg.msgs, len(parked.delivered))
	}
	if got := st.notice("run-1"); got != domain.ReviewWorkerNoticeSent {
		t.Fatalf("notice = %q, want sent", got)
	}
}

// The same holds for a PR nudge whose text a later observation rebuilds: it
// is remembered by its dedup key and signature.
func TestPRObservation_NudgeTextChangedAfterTheWakeIsNotPastedAgain(t *testing.T) {
	m, st, msg, parked := newParkedManager(t)
	comment := domain.PullRequestComment{ID: "1", Author: "alice", Body: "fix this", AutoInjectReview: true}
	st.comments["pr1"] = []domain.PullRequestComment{comment}
	o := ports.PRObservation{Fetched: true, URL: "pr1", Review: domain.ReviewChangesRequest}
	if err := m.ApplyPRObservation(ctx, "mer-1", o); err != nil {
		t.Fatal(err)
	}
	settle(m, st, parked)
	if len(parked.delivered) != 1 {
		t.Fatalf("wake delivered %q, want the review nudge", parked.delivered)
	}
	// The message is rebuilt from what the store holds now.
	m.guard.SetParkedWaker(textChangingWaker{m.parkedWakes})
	if err := m.ApplyPRObservation(ctx, "mer-1", o); err != nil {
		t.Fatal(err)
	}
	if len(msg.msgs) != 0 || len(parked.delivered) != 1 {
		t.Fatalf("nudge pasted again after its text changed: pane=%q woken=%d", msg.msgs, len(parked.delivered))
	}
}

// textChangingWaker plays a rebuilt message: same nudge, different text.
type textChangingWaker struct{ w *parkedWakes }

func (t textChangingWaker) WakeParkedForNudge(ctx context.Context, id domain.SessionID, msg string) (bool, error) {
	return t.w.WakeParkedForNudge(ctx, id, msg+"\n(rebuilt)")
}
