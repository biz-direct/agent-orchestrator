package limitrecovery

import (
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

var testNow = time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)

func at(minutes int) time.Time { return testNow.Add(time.Duration(minutes) * time.Minute) }

func ptr[T any](v T) *T { return &v }

func TestHold(t *testing.T) {
	wait := domain.LimitWait{LaunchID: "launch-1", FailedAt: at(-30)}
	moved := wait
	moved.MovedAt = ptr(at(-5))
	idle := Session{Found: true, Terminal: true, LaunchID: "launch-1", State: domain.ActivityIdle, LastInputAt: at(-40)}
	with := func(change func(*Session)) Session { s := idle; change(&s); return s }
	for _, tc := range []struct {
		name      string
		wait      domain.LimitWait
		session   Session
		reason    string
		permanent bool
	}{
		{name: "idle at the limit", wait: wait, session: idle},
		{name: "ended", wait: wait, session: with(func(s *Session) { s.Terminated = true }), reason: "ended", permanent: true},
		{name: "gone", wait: wait, session: Session{}, reason: "ended", permanent: true},
		{name: "moved to chat", wait: wait, session: with(func(s *Session) { s.Terminal = false }), reason: "left the terminal", permanent: true},
		{name: "reported done", wait: wait, session: with(func(s *Session) { s.ReportedDone = true }), reason: "reported done", permanent: true},
		{name: "input after the limit", wait: wait, session: with(func(s *Session) { s.LastInputAt = at(-10) }), reason: "got input", permanent: true},
		{name: "input before a move it made", wait: moved, session: with(func(s *Session) { s.LastInputAt = at(-10) })},
		{name: "input after a move it made", wait: moved, session: with(func(s *Session) { s.LastInputAt = at(-1) }), reason: "got input", permanent: true},
		{name: "restarted", wait: wait, session: with(func(s *Session) { s.LaunchID = "launch-2" }), reason: "restarted", permanent: true},
		{name: "interrupted or working", wait: wait, session: with(func(s *Session) { s.State = domain.ActivityActive }), reason: "no longer idle", permanent: true},
		{name: "killed", wait: wait, session: with(func(s *Session) { s.State = domain.ActivityExited }), reason: "no longer idle", permanent: true},
		{name: "waiting for a decision", wait: wait, session: with(func(s *Session) { s.State = domain.ActivityWaitingInput }), reason: "decision", permanent: true},
		{name: "blocked", wait: wait, session: with(func(s *Session) { s.State = domain.ActivityBlocked }), reason: "decision", permanent: true},
		{name: "parked by AO while idle", wait: wait, session: with(func(s *Session) { s.State = domain.ActivityExited; s.Parked = ptr(domain.ParkReasonIdle) })},
		{name: "parked for memory", wait: wait, session: with(func(s *Session) { s.State = domain.ActivityExited; s.Parked = ptr(domain.ParkReasonPressure) })},
		{name: "parked by a person", wait: wait, session: with(func(s *Session) { s.Parked = ptr(domain.ParkReasonManual) }), reason: "parked by a person", permanent: true},
		{name: "parked after done", wait: wait, session: with(func(s *Session) { s.Parked = ptr(domain.ParkReasonDone) }), reason: "parked by a person", permanent: true},
		{name: "another move running", wait: wait, session: with(func(s *Session) { s.Transition = true }), reason: "another move"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reason, permanent := Hold(tc.wait, tc.session)
			if tc.reason == "" && reason != "" || !strings.Contains(reason, tc.reason) || permanent != tc.permanent {
				t.Fatalf("Hold = %q, %v; want %q, %v", reason, permanent, tc.reason, tc.permanent)
			}
		})
	}
}

