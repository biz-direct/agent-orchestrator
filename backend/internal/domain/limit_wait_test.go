package domain

import (
	"testing"
	"time"
)

func TestLimitWaitViewShowsOnlyWhatIsCurrent(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	reset, resume := now.Add(time.Hour), now.Add(61*time.Minute)
	rec := SessionRecord{ID: "s", Activity: Activity{State: ActivityIdle}, Metadata: SessionMetadata{RuntimeLaunchID: "l", LatestUserPromptAt: now.Add(-time.Hour)}}
	waiting := LimitWait{SessionID: "s", LaunchID: "l", Phase: LimitWaitWaiting, ResetsAt: &reset, ResumeAt: &resume, Automatic: true, UpdatedAt: now}
	if v := waiting.View(rec); v == nil || v.Phase != LimitWaitWaiting || !v.Automatic || v.ResumeAt == nil || !v.ResetsAt.Equal(reset) {
		t.Fatalf("waiting = %+v", v)
	}
	manual := waiting
	manual.Automatic = false
	if v := manual.View(rec); v == nil || v.Automatic || v.ResumeAt != nil || v.ResetsAt == nil {
		t.Fatalf("handoff off = %+v, want the reset without a resume time", v)
	}
	stopped := waiting
	stopped.Phase, stopped.StopReason = LimitWaitStopped, "the worker had reported done"
	if v := stopped.View(rec); v == nil || v.Automatic || v.StopReason == "" {
		t.Fatalf("stopped = %+v", v)
	}
	later := rec
	later.Metadata.LatestUserPromptAt = now.Add(time.Minute)
	if v := stopped.View(later); v != nil {
		t.Fatalf("stopped after new input = %+v, want nothing", v)
	}
	restarted := rec
	restarted.Metadata.RuntimeLaunchID = "l2"
	if v := stopped.View(restarted); v != nil {
		t.Fatalf("stopped after a restart = %+v, want nothing", v)
	}
	continued := waiting
	continued.Phase = LimitWaitContinued
	if v := continued.View(rec); v != nil {
		t.Fatalf("continued = %+v, want nothing", v)
	}
	ended := rec
	ended.IsTerminated = true
	if v := waiting.View(ended); v != nil {
		t.Fatalf("terminated = %+v, want nothing", v)
	}
}
