package session

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/accountusage"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// usedUp is the refusal of a start on "work", used up, with "spare" left.
func usedUp(chosen string) *accountusage.Exhausted {
	now := time.Now()
	reading := func(used float64) *domain.AgentAccountLimits {
		resets := now.Add(30 * time.Hour)
		return &domain.AgentAccountLimits{FetchedAt: now, Windows: []domain.AgentAccountLimitWindow{{
			ID: "seven_day", Label: "Weekly", UsedPercent: used, ResetsAt: &resets, DurationMinutes: 7 * 24 * 60,
		}}}
	}
	return accountusage.Check(domain.HarnessCodex, "", "", chosen, []accountusage.Candidate{
		{ID: "work", Name: "Work", Default: true, Limits: reading(100)},
		{ID: "spare", Name: "Spare", Limits: reading(40)},
	}, now)
}

type usageCalls struct {
	checked  []string
	notified []domain.SessionID
	rebound  []string
}

func usageService(t *testing.T, err error) (*Service, *fakeCommander, *fakeStore, *usageCalls) {
	t.Helper()
	st := newFakeStore()
	st.projects["mer"] = domain.ProjectRecord{ID: "mer"}
	fc := &fakeCommander{}
	svc := NewWithDeps(Deps{Manager: fc, Store: st})
	calls := &usageCalls{}
	svc.SetAccountUsage(AccountUsageHooks{
		Check: func(_ context.Context, _ domain.AgentHarness, accountID, _ string, _ map[string]string) (*accountusage.Exhausted, error) {
			calls.checked = append(calls.checked, accountID)
			if err != nil {
				return nil, err
			}
			chosen := accountID
			if chosen == "" {
				chosen = "work"
			}
			if chosen != "work" {
				return nil, nil
			}
			return usedUp(chosen), nil
		},
		SessionAccount: func(context.Context, domain.SessionID, domain.AgentHarness) (string, error) { return "work", nil },
		Validate:       func(context.Context, domain.AgentHarness, string) error { return nil },
		Rebind: func(_ context.Context, _ domain.SessionID, _ domain.AgentHarness, accountID string) error {
			calls.rebound = append(calls.rebound, accountID)
			return nil
		},
		Notify: func(_ context.Context, rec domain.SessionRecord, _ *accountusage.Exhausted) {
			calls.notified = append(calls.notified, rec.ID)
		},
	})
	return svc, fc, st, calls
}

func spawnCfg(account string, policy domain.AccountUsagePolicy) ports.SpawnConfig {
	return ports.SpawnConfig{ProjectID: "mer", Kind: domain.KindWorker, Harness: domain.HarnessCodex, AgentAccountID: account, AccountUsage: policy}
}

// A start a person or agent asked for on a used-up account is refused before
// anything starts, with the stable code.
func TestGuardedStartOnAUsedUpAccountIsRefused(t *testing.T) {
	svc, fc, _, _ := usageService(t, nil)
	_, _, _, err := svc.Spawn(context.Background(), spawnCfg("", domain.AccountUsageGuard))
	var api *apierr.Error
	if !errors.As(err, &api) || api.Code != accountusage.Code {
		t.Fatalf("err = %v, want %s", err, accountusage.Code)
	}
	if fc.spawnCalls != 0 {
		t.Fatal("the agent started before the refusal")
	}
	// Started anyway: no check at all.
	svc, fc, _, calls := usageService(t, nil)
	if _, _, _, err := svc.Spawn(context.Background(), spawnCfg("", domain.AccountUsageAllow)); err != nil || fc.spawnCalls != 1 || len(calls.checked) != 0 {
		t.Fatalf("err=%v spawns=%d checked=%v", err, fc.spawnCalls, calls.checked)
	}
}

// A start nobody waits on (an automation) with no account named goes to the
// account with usage left; with one named, it starts there and says so.
func TestUnattendedStartsNeverGoSilentlyToAUsedUpAccount(t *testing.T) {
	svc, fc, _, calls := usageService(t, nil)
	if _, _, _, err := svc.Spawn(context.Background(), spawnCfg("", domain.AccountUsageAuto)); err != nil {
		t.Fatal(err)
	}
	if fc.spawnedCfg.AgentAccountID != "spare" || len(calls.notified) != 0 {
		t.Fatalf("account=%q notified=%v, want spare without a notification", fc.spawnedCfg.AgentAccountID, calls.notified)
	}

	svc, fc, _, calls = usageService(t, nil)
	if _, _, _, err := svc.Spawn(context.Background(), spawnCfg("work", domain.AccountUsageAuto)); err != nil {
		t.Fatal(err)
	}
	if fc.spawnedCfg.AgentAccountID != "work" || len(calls.notified) != 1 {
		t.Fatalf("account=%q notified=%v, want the pinned account and a notification", fc.spawnedCfg.AgentAccountID, calls.notified)
	}
}

// Usage that cannot be read never blocks a start.
func TestUnreadableUsageNeverBlocks(t *testing.T) {
	svc, fc, _, _ := usageService(t, errors.New("usage unavailable"))
	if _, _, _, err := svc.Spawn(context.Background(), spawnCfg("", domain.AccountUsageGuard)); err != nil || fc.spawnCalls != 1 {
		t.Fatalf("err=%v spawns=%d", err, fc.spawnCalls)
	}
}

// A guarded restore checks the session's own account; one naming another
// account moves the stopped session there first, and a running one is refused.
func TestRestoreChecksAndMovesTheAccount(t *testing.T) {
	ctx := context.Background()
	svc, _, st, calls := usageService(t, nil)
	st.sessions["mer-1"] = domain.SessionRecord{ID: "mer-1", ProjectID: "mer", Harness: domain.HarnessCodex, IsTerminated: true}
	err := svc.prepareRestoreAccount(ctx, "mer-1", RestoreSettings{AccountUsage: domain.AccountUsageGuard})
	var api *apierr.Error
	if !errors.As(err, &api) || api.Code != accountusage.Code {
		t.Fatalf("err = %v, want %s", err, accountusage.Code)
	}
	if err := svc.prepareRestoreAccount(ctx, "mer-1", RestoreSettings{AccountID: "spare", AccountUsage: domain.AccountUsageGuard}); err != nil {
		t.Fatal(err)
	}
	if len(calls.rebound) != 1 || calls.rebound[0] != "spare" {
		t.Fatalf("rebound = %v", calls.rebound)
	}
	if err := svc.prepareRestoreAccount(ctx, "mer-1", RestoreSettings{AccountUsage: domain.AccountUsageAllow}); err != nil {
		t.Fatalf("a restore started anyway was refused: %v", err)
	}

	st.sessions["mer-2"] = domain.SessionRecord{ID: "mer-2", ProjectID: "mer", Harness: domain.HarnessCodex}
	err = svc.prepareRestoreAccount(ctx, "mer-2", RestoreSettings{AccountID: "spare"})
	if !errors.As(err, &api) || api.Code != "SESSION_RESTORE_ACCOUNT_LIVE" {
		t.Fatalf("err = %v, want a running session refused", err)
	}
}

// A session the daemon restored by itself onto a used-up account raises a notification.
func TestAutoRestoreOnAUsedUpAccountNotifies(t *testing.T) {
	svc, _, _, calls := usageService(t, nil)
	svc.NotifyRestoredUsage(context.Background(), domain.SessionRecord{ID: "mer-3", ProjectID: "mer", Harness: domain.HarnessCodex})
	if len(calls.notified) != 1 || calls.notified[0] != "mer-3" {
		t.Fatalf("notified = %v", calls.notified)
	}
}