func TestRecordCarriesContinuesAndStopsAQuickReturn(t *testing.T) {
	fresh := Record(nil, "s", domain.HarnessCodex, "l", "team", "Usage limit reached", at(0), nil, at(0))
	if fresh.Phase != domain.LimitWaitPending || fresh.Message != "Usage limit reached" {
		t.Fatalf("first limit = %+v", fresh)
	}
	prev := domain.LimitWait{Phase: domain.LimitWaitContinued, ContinuedAt: ptr(at(-5)), Continues: []time.Time{at(-25 * 60), at(-300), at(-5)}}
	quick := Record(&prev, "s", domain.HarnessCodex, "l", "team", "", at(0), nil, at(0))
	if quick.Phase != domain.LimitWaitStopped || !strings.Contains(quick.StopReason, "10 minutes") {
		t.Fatalf("limit 5 minutes after a continue = %+v, want stopped", quick)
	}
	if len(quick.Continues) != 2 {
		t.Fatalf("continues = %v, want the two of the last 24h", quick.Continues)
	}
	prev.ContinuedAt = ptr(at(-11))
	if later := Record(&prev, "s", domain.HarnessCodex, "l", "team", "", at(0), nil, at(0)); later.Phase != domain.LimitWaitPending {
		t.Fatalf("limit 11 minutes after a continue = %+v, want pending", later)
	}
	long := strings.Repeat("é", MessageCap)
	if got := Record(nil, "s", domain.HarnessCodex, "l", "", long, at(0), nil, at(0)).Message; len(got) > MessageCap+len("…") || !strings.HasSuffix(got, "…") {
		t.Fatalf("long message kept as %d bytes", len(got))
	}
}

func TestCapAllowsSixContinuesADay(t *testing.T) {
	w := domain.LimitWait{}
	for i := range MaxContinuesPerDay {
		if CapReached(w, at(i*60)) {
			t.Fatalf("cap reached after %d continues", i)
		}
		w = Continued(w, at(i*60))
	}
	if !CapReached(w, at(MaxContinuesPerDay*60)) {
		t.Fatal("a seventh continue in 24h was allowed")
	}
	// The first one falls out of the window a day later.
	if CapReached(w, at(24*60+1)) {
		t.Fatal("cap still reached after the oldest continue aged out")
	}
}

