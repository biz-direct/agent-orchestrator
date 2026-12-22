package sessionmanager

import (
	"context"
	"strings"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/access"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

var (
	desktopCaller = context.Background()
	trustedDevice = access.WithCaller(context.Background(), access.Caller{Kind: access.CallerDevice, ID: "phone-1"})
	tokenCaller   = access.WithCaller(context.Background(), access.Caller{Kind: access.CallerToken, ID: "tok-1", Grant: &access.Grant{Level: access.LevelOperate}})
)

func sessionCaller(id string) context.Context {
	return access.WithCaller(context.Background(), access.Caller{Kind: access.CallerSession, ID: id})
}

const (
	modeDefault = domain.PermissionModeDefault
	modeEdits   = domain.PermissionModeAcceptEdits
	modeAuto    = domain.PermissionModeAuto
	modeBypass  = domain.PermissionModeBypassPermissions
)

// Each caller kind, with a mode above, at and below its limit, and with none:
// a named mode above is refused with the limit's name, one at or below
// starts. A grant's left-out mode starts at the limit; a calling session's
// resolves as before (the project's, else auto). The person at the desktop
// and full-trust devices keep today's behaviour.
func TestSpawnHoldsTheModeToTheCallersLimit(t *testing.T) {
	type want struct {
		mode    domain.PermissionMode // started with
		refused string                // part of the refusal; empty: started
	}
	for _, tc := range []struct {
		name    string
		caller  context.Context
		project domain.PermissionMode // the project's worker mode
		ownMode domain.PermissionMode // the calling session orch-1's mode
		cases   map[domain.PermissionMode]want
	}{
		{name: "token, project sets none: auto", caller: tokenCaller, cases: map[domain.PermissionMode]want{
			modeBypass: {refused: "access grant"}, modeAuto: {mode: modeAuto}, modeEdits: {mode: modeEdits}, "": {mode: modeAuto},
		}},
		{name: "token, project sets accept-edits", caller: tokenCaller, project: modeEdits, cases: map[domain.PermissionMode]want{
			modeAuto: {refused: "the project's approval mode"}, modeEdits: {mode: modeEdits}, modeDefault: {mode: modeDefault}, "": {mode: modeEdits},
		}},
		{name: "session, project sets none: its own mode", caller: sessionCaller("orch-1"), ownMode: modeEdits, cases: map[domain.PermissionMode]want{
			modeAuto: {refused: "calling session orch-1"}, modeEdits: {mode: modeEdits}, modeDefault: {mode: modeDefault}, "": {mode: modeAuto},
		}},
		{name: "session in bypass, project sets none", caller: sessionCaller("orch-1"), ownMode: modeBypass, cases: map[domain.PermissionMode]want{
			modeBypass: {mode: modeBypass}, modeAuto: {mode: modeAuto}, "": {mode: modeAuto},
		}},
		{name: "session, project sets auto", caller: sessionCaller("orch-1"), project: modeAuto, ownMode: modeBypass, cases: map[domain.PermissionMode]want{
			modeBypass: {refused: "the project's approval mode"}, modeAuto: {mode: modeAuto}, modeEdits: {mode: modeEdits}, "": {mode: modeAuto},
		}},
		{name: "a session id no session has: auto", caller: sessionCaller("forged-1"), cases: map[domain.PermissionMode]want{
			modeBypass: {refused: "calling session forged-1"}, modeAuto: {mode: modeAuto}, "": {mode: modeAuto},
		}},
		{name: "the desktop: unchanged", caller: desktopCaller, cases: map[domain.PermissionMode]want{
			modeBypass: {mode: modeBypass}, modeAuto: {mode: modeAuto}, modeDefault: {mode: modeDefault}, "": {mode: modeAuto},
		}},
		{name: "a full-trust device: unchanged", caller: trustedDevice, cases: map[domain.PermissionMode]want{
			modeBypass: {mode: modeBypass}, "": {mode: modeAuto},
		}},
	} {
		for requested, w := range tc.cases {
			t.Run(tc.name+"/"+string(cmpOrNone(requested)), func(t *testing.T) {
				m, st, rt, _ := newManager()
				project := st.projects["mer"]
				project.Config.Worker.AgentConfig.Permissions = tc.project
				st.projects["mer"] = project
				st.sessions["orch-1"] = domain.SessionRecord{ID: "orch-1", ProjectID: "mer", Kind: domain.KindOrchestrator,
					Metadata: domain.SessionMetadata{Permissions: tc.ownMode}}
				cfg := ports.SpawnConfig{ProjectID: "mer", Kind: domain.KindWorker, AgentConfig: ports.AgentConfig{Permissions: requested}}

				remote, remoteErr := m.RemoteSpawnPermission(tc.caller, cfg)
				_, _, _, err := m.Spawn(tc.caller, cfg)
				if w.refused != "" {
					if !errors.Is(err, ErrSpawnPermissionExceedsPolicy) || !strings.Contains(err.Error(), w.refused) {
						t.Fatalf("spawn error = %v, want a refusal naming %q", err, w.refused)
					}
					if !errors.Is(remoteErr, ErrSpawnPermissionExceedsPolicy) {
						t.Fatalf("remote spawn error = %v, want the same refusal", remoteErr)
					}
					if rt.created != 0 {
						t.Fatal("a runtime was created above the caller's limit")
					}
					return
				}
				if err != nil || remoteErr != nil {
					t.Fatalf("spawn error = %v, remote = %v", err, remoteErr)
				}
				if got := rt.lastCfg.Env[EnvPermissionMode]; got != string(w.mode) {
					t.Fatalf("started with %q, want %q", got, w.mode)
				}
				// A server resolves a left-out mode itself, so only a changed one is sent.
				wantRemote := requested
				if requested == "" && w.mode != cmpOrAuto(tc.project) {
					wantRemote = w.mode
				}
				if remote != wantRemote {
					t.Fatalf("remote mode = %q, want %q", remote, wantRemote)
				}
			})
		}
	}
}

// A caller with a limit gains nothing by naming a parent, in this project or
// another, or by leaving it out.
func TestSpawnCallerLimitHoldsWhateverParentIsNamed(t *testing.T) {
	for _, tc := range []struct {
		name      string
		caller    context.Context
		parent    domain.SessionID
		requested domain.PermissionMode
		refused   bool
		mode      domain.PermissionMode
	}{
		{name: "token naming a bypass orchestrator, no mode", caller: tokenCaller, parent: "orch-bypass", mode: modeAuto},
		{name: "token naming a bypass orchestrator, bypass", caller: tokenCaller, parent: "orch-bypass", requested: modeBypass, refused: true},
		{name: "token naming a parent in another project, bypass", caller: tokenCaller, parent: "other-1", requested: modeBypass, refused: true},
		{name: "session naming a parent in another project, bypass", caller: sessionCaller("worker-1"), parent: "other-1", requested: modeBypass, refused: true},
		{name: "session naming no parent, bypass", caller: sessionCaller("worker-1"), requested: modeBypass, refused: true},
		{name: "the desktop naming a parent in another project, bypass", caller: desktopCaller, parent: "other-1", requested: modeBypass, mode: modeBypass},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, st, rt, _ := newManager()
			st.sessions["orch-bypass"] = domain.SessionRecord{ID: "orch-bypass", ProjectID: "mer", Kind: domain.KindOrchestrator,
				Metadata: domain.SessionMetadata{Permissions: modeBypass}}
			st.sessions["other-1"] = domain.SessionRecord{ID: "other-1", ProjectID: "elsewhere", Kind: domain.KindOrchestrator,
				Metadata: domain.SessionMetadata{Permissions: modeBypass}}
			st.sessions["worker-1"] = domain.SessionRecord{ID: "worker-1", ProjectID: "mer", Kind: domain.KindWorker,
				Metadata: domain.SessionMetadata{Permissions: modeAuto}}
			_, _, _, err := m.Spawn(tc.caller, ports.SpawnConfig{
				ProjectID: "mer", Kind: domain.KindWorker, ParentSessionID: tc.parent,
				AgentConfig: ports.AgentConfig{Permissions: tc.requested},
			})
			if tc.refused {
				if !errors.Is(err, ErrSpawnPermissionExceedsPolicy) || rt.created != 0 {
					t.Fatalf("spawn error = %v, created = %d; want a refusal", err, rt.created)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := rt.lastCfg.Env[EnvPermissionMode]; got != string(tc.mode) {
				t.Fatalf("started with %q, want %q", got, tc.mode)
			}
		})
	}
}

// The provider switch holds the mode to the same limit. For a grant it is
// judged as the target agent acts on it, and leaving the mode out keeps the
// session's own, which is checked too: Codex runs a default mode with full
// access. A calling session is checked only on a mode it names.
func TestCheckCallerApprovalMode(t *testing.T) {
	m, st, _, _ := newManager()
	st.sessions["mer-1"] = domain.SessionRecord{ID: "mer-1", ProjectID: "mer", Kind: domain.KindWorker, Harness: domain.HarnessClaudeCode,
		Metadata: domain.SessionMetadata{Permissions: modeEdits}}
	st.sessions["mer-2"] = domain.SessionRecord{ID: "mer-2", ProjectID: "mer", Kind: domain.KindWorker, Harness: domain.HarnessClaudeCode,
		Metadata: domain.SessionMetadata{Permissions: modeDefault}}
	for _, tc := range []struct {
		name    string
		caller  context.Context
		session domain.SessionID
		target  domain.AgentHarness
		mode    domain.PermissionMode
		refused bool
	}{
		{name: "token above auto", caller: tokenCaller, session: "mer-1", mode: modeBypass, refused: true},
		{name: "token at auto", caller: tokenCaller, session: "mer-1", mode: modeAuto},
		{name: "token keeping the mode", caller: tokenCaller, session: "mer-1"},
		{name: "token to Codex keeping default", caller: tokenCaller, session: "mer-2", target: domain.HarnessCodex, refused: true},
		{name: "token to Codex in default", caller: tokenCaller, session: "mer-1", target: domain.HarnessCodex, mode: modeDefault, refused: true},
		{name: "token to Codex in auto", caller: tokenCaller, session: "mer-2", target: domain.HarnessCodex, mode: modeAuto},
		{name: "a session raising itself", caller: sessionCaller("mer-1"), session: "mer-1", mode: modeAuto, refused: true},
		{name: "a session at its own mode", caller: sessionCaller("mer-1"), session: "mer-1", mode: modeEdits},
		{name: "a session moving to Codex keeping its mode", caller: sessionCaller("mer-2"), session: "mer-2", target: domain.HarnessCodex},
		{name: "the desktop", caller: desktopCaller, session: "mer-2", target: domain.HarnessCodex, mode: modeBypass},
	} {
		err := m.CheckCallerApprovalMode(tc.caller, tc.session, tc.target, tc.mode)
		if tc.refused != errors.Is(err, ErrSpawnPermissionExceedsPolicy) || (!tc.refused && err != nil) {
			t.Errorf("%s: err = %v, refused %v", tc.name, err, tc.refused)
		}
	}
}

// Codex's default mode runs with full access, so for a caller with a grant it
// counts as bypass: held to auto or below it cannot start Codex in it, and
// held below accept-edits it cannot start Codex at all. A calling session is
// compared by mode name, as before.
func TestSpawnHoldsCodexByWhatItsModeDoes(t *testing.T) {
	for _, tc := range []struct {
		name      string
		caller    context.Context
		project   domain.PermissionMode
		ownMode   domain.PermissionMode
		ownCodex  bool
		requested domain.PermissionMode
		refused   bool
		mode      domain.PermissionMode
	}{
		{name: "token, Codex in default", caller: tokenCaller, requested: modeDefault, refused: true},
		{name: "token, Codex with no mode", caller: tokenCaller, mode: modeAuto},
		{name: "token, project default, Codex with no mode", caller: tokenCaller, project: modeDefault, refused: true},
		{name: "token, project accept-edits, Codex with no mode", caller: tokenCaller, project: modeEdits, mode: modeEdits},
		{name: "a session in default, Codex with no mode: as before", caller: sessionCaller("orch-1"), ownMode: modeDefault, mode: modeAuto},
		{name: "a session in default, Codex in default: by name", caller: sessionCaller("orch-1"), ownMode: modeDefault, requested: modeDefault, mode: modeDefault},
		{name: "a Codex session in default naming bypass: by name", caller: sessionCaller("orch-1"), ownMode: modeDefault, ownCodex: true, requested: modeBypass, refused: true},
		{name: "a session, project default, Codex with no mode: as before", caller: sessionCaller("orch-1"), project: modeDefault, mode: modeDefault},
		{name: "the desktop, Codex in default", caller: desktopCaller, requested: modeDefault, mode: modeDefault},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, st, rt, _ := newManager()
			project := st.projects["mer"]
			project.Config.Worker.AgentConfig.Permissions = tc.project
			st.projects["mer"] = project
			own := domain.HarnessClaudeCode
			if tc.ownCodex {
				own = domain.HarnessCodex
			}
			st.sessions["orch-1"] = domain.SessionRecord{ID: "orch-1", ProjectID: "mer", Kind: domain.KindOrchestrator, Harness: own,
				Metadata: domain.SessionMetadata{Permissions: tc.ownMode}}
			cfg := ports.SpawnConfig{ProjectID: "mer", Kind: domain.KindWorker, Harness: domain.HarnessCodex, AgentConfig: ports.AgentConfig{Permissions: tc.requested}}
			_, remoteErr := m.RemoteSpawnPermission(tc.caller, cfg)
			_, _, _, err := m.Spawn(tc.caller, cfg)
			if tc.refused {
				if !errors.Is(err, ErrSpawnPermissionExceedsPolicy) || !errors.Is(remoteErr, ErrSpawnPermissionExceedsPolicy) || rt.created != 0 {
					t.Fatalf("spawn error = %v, remote = %v, created = %d; want refusals", err, remoteErr, rt.created)
				}
				return
			}
			if err != nil || remoteErr != nil {
				t.Fatalf("spawn error = %v, remote = %v", err, remoteErr)
			}
			if got := rt.lastCfg.Env[EnvPermissionMode]; got != string(tc.mode) {
				t.Fatalf("started with %q, want %q", got, tc.mode)
			}
		})
	}
}

