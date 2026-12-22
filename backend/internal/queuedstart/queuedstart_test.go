package queuedstart

import (
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/limitrecovery"
)

var t0 = time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)

func at(d time.Duration) *time.Time {
	v := t0.Add(d)
	return &v
}

func TestNextCheck(t *testing.T) {
	cases := []struct {
		name     string
		resetsAt *time.Time
		want     time.Time
	}{
		{"no reset known looks every 15 minutes", nil, t0.Add(CheckEvery)},
		{"a reset in 5 minutes looks just after it", at(5 * time.Minute), t0.Add(6 * time.Minute)},
		{"a weekly reset days away still looks every 15 minutes", at(5 * 24 * time.Hour), t0.Add(CheckEvery)},
		{"a reset just passed looks now", at(-2 * time.Minute), t0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := NextCheck(tc.resetsAt, t0); !got.Equal(tc.want) {
				t.Fatalf("NextCheck = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestNewAndStillUsedUp(t *testing.T) {
	q := New(domain.QueuedStart{ID: "qs-1"}, at(40*time.Minute), t0)
	if q.State != domain.QueuedStartQueued || !q.ExpiresAt.Equal(t0.Add(MaxAge)) || !q.NextCheckAt.Equal(t0.Add(CheckEvery)) {
		t.Fatalf("New = %+v", q)
	}
	if q.ResetsAt == nil || !q.ResetsAt.Equal(t0.Add(40*time.Minute)) {
		t.Fatalf("ResetsAt = %v", q.ResetsAt)
	}
	// The reset moved later: the time shown moves, the look stays bounded.
	later := t0.Add(CheckEvery)
	moved := StillUsedUp(q, at(3*time.Hour), later)
	if !moved.ResetsAt.Equal(t0.Add(3*time.Hour)) || !moved.NextCheckAt.Equal(later.Add(CheckEvery)) {
		t.Fatalf("moved = %+v", moved)
	}
	// No reset known any more: "starts when one has room".
	unknown := StillUsedUp(q, nil, later)
	if unknown.ResetsAt != nil || unknown.Reason != Waiting(nil) {
		t.Fatalf("unknown = %+v", unknown)
	}
	// A reset in the past is not shown as the time it starts.
	if past := New(domain.QueuedStart{}, at(-time.Minute), t0); past.ResetsAt != nil {
		t.Fatalf("past reset kept: %v", past.ResetsAt)
	}
}

func TestDueAndExpired(t *testing.T) {
	q := New(domain.QueuedStart{}, nil, t0)
	if Due(q, t0) || !Due(q, q.NextCheckAt) {
		t.Fatal("Due must wait for NextCheckAt")
	}
	if Expired(q, t0.Add(MaxAge-time.Second)) || !Expired(q, t0.Add(MaxAge)) {
		t.Fatal("Expired must wait for MaxAge")
	}
	claimed := Claim(q, t0)
	if Due(claimed, t0.Add(time.Hour)) || Expired(claimed, t0.Add(MaxAge)) {
		t.Fatal("a start being made is neither due nor expired")
	}
}

func TestCheck(t *testing.T) {
	open, closed := true, false
	base := domain.QueuedStart{ID: "qs-1", IssueID: "42", ParentSessionID: "orch-1"}
	live := Facts{ProjectFound: true, ParentLive: true, FilesKept: true}
	cases := []struct {
		name        string
		q           domain.QueuedStart
		facts       Facts
		want        Verdict
		reason      string
		parentEnded bool
	}{
		{"all still there starts", base, live, Start, "", false},
		{"project removed cancels", base, Facts{}, Cancel, "its project was removed", false},
		{"project archived cancels", base, Facts{ProjectFound: true, ProjectArchived: true}, Cancel, "its project was archived", false},
		{"issue closed cancels", base, Facts{ProjectFound: true, IssueOpen: &closed, ParentLive: true}, Cancel, "its issue 42 is closed", false},
		{"issue open starts", base, Facts{ProjectFound: true, IssueOpen: &open, ParentLive: true}, Start, "", false},
		{"issue with a live worker cancels", base, Facts{ProjectFound: true, IssueWorker: "w-7", ParentLive: true}, Cancel, "its issue 42 already has a worker (w-7)", false},
		{"files gone fails", func() domain.QueuedStart { q := base; q.Files = true; return q }(), Facts{ProjectFound: true, ParentLive: true}, Fail, "the files it was given are no longer there", false},
		{"parent ended still starts and says so", base, Facts{ProjectFound: true}, Start, "", true},
		{"no parent never counts as ended", domain.QueuedStart{ID: "qs-2"}, Facts{ProjectFound: true}, Start, "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, verdict, reason := Check(tc.q, tc.facts)
			if verdict != tc.want || reason != tc.reason || got.ParentEnded != tc.parentEnded {
				t.Fatalf("Check = (%v, %q, parentEnded %v), want (%v, %q, %v)", verdict, reason, got.ParentEnded, tc.want, tc.reason, tc.parentEnded)
			}
		})
	}
}

func TestStartFailed(t *testing.T) {
	q := Claim(New(domain.QueuedStart{}, nil, t0), t0)
	retried := StartFailed(q, "daemon busy", true, t0)
	if retried.State != domain.QueuedStartQueued || !retried.NextCheckAt.Equal(t0.Add(StartRetry)) || retried.StartTries != 1 {
		t.Fatalf("first transient failure = %+v", retried)
	}
	failed := StartFailed(Claim(retried, t0), "daemon busy", true, t0)
	if failed.State != domain.QueuedStartFailed || failed.Reason != "daemon busy" {
		t.Fatalf("second transient failure = %+v", failed)
	}
	permanent := StartFailed(q, "bad request", false, t0)
	if permanent.State != domain.QueuedStartFailed {
		t.Fatalf("permanent failure = %+v", permanent)
	}
}

// The stagger is the one the usage-limit recovery uses: one constant.
func TestStaggerIsShared(t *testing.T) {
	if Stagger != limitrecovery.Stagger {
		t.Fatalf("Stagger = %v, limitrecovery.Stagger = %v", Stagger, limitrecovery.Stagger)
	}
}

func TestAttemptOf(t *testing.T) {
	for _, tc := range []struct {
		name  string
		rec   domain.SessionRecord
		found bool
		want  Attempt
	}{
		{name: "no session", want: NotMade},
		{name: "running", rec: domain.SessionRecord{ClientRequestCommitted: true}, found: true, want: Made},
		{name: "still provisioning", rec: domain.SessionRecord{ProvisionState: domain.SessionProvisionProvisioning}, found: true, want: Made},
		{name: "launched, commit lost to a crash", rec: domain.SessionRecord{}, found: true, want: Made},
		{name: "provisioning failed", rec: domain.SessionRecord{ProvisionState: domain.SessionProvisionFailed}, found: true, want: Dead},
		{name: "terminated", rec: domain.SessionRecord{IsTerminated: true}, found: true, want: Dead},
		{name: "committed, then ended", rec: domain.SessionRecord{IsTerminated: true, ClientRequestCommitted: true}, found: true, want: Dead},
	} {
		if got := AttemptOf(tc.rec, tc.found); got != tc.want {
			t.Errorf("%s: AttemptOf = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestStartRequestIDChangesWithEachAttempt(t *testing.T) {
	q := domain.QueuedStart{ID: "qs-1"}
	if got := q.StartRequestID(); got != "queued:qs-1" {
		t.Fatalf("first attempt = %s", got)
	}
	q = StartFailed(q, "busy", true, t0)
	if got := q.StartRequestID(); got != "queued:qs-1:2" {
		t.Fatalf("second attempt = %s", got)
	}
}

func TestLookFailedShowsWhyAfterSomeAndLookedClearsIt(t *testing.T) {
	q := New(domain.QueuedStart{ID: "qs-1"}, nil, t0)
	for i := 1; i < LookFailuresShown; i++ {
		q = LookFailed(q, "catalog down", t0)
		if q.Reason != Waiting(nil) {
			t.Fatalf("after %d: reason = %q", i, q.Reason)
		}
	}
	q = LookFailed(q, "catalog down", t0)
	if q.Reason == Waiting(nil) || !q.NextCheckAt.Equal(t0.Add(StartRetry)) {
		t.Fatalf("after %d: %+v", LookFailuresShown, q)
	}
	if q = Looked(q); q.LookFailures != 0 || q.Reason != Waiting(nil) {
		t.Fatalf("Looked = %+v", q)
	}
}

func TestOrphanHold(t *testing.T) {
	if OrphanHold(true, t0.Add(-time.Hour), t0) {
		t.Fatal("an active start's files are orphaned")
	}
	if OrphanHold(false, t0.Add(-OrphanHoldAge+time.Second), t0) {
		t.Fatal("fresh files may be a start being queued")
	}
	if !OrphanHold(false, t0.Add(-OrphanHoldAge), t0) {
		t.Fatal("old files no start keeps stay")
	}
}