func TestUsedUpUntil(t *testing.T) {
	window := func(used float64, reset *time.Time) domain.AgentAccountLimitWindow {
		return domain.AgentAccountLimitWindow{UsedPercent: used, ResetsAt: reset}
	}
	scoped := func(scope string, used float64, reset *time.Time) domain.AgentAccountLimitWindow {
		w := window(used, reset)
		w.Scope = scope
		return w
	}
	read := func(windows ...domain.AgentAccountLimitWindow) *domain.AgentAccountLimits {
		return &domain.AgentAccountLimits{FetchedAt: at(-1), Windows: windows}
	}
	for _, tc := range []struct {
		name          string
		model         string
		limits        *domain.AgentAccountLimits
		until         *time.Time
		usedUp, known bool
	}{
		{name: "no reading"},
		{name: "read after now", limits: &domain.AgentAccountLimits{FetchedAt: at(1), Windows: []domain.AgentAccountLimitWindow{window(100, ptr(at(60)))}}},
		{name: "room", limits: read(window(40, ptr(at(60)))), known: true},
		{name: "5h used up", limits: read(window(100, ptr(at(60))), window(30, ptr(at(3000)))), until: ptr(at(60)), usedUp: true, known: true},
		{name: "both used up: the later reset", limits: read(window(100, ptr(at(60))), window(100, ptr(at(3000)))), until: ptr(at(3000)), usedUp: true, known: true},
		{name: "used up with no reset", limits: read(window(100, nil)), usedUp: true, known: true},
		{name: "reset already passed", limits: read(window(100, ptr(at(-5)))), known: true},
		{name: "another model's window is used up", model: "claude-sonnet-5",
			limits: read(scoped("opus", 100, ptr(at(6000))), window(40, ptr(at(60)))), known: true},
		{name: "this model's window is used up", model: "claude-opus-5",
			limits: read(scoped("opus", 100, ptr(at(6000))), window(40, ptr(at(60)))), until: ptr(at(6000)), usedUp: true, known: true},
		{name: "unknown model: every window counts",
			limits: read(scoped("opus", 100, ptr(at(6000))), window(40, ptr(at(60)))), until: ptr(at(6000)), usedUp: true, known: true},
		{name: "a reached scope with no window", model: "claude-opus-5",
			limits: &domain.AgentAccountLimits{FetchedAt: at(-1), Windows: []domain.AgentAccountLimitWindow{window(40, ptr(at(60)))}, ReachedScopes: []string{"opus"}}, usedUp: true, known: true},
		{name: "a reached scope keeps a window's reset", model: "claude-opus-5",
			limits: &domain.AgentAccountLimits{FetchedAt: at(-1), Windows: []domain.AgentAccountLimitWindow{scoped("opus", 100, ptr(at(90)))}, ReachedScopes: []string{"opus"}}, until: ptr(at(90)), usedUp: true, known: true},
		{name: "another model's reached scope", model: "claude-sonnet-5",
			limits: &domain.AgentAccountLimits{FetchedAt: at(-1), Windows: []domain.AgentAccountLimitWindow{window(40, ptr(at(60)))}, ReachedScopes: []string{"opus"}}, known: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			until, usedUp, known := UsedUpUntil(tc.limits, domain.AgentAccountProviderClaude, tc.model, testNow)
			if usedUp != tc.usedUp || known != tc.known || (until == nil) != (tc.until == nil) || until != nil && !until.Equal(*tc.until) {
				t.Fatalf("UsedUpUntil = %v, %v, %v; want %v, %v, %v", until, usedUp, known, tc.until, tc.usedUp, tc.known)
			}
		})
	}
}

func TestResumeAtStaggersSessionsWaitingForOneReset(t *testing.T) {
	reset := at(90)
	if got := ResumeAt(&reset, 0, testNow); !got.Equal(reset.Add(ResetSlack)) {
		t.Fatalf("first = %v", got)
	}
	if got := ResumeAt(&reset, 2, testNow); !got.Equal(reset.Add(ResetSlack + 2*Stagger)) {
		t.Fatalf("third = %v", got)
	}
	if got := ResumeAt(nil, 0, testNow); !got.Equal(testNow.Add(RecheckEvery)) {
		t.Fatalf("no reset = %v", got)
	}
	if past := at(-10); !ResumeAt(&past, 0, testNow).Equal(testNow.Add(RecheckEvery)) {
		t.Fatal("a reset in the past was not re-read later")
	}
}

func TestAvoidKeepsAccountsLeftAtALimitUntilTheirReset(t *testing.T) {
	// The session left a at a limit, then b; now c is used up too.
	first := Record(nil, "s", domain.HarnessCodex, "l", "a", "", at(-120), ptr(at(60)), at(-120))
	second := Record(&first, "s", domain.HarnessCodex, "l", "b", "", at(-60), ptr(at(-1)), at(-60))
	third := Record(&second, "s", domain.HarnessCodex, "l", "c", "", at(0), nil, at(0))
	// b reset a minute ago, so a move may use it again; a has not.
	if got := Avoid(third, testNow); strings.Join(got, ",") != "c,a" {
		t.Fatalf("Avoid = %v, want c,a", got)
	}
	// Back on a after its reset: a is current, not a duplicate.
	fourth := Record(&third, "s", domain.HarnessCodex, "l", "a", "", at(90), nil, at(90))
	if got := Avoid(fourth, at(90)); strings.Join(got, ",") != "a,c" {
		t.Fatalf("Avoid after a reset = %v, want a,c", got)
	}
	// c named no reset: it is avoided for UnknownResetAvoid after its limit.
	if got := Avoid(fourth, at(0).Add(UnknownResetAvoid)); strings.Join(got, ",") != "a" {
		t.Fatalf("Avoid 5h after c's limit = %v, want a", got)
	}
}