// Unreal Agent runs only in bypass: below a caller's limit its default start
// is refused, not lowered.
func TestUnrealSpawnRefusedBelowTheCallersLimit(t *testing.T) {
	launcher := &recordingLauncher{}
	mgr, _, _ := newChatManager(t, launcher)
	_, _, _, err := mgr.Spawn(tokenCaller, ports.SpawnConfig{ProjectID: chatTestProject, Kind: domain.KindWorker, Harness: domain.HarnessUnreal})
	if !errors.Is(err, ErrSpawnPermissionExceedsPolicy) {
		t.Fatalf("spawn error = %v, want a refusal", err)
	}
	remote, err := mgr.RemoteSpawnPermission(tokenCaller, ports.SpawnConfig{ProjectID: chatTestProject, Kind: domain.KindWorker, Harness: domain.HarnessUnreal})
	if !errors.Is(err, ErrSpawnPermissionExceedsPolicy) {
		t.Fatalf("remote spawn = %q, %v; want a refusal", remote, err)
	}
}

func cmpOrNone(mode domain.PermissionMode) domain.PermissionMode {
	if mode == "" {
		return "omitted"
	}
	return mode
}

func cmpOrAuto(mode domain.PermissionMode) domain.PermissionMode {
	if mode == "" {
		return modeAuto
	}
	return mode
}

