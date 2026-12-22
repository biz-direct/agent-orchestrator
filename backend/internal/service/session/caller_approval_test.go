package session

import (
	"context"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/access"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	sessionmanager "github.com/aoagents/agent-orchestrator/backend/internal/session_manager"
)

// A spawn and a new task both reach the session manager as their verified
// caller, which holds the approval mode to that caller's limit; the queued
// start's replay restores its caller in the controller.
func TestStartsReachTheSpawnAsTheirCaller(t *testing.T) {
	caller := access.Caller{Kind: access.CallerToken, ID: "tok-1", Grant: &access.Grant{Level: access.LevelOperate}}
	ctx := access.WithCaller(context.Background(), caller)
	check := func(t *testing.T, fc *fakeCommander) {
		t.Helper()
		if fc.spawnCtx == nil {
			t.Fatal("the manager was not asked to spawn")
		}
		if got := access.CallerFrom(fc.spawnCtx); got.Kind != caller.Kind || got.ID != caller.ID || got.Grant == nil {
			t.Fatalf("the manager spawned as %+v, want %+v", got, caller)
		}
	}
	t.Run("spawn", func(t *testing.T) {
		fc := &fakeCommander{spawnRecord: domain.SessionRecord{ID: "w-1", Kind: domain.KindWorker, Harness: domain.HarnessCodex}}
		svc := &Service{manager: fc, store: newFakeStore()}
		if _, _, _, err := svc.Spawn(ctx, ports.SpawnConfig{Kind: domain.KindWorker, Harness: domain.HarnessCodex, Prompt: "x",
			AgentConfig: ports.AgentConfig{Permissions: domain.PermissionModeBypassPermissions}}); err != nil {
			t.Fatal(err)
		}
		check(t, fc)
	})
	t.Run("new task", func(t *testing.T) {
		st := newFakeStore()
		st.projects["ao"] = domain.ProjectRecord{ID: "ao", Kind: domain.ProjectKindScratch}
		fc := &fakeCommander{}
		fc.spawnFunc = func(cfg ports.SpawnConfig) domain.SessionRecord {
			rec := domain.SessionRecord{ID: "w-2", ProjectID: cfg.ProjectID, Kind: cfg.Kind}
			st.sessions[rec.ID] = rec
			return rec
		}
		svc := &Service{store: st, manager: fc, runBackground: runInline}
		if _, err := svc.DelegateTask(ctx, DelegateTaskInput{ProjectID: "ao", Brief: "x", ApprovalMode: domain.PermissionModeBypassPermissions}); err != nil {
			t.Fatal(err)
		}
		check(t, fc)
		if fc.spawnedCfg.AgentConfig.Permissions != domain.PermissionModeBypassPermissions {
			t.Fatalf("the requested mode did not reach the manager: %+v", fc.spawnedCfg.AgentConfig)
		}
	})
}

// limitManager answers RemoteSpawnPermission as the session manager would for
// one caller: mode, or err.
type limitManager struct {
	*fakeCommander
	mode  domain.PermissionMode
	err   error
	asked int
}

func (m *limitManager) RemoteSpawnPermission(context.Context, ports.SpawnConfig) (domain.PermissionMode, error) {
	m.asked++
	return m.mode, m.err
}

// Work that starts sessions later without its caller is refused for a grant
// when the session would be above the grant's limit, or would have to be
// lowered to it; the desktop and calling sessions are not checked.
func TestCheckCallerSpawn(t *testing.T) {
	token := access.WithCaller(context.Background(), access.Caller{Kind: access.CallerToken, ID: "tok-1", Grant: &access.Grant{Level: access.LevelOperate}})
	for _, tc := range []struct {
		name    string
		ctx     context.Context
		mode    domain.PermissionMode
		err     error
		refused bool
		asked   int
	}{
		{name: "within the limit", ctx: token, asked: 1},
		{name: "above it", ctx: token, err: sessionmanager.ErrSpawnPermissionExceedsPolicy, refused: true, asked: 1},
		{name: "lowered to it", ctx: token, mode: domain.PermissionModeAcceptEdits, refused: true, asked: 1},
		{name: "the desktop", ctx: context.Background(), err: sessionmanager.ErrSpawnPermissionExceedsPolicy},
		{name: "a calling session, as before", ctx: access.WithCaller(context.Background(), access.Caller{Kind: access.CallerSession, ID: "orch-1"}), err: sessionmanager.ErrSpawnPermissionExceedsPolicy},
	} {
		mgr := &limitManager{fakeCommander: &fakeCommander{}, mode: tc.mode, err: tc.err}
		svc := &Service{manager: mgr, store: newFakeStore()}
		err := svc.CheckCallerSpawn(tc.ctx, ports.SpawnConfig{ProjectID: "p", Kind: domain.KindWorker})
		var apiErr *apierr.Error
		refused := errors.As(err, &apiErr) && apiErr.Code == "SPAWN_PERMISSION_EXCEEDS_POLICY"
		if refused != tc.refused || (!tc.refused && err != nil) || mgr.asked != tc.asked {
			t.Errorf("%s: err = %v, asked %d", tc.name, err, mgr.asked)
		}
	}
}
