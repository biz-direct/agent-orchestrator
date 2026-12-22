package automation

import (
	"context"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/access"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// limitedSpawner refuses, for a caller with a grant, the sessions Unreal Agent
// would start (bypass only), as the session service's check does.
type limitedSpawner struct {
	configSpawner
	checked []ports.SpawnConfig
}

func (s *limitedSpawner) CheckCallerSpawn(ctx context.Context, cfg ports.SpawnConfig) error {
	s.checked = append(s.checked, cfg)
	if access.CallerFrom(ctx).Grant != nil && cfg.Harness == domain.HarnessUnreal {
		return apierr.Invalid("SPAWN_PERMISSION_EXCEEDS_POLICY", "above auto", nil)
	}
	return nil
}

// The scheduler starts an automation's runs with no caller, so what a caller
// may start is checked when it creates, changes or runs one, on the whole
// definition: a grant cannot reach bypass through an automation.
func TestAutomationRunsAreHeldToTheCallersLimit(t *testing.T) {
	f := newRunNowFixture(t)
	spawner := &limitedSpawner{}
	f.svc.spawner = spawner
	grant := access.WithCaller(f.ctx, access.Caller{Kind: access.CallerToken, ID: "tok-1", Grant: &access.Grant{Level: access.LevelOperate}})
	enabled := true
	input := CreateInput{
		ProjectID: "p1", DisplayName: "Triage", Prompt: "Review", Kind: domain.KindWorker, Harness: domain.HarnessUnreal,
		RRule: "FREQ=HOURLY;BYMINUTE=30;BYSECOND=0", Timezone: "UTC", Enabled: &enabled,
	}
	if _, err := f.svc.Create(grant, input); apiErrorCode(err) != "SPAWN_PERMISSION_EXCEEDS_POLICY" {
		t.Fatalf("grant creating an Unreal automation: %v", err)
	}
	if last := spawner.checked[len(spawner.checked)-1]; last.ProjectID != "p1" || last.Kind != domain.KindWorker || last.Harness != domain.HarnessUnreal {
		t.Fatalf("checked %+v, want the definition's project, kind and agent", last)
	}
	auto, err := f.svc.Create(f.ctx, input)
	if err != nil {
		t.Fatalf("the desktop creating it: %v", err)
	}
	prompt := "Do something else"
	if _, err := f.svc.Update(grant, auto.ID, UpdateInput{Prompt: &prompt}); apiErrorCode(err) != "SPAWN_PERMISSION_EXCEEDS_POLICY" {
		t.Fatalf("grant changing an Unreal automation's prompt: %v", err)
	}
	if _, err := f.svc.RunNow(grant, auto.ID); apiErrorCode(err) != "SPAWN_PERMISSION_EXCEEDS_POLICY" {
		t.Fatalf("grant running an Unreal automation: %v", err)
	}
	harness := domain.HarnessClaudeCode
	if _, err := f.svc.Update(grant, auto.ID, UpdateInput{Harness: &harness, Prompt: &prompt}); err != nil {
		t.Fatalf("grant moving it to Claude Code: %v", err)
	}
	if _, err := f.svc.RunNow(grant, auto.ID); err != nil {
		t.Fatalf("grant running it then: %v", err)
	}
}