// With no mode named, a calling session starts exactly what the desktop does,
// which is today's behaviour: the limit returns before anything for the
// desktop. Claude Code, Codex and Unreal Agent, in a project with each mode,
// spawned by an orchestrator (ao spawn) and as a new task with no parent (ao
// task, delegate; an automation's run is this case with no caller at all).
func TestNoModeNamedStartsAsBefore(t *testing.T) {
	const refused = "refused"
	type path struct {
		name   string
		parent domain.SessionID
		// want is today's outcome by project mode: the mode started, or refused.
		want func(harness domain.AgentHarness, project domain.PermissionMode) domain.PermissionMode
	}
	unrealNeedsBypass := func(harness domain.AgentHarness, project, otherwise domain.PermissionMode) domain.PermissionMode {
		if harness != domain.HarnessUnreal {
			return otherwise
		}
		if project == "" || project == modeBypass {
			return modeBypass
		}
		return refused
	}
	paths := []path{
		{name: "new task", want: func(h domain.AgentHarness, project domain.PermissionMode) domain.PermissionMode {
			return unrealNeedsBypass(h, project, cmpOrAuto(project))
		}},
		{name: "spawned by an orchestrator in default", parent: "orch-1", want: func(h domain.AgentHarness, project domain.PermissionMode) domain.PermissionMode {
			if h == domain.HarnessUnreal {
				// The parent's ceiling is the project's mode, else its own (default).
				if project == modeBypass {
					return modeBypass
				}
				return refused
			}
			if project == "" {
				return modeDefault
			}
			return project
		}},
	}
	for _, p := range paths {
		for _, harness := range []domain.AgentHarness{domain.HarnessClaudeCode, domain.HarnessCodex, domain.HarnessUnreal} {
			for _, project := range []domain.PermissionMode{"", modeDefault, modeAuto, modeBypass} {
				name := p.name + "/" + string(harness) + "/" + string(cmpOrNone(project))
				t.Run(name, func(t *testing.T) {
					want := p.want(harness, project)
					for _, caller := range []struct {
						name string
						ctx  context.Context
					}{{"the desktop", desktopCaller}, {"the orchestrator itself", sessionCaller("orch-1")}} {
						launcher := &recordingLauncher{}
						m, st, rt := newChatManager(t, launcher)
						cfgProject := st.projects["mer"]
						cfgProject.Config.Worker.AgentConfig.Permissions = project
						st.projects["mer"] = cfgProject
						st.sessions["orch-1"] = domain.SessionRecord{ID: "orch-1", ProjectID: "mer", Kind: domain.KindOrchestrator, Harness: domain.HarnessClaudeCode,
							Metadata: domain.SessionMetadata{Permissions: modeDefault}}
						_, _, _, err := m.Spawn(caller.ctx, ports.SpawnConfig{ProjectID: "mer", Kind: domain.KindWorker, Harness: harness, ParentSessionID: p.parent})
						got := domain.PermissionMode(refused)
						switch {
						case err != nil && !errors.Is(err, ErrSpawnPermissionExceedsPolicy):
							t.Fatalf("%s: spawn: %v", caller.name, err)
						case err != nil:
						case len(launcher.started) > 0:
							got = launcher.started[0].Permissions
						default:
							got = domain.PermissionMode(rt.lastCfg.Env[EnvPermissionMode])
						}
						if got != want {
							t.Errorf("%s: started %q, want %q as before", caller.name, got, want)
						}
					}
				})
			}
		}
	}
}