func TestContinueTextAsksToCheckTheStateFirst(t *testing.T) {
	for _, moved := range []bool{false, true} {
		text := ContinueText(moved)
		for _, want := range []string{"cut off by your account's usage limit", "git status", "pull requests", "before you repeat anything"} {
			if !strings.Contains(text, want) {
				t.Fatalf("moved=%v: %q lacks %q", moved, text, want)
			}
		}
		if moved != strings.Contains(text, "moved this session") {
			t.Fatalf("moved=%v: %q", moved, text)
		}
	}
}

func TestNextLookFindsRoomBeforeTheOwnReset(t *testing.T) {
	own := at(5 * 24 * 60) // a weekly window five days away
	w := domain.LimitWait{AccountID: "pro"}
	soon := at(20)
	if got := NextLook(w, domain.HandoffOutlook{NextRoom: &soon}, &own, testNow); got == nil || !got.Equal(soon.Add(ResetSlack)) {
		t.Fatalf("another account resets in 20 minutes: %v", got)
	}
	if got := NextLook(w, domain.HandoffOutlook{Unknown: true}, &own, testNow); got == nil || !got.Equal(testNow.Add(RecheckEvery)) {
		t.Fatalf("unknown usage: %v, want a bounded recheck", got)
	}
	late := at(6 * 24 * 60)
	if got := NextLook(w, domain.HandoffOutlook{NextRoom: &late}, &own, testNow); got != nil {
		t.Fatalf("room only after the own reset: %v, want none", got)
	}
	left := domain.LimitWait{AccountID: "pro", Left: []domain.LimitWaitAccount{{ID: "team", ResetsAt: ptr(at(45))}}}
	if got := NextLook(left, domain.HandoffOutlook{}, &own, testNow); got == nil || !got.Equal(at(45).Add(ResetSlack)) {
		t.Fatalf("an account left earlier resets: %v", got)
	}
	if got := NextLook(w, domain.HandoffOutlook{}, &own, testNow); got != nil {
		t.Fatalf("nothing to wait for: %v", got)
	}
}

func TestDeliveredReadsTheSessionsOwnActivity(t *testing.T) {
	sent := at(-1)
	w := domain.LimitWait{LaunchID: "l", ContinuingAt: &sent}
	quiet := Session{Found: true, LaunchID: "l", LastInputAt: at(-10), LastActivityAt: at(-10)}
	if Delivered(w, quiet) {
		t.Fatal("no activity since the attempt: not delivered")
	}
	for name, s := range map[string]Session{
		"a turn started": {Found: true, LaunchID: "l", LastActivityAt: at(0)},
		"input landed":   {Found: true, LaunchID: "l", LastInputAt: at(0)},
		"a wake resumed": {Found: true, LaunchID: "l2"},
	} {
		if !Delivered(w, s) {
			t.Fatalf("%s: not delivered", name)
		}
	}
	if Delivered(domain.LimitWait{}, quiet) {
		t.Fatal("no attempt is never delivered")
	}
}

func TestHoldLetsASessionAOWokeSettle(t *testing.T) {
	woke := at(-1)
	w := domain.LimitWait{LaunchID: "l2", FailedAt: at(-60), WokenAt: &woke}
	s := Session{Found: true, Terminal: true, LaunchID: "l2", State: domain.ActivityActive, LastInputAt: at(-2), Now: testNow}
	if reason, permanent := Hold(w, s); reason == "" || permanent {
		t.Fatalf("starting after AO's wake = %q, %v; want a transient hold", reason, permanent)
	}
	s.Now = at(10)
	if _, permanent := Hold(w, s); !permanent {
		t.Fatal("still not idle long after the wake: want a permanent hold")
	}
}