// A bot session gets the same caller limit, with the bot's own mode for the
// role in place of the project's: a token is held to it, else auto; a calling
// session only on a mode it names; the desktop is unchanged.
func TestBotSpawnHoldsTheModeToTheCallersLimit(t *testing.T) {
	for _, tc := range []struct {
		name      string
		caller    func(home domain.SessionID) context.Context
		botMode   domain.PermissionMode
		requested domain.PermissionMode
		refused   bool
		mode      domain.PermissionMode
	}{
		{name: "token naming bypass", caller: func(domain.SessionID) context.Context { return tokenCaller }, requested: modeBypass, refused: true},
		{name: "token with no mode", caller: func(domain.SessionID) context.Context { return tokenCaller }, mode: modeAuto},
		{name: "token naming default", caller: func(domain.SessionID) context.Context { return tokenCaller }, requested: modeDefault, mode: modeDefault},
		{name: "token, bot set to accept-edits, no mode", caller: func(domain.SessionID) context.Context { return tokenCaller }, botMode: modeEdits, mode: modeEdits},
		{name: "token, bot set to accept-edits, auto", caller: func(domain.SessionID) context.Context { return tokenCaller }, botMode: modeEdits, requested: modeAuto, refused: true},
		{name: "token, bot set to bypass, no mode", caller: func(domain.SessionID) context.Context { return tokenCaller }, botMode: modeBypass, mode: modeBypass},
		{name: "the home session naming bypass", caller: func(home domain.SessionID) context.Context { return sessionCaller(string(home)) }, requested: modeBypass, refused: true},
		{name: "the home session with no mode", caller: func(home domain.SessionID) context.Context { return sessionCaller(string(home)) }, mode: modeAuto},
		{name: "the desktop naming bypass", caller: func(domain.SessionID) context.Context { return desktopCaller }, requested: modeBypass, mode: modeBypass},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newBotFixture(t)
			bot := f.st.bots["bot-1"]
			bot.Settings.Worker = domain.RoleOverride{Harness: domain.HarnessClaudeCode, AgentConfig: domain.AgentConfig{Permissions: tc.botMode}}
			f.st.bots["bot-1"] = bot
			home := f.spawnHome(t)
			before := len(f.chat.started)
			_, _, _, err := f.m.Spawn(tc.caller(home.ID), ports.SpawnConfig{
				Kind: domain.KindWorker, ParentSessionID: home.ID, Prompt: "Fix it",
				AgentConfig: ports.AgentConfig{Permissions: tc.requested},
			})
			if tc.refused {
				if !errors.Is(err, ErrSpawnPermissionExceedsPolicy) || len(f.chat.started) != before {
					t.Fatalf("spawn error = %v, chats started %d; want a refusal", err, len(f.chat.started)-before)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(f.chat.started) != before+1 || f.chat.started[before].Permissions != tc.mode {
				t.Fatalf("started %+v, want one chat in %q", f.chat.started[before:], tc.mode)
			}
		})
	}
}

// A workflow's stages take the worker's approval mode on their own agent,
// which may be Codex. A grant's worker that would run one, named or the
// project's default, in a mode Codex runs above the limit is refused, naming
// what it can do instead. With no workflow, or for a calling session and the
// desktop, nothing changes.
func TestWorkflowWorkerHeldToTheCallersLimit(t *testing.T) {
	workflow := &domain.PipelineSelection{Mode: domain.PipelineModeWorkflow, WorkflowID: "plan-build"}
	normal := &domain.PipelineSelection{Mode: domain.PipelineModeNormalWorker}
	for _, tc := range []struct {
		name            string
		caller          context.Context
		project         domain.PermissionMode // the project's worker mode
		projectWorkflow bool                  // the project's default runs a workflow
		pipeline        *domain.PipelineSelection
		requested       domain.PermissionMode
		terminal        bool
		noRecord        bool // a start that records no pipeline: a fork, an automation
		refused         bool
		mode            domain.PermissionMode
	}{
		{name: "token, named workflow, project default", caller: tokenCaller, project: modeDefault, pipeline: workflow, refused: true},
		{name: "token, the project's default workflow, project default", caller: tokenCaller, project: modeDefault, projectWorkflow: true, refused: true},
		{name: "token, named workflow, default named", caller: tokenCaller, pipeline: workflow, requested: modeDefault, refused: true},
		{name: "token, no workflow asked for over the project's", caller: tokenCaller, project: modeDefault, projectWorkflow: true, pipeline: normal, mode: modeDefault},
		{name: "token, no workflow", caller: tokenCaller, project: modeDefault, mode: modeDefault},
		{name: "token, named workflow, project accept-edits", caller: tokenCaller, project: modeEdits, pipeline: workflow, mode: modeEdits},
		{name: "token, named workflow, no mode", caller: tokenCaller, pipeline: workflow, mode: modeAuto},
		{name: "token, project bypass, workflow in default", caller: tokenCaller, project: modeBypass, pipeline: workflow, requested: modeDefault, mode: modeDefault},
		{name: "token, terminal worker, workflow, project default", caller: tokenCaller, project: modeDefault, pipeline: workflow, terminal: true, mode: modeDefault},
		{name: "token, a fork or automation run in a project with a default workflow", caller: tokenCaller, project: modeDefault, projectWorkflow: true, noRecord: true, mode: modeDefault},
		{name: "a session, named workflow, project default", caller: sessionCaller("orch-1"), project: modeDefault, pipeline: workflow, mode: modeDefault},
		{name: "the desktop, the project's default workflow in default", caller: desktopCaller, project: modeDefault, projectWorkflow: true, requested: modeDefault, mode: modeDefault},
	} {
		t.Run(tc.name, func(t *testing.T) {
			chat := &recordingLauncher{}
			m, st, rt := newChatManager(t, chat)
			project := st.projects["mer"]
			project.Config.Worker.AgentConfig.Permissions = tc.project
			if tc.projectWorkflow {
				project.Config.DefaultPipeline = &domain.PipelineSelection{Mode: domain.PipelineModeWorkflow, WorkflowID: "plan-build"}
			}
			st.projects["mer"] = project
			st.sessions["orch-1"] = domain.SessionRecord{ID: "orch-1", ProjectID: "mer", Kind: domain.KindOrchestrator,
				Metadata: domain.SessionMetadata{Permissions: modeAuto}}
			mode := domain.SessionModeChat
			if tc.terminal {
				mode = domain.SessionModeTUI
			}
			_, _, _, err := m.Spawn(tc.caller, ports.SpawnConfig{ProjectID: "mer", Kind: domain.KindWorker, Harness: domain.HarnessClaudeCode,
				RequestedMode: mode, RecordsPipeline: !tc.noRecord, Pipeline: tc.pipeline, AgentConfig: ports.AgentConfig{Permissions: tc.requested}})
			if tc.refused {
				if !errors.Is(err, ErrSpawnPermissionExceedsPolicy) || !strings.Contains(err.Error(), "no workflow") ||
					len(chat.started) != 0 || rt.created != 0 {
					t.Fatalf("spawn error = %v, chats %d, runtimes %d; want a refusal saying what to do", err, len(chat.started), rt.created)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			got := rt.lastCfg.Env[EnvPermissionMode]
			if !tc.terminal {
				if len(chat.started) != 1 {
					t.Fatalf("chats started = %d, want 1", len(chat.started))
				}
				got = string(chat.started[0].Permissions)
			}
			if got != string(tc.mode) {
				t.Fatalf("started in %q, want %q", got, tc.mode)
			}
		})
	}
}
