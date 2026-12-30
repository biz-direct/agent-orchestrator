package session

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/access"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/smartrouting"
)

func TestConcurrentWorkerRoutesSeeEarlierBindings(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, ".ao")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "routing.yaml"), []byte("version: 1\ncategories: [{id: general, choices: [{harness: codex, model: sol}]}]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	project := domain.ProjectRecord{ID: "mer", Path: root, Config: domain.ProjectConfig{SmartRouting: &domain.SmartRoutingConfig{Mode: domain.SmartRoutingOn}}}
	svc := &Service{}
	var mu sync.Mutex
	live := map[string]int{}
	svc.SetRoutePreview(func(ctx context.Context, project domain.ProjectRecord, input smartrouting.PreviewInput) (domain.RoutePreviewResult, error) {
		return smartrouting.Preview(ctx, project.Path, input, smartrouting.PreviewSources{
			Catalog: func(context.Context, domain.AgentHarness) (ports.AgentModelCatalog, bool, error) {
				return ports.AgentModelCatalog{AgentID: "codex", Models: []ports.AgentModelInfo{{ID: "sol"}}}, true, nil
			},
			Accounts: func(context.Context, domain.AgentHarness) ([]smartrouting.RoutingAccount, string, error) {
				mu.Lock()
				defer mu.Unlock()
				return []smartrouting.RoutingAccount{{ID: "a", LiveWorkers: live["a"]}, {ID: "b", LiveWorkers: live["b"]}}, "", nil
			},
		})
	})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	var spawns sync.WaitGroup
	defer func() { cancel(); spawns.Wait() }()
	start := make(chan struct{})
	const count = 8
	type pendingBinding struct {
		account string
		record  chan struct{}
		err     error
	}
	selected := make(chan pendingBinding, count)
	for range count {
		spawns.Go(func() {
			<-start
			cfg := ports.SpawnConfig{ProjectID: "mer", Kind: domain.KindWorker, WorkerRouting: &ports.WorkerRoutingInput{}}
			release, err := svc.prepareWorkerRouting(ctx, project, &cfg)
			if err != nil {
				selected <- pendingBinding{err: err}
				return
			}
			defer release()
			record := make(chan struct{})
			selected <- pendingBinding{account: cfg.AgentAccountID, record: record}
			select {
			case <-ctx.Done():
				return
			case <-record:
			}
			mu.Lock()
			live[cfg.AgentAccountID]++
			mu.Unlock()
			cfg.OnRouteRecorded()
			<-ctx.Done()
		})
	}
	close(start)
	for i := range count {
		select {
		case choice := <-selected:
			want := []string{"a", "b"}[i%2]
			if choice.err != nil || choice.account != want {
				t.Fatalf("start %d = %q (%v), want %q", i, choice.account, choice.err, want)
			}
			close(choice.record)
		case <-ctx.Done():
			t.Fatal("a recorded worker did not release routing admission", ctx.Err())
		}
	}
}

func TestWorkerRoutingChecksCallerAndParent(t *testing.T) {
	store := newFakeStore()
	for _, rec := range []domain.SessionRecord{
		{ID: "orchestrator", Kind: domain.KindOrchestrator, ProjectID: "mer"},
		{ID: "worker", Kind: domain.KindWorker, ProjectID: "mer"},
		{ID: "terminated", Kind: domain.KindOrchestrator, ProjectID: "mer", IsTerminated: true},
		{ID: "other-project", Kind: domain.KindOrchestrator, ProjectID: "other"},
	} {
		store.sessions[rec.ID] = rec
	}
	svc := &Service{store: store}
	svc.SetRoutePreview(func(context.Context, domain.ProjectRecord, smartrouting.PreviewInput) (domain.RoutePreviewResult, error) {
		return domain.RoutePreviewResult{Reason: "approved_choice", Candidate: &domain.RoutePreviewCandidate{Harness: domain.HarnessClaudeCode, Model: "opus"}}, nil
	})
	project := domain.ProjectRecord{ID: "mer", Config: domain.ProjectConfig{SmartRouting: &domain.SmartRoutingConfig{Mode: domain.SmartRoutingOn}}}
	project.Config.Worker.Harness = domain.HarnessCodex
	for _, tc := range []struct {
		name, caller string
		parent       domain.SessionID
		routes       bool
	}{
		{"direct user", "", "", true},
		{"same-project orchestrator parent", "", "orchestrator", true},
		{"same-project orchestrator caller", "orchestrator", "", true},
		{"worker caller cannot borrow orchestrator parent", "worker", "orchestrator", false},
		{"worker parent", "", "worker", false},
		{"terminated orchestrator caller", "terminated", "", false},
		{"cross-project orchestrator caller", "other-project", "", false},
		{"unknown parent", "", "missing", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			if tc.caller != "" {
				ctx = access.WithCaller(ctx, access.Caller{Kind: access.CallerSession, ID: tc.caller})
			}
			cfg := ports.SpawnConfig{ProjectID: "mer", Kind: domain.KindWorker, ParentSessionID: tc.parent, WorkerRouting: &ports.WorkerRoutingInput{}}
			err := svc.routeNewWorker(ctx, project, &cfg)
			wantHarness := domain.HarnessCodex
			if tc.routes {
				wantHarness = domain.HarnessClaudeCode
			}
			if err != nil || (cfg.RoutingDecision != nil) != tc.routes || autoSpawnHarness(cfg, project) != wantHarness {
				t.Fatalf("routing = %+v, harness = %q, error = %v; want routing=%t and %s",
					cfg.RoutingDecision, autoSpawnHarness(cfg, project), err, tc.routes, wantHarness)
			}
		})
	}
}

func TestWorkerRoutingKeepsExplicitStartSettings(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".ao"), 0o700); err != nil {
		t.Fatal(err)
	}
	policy := "version: 1\ncategories: [{id: general, choices: [{harness: claude-code, model: opus}]}]\n"
	if err := os.WriteFile(filepath.Join(root, ".ao", "routing.yaml"), []byte(policy), 0o600); err != nil {
		t.Fatal(err)
	}
	project := domain.ProjectRecord{ID: "mer", Path: root, Config: domain.ProjectConfig{SmartRouting: &domain.SmartRoutingConfig{Mode: domain.SmartRoutingOn}}}
	project.Config.Worker.Harness = domain.HarnessCodex
	svc := &Service{}
	svc.SetRoutePreview(func(ctx context.Context, project domain.ProjectRecord, in smartrouting.PreviewInput) (domain.RoutePreviewResult, error) {
		return smartrouting.Preview(ctx, project.Path, in, smartrouting.PreviewSources{
			Catalog: func(context.Context, domain.AgentHarness) (ports.AgentModelCatalog, bool, error) {
				return ports.AgentModelCatalog{AgentID: "claude-code", Models: []ports.AgentModelInfo{{ID: "opus"}}}, true, nil
			},
		})
	})
	for _, tc := range []struct {
		name, compact, reason string
		fast                  bool
		harness               domain.AgentHarness
	}{
		{"without a pin", "", "balanced_choice", false, domain.HarnessClaudeCode},
		{"fast mode", "", "manual_override", true, domain.HarnessCodex},
		{"auto-compact off", "off", "manual_override", false, domain.HarnessCodex},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := ports.SpawnConfig{ProjectID: "mer", Kind: domain.KindWorker, FastMode: tc.fast, AutoCompactWindow: tc.compact, WorkerRouting: &ports.WorkerRoutingInput{}}
			err := svc.routeNewWorker(t.Context(), project, &cfg)
			if err != nil || cfg.RoutingDecision == nil || cfg.RoutingDecision.Reason != tc.reason ||
				autoSpawnHarness(cfg, project) != tc.harness || cfg.FastMode != tc.fast || cfg.AutoCompactWindow != tc.compact {
				t.Fatalf("routing = %+v, config = %+v, err = %v", cfg.RoutingDecision, cfg, err)
			}
		})
	}
}

func TestWorkerRoutingExplainsUnreadablePolicy(t *testing.T) {
	const failure = "routing.yaml line 3: unknown field"
	for _, mode := range []domain.SmartRoutingMode{domain.SmartRoutingPreview, domain.SmartRoutingOn} {
		t.Run(string(mode), func(t *testing.T) {
			var logs bytes.Buffer
			svc := &Service{logger: slog.New(slog.NewTextHandler(&logs, nil))}
			svc.SetRoutePreview(func(context.Context, domain.ProjectRecord, smartrouting.PreviewInput) (domain.RoutePreviewResult, error) {
				return domain.RoutePreviewResult{}, apierr.Invalid("ROUTING_POLICY_UNREADABLE", failure, nil)
			})
			project := domain.ProjectRecord{ID: "mer", Config: domain.ProjectConfig{SmartRouting: &domain.SmartRoutingConfig{Mode: mode}}}
			cfg := ports.SpawnConfig{ProjectID: "mer", Kind: domain.KindWorker, WorkerRouting: &ports.WorkerRoutingInput{}}
			err := svc.routeNewWorker(t.Context(), project, &cfg)
			if mode == domain.SmartRoutingOn && spawnCode(err) != "ROUTING_MANUAL_CHOICE_REQUIRED" || mode == domain.SmartRoutingPreview && err != nil {
				t.Fatalf("mode %s: err = %v", mode, err)
			}
			if mode == domain.SmartRoutingOn && !strings.Contains(err.Error(), failure) {
				t.Fatalf("manual-choice error hid the policy cause: %v", err)
			}
			if cfg.RoutingDecision == nil || cfg.RoutingDecision.Reason != "no_eligible_choice" ||
				!strings.Contains(cfg.RoutingDecision.Detail, failure) || !strings.Contains(logs.String(), failure) || cfg.Harness != "" {
				t.Fatalf("decision = %+v, logs = %q, harness = %s", cfg.RoutingDecision, logs.String(), cfg.Harness)
			}
		})
	}
}

func TestWorkerRoutingDoesNotGrantUnrealBypass(t *testing.T) {
	project := domain.ProjectRecord{ID: "mer", Config: domain.ProjectConfig{SmartRouting: &domain.SmartRoutingConfig{Mode: domain.SmartRoutingOn}}}
	svc := &Service{}
	svc.SetRoutePreview(func(context.Context, domain.ProjectRecord, smartrouting.PreviewInput) (domain.RoutePreviewResult, error) {
		return domain.RoutePreviewResult{Candidate: &domain.RoutePreviewCandidate{Harness: domain.HarnessUnreal, Model: "unreal"}}, nil
	})
	cfg := ports.SpawnConfig{ProjectID: "mer", Kind: domain.KindWorker, WorkerRouting: &ports.WorkerRoutingInput{}}
	if err := svc.routeNewWorker(t.Context(), project, &cfg); spawnCode(err) != "ROUTING_MANUAL_CHOICE_REQUIRED" || cfg.AgentConfig.Permissions != "" || cfg.Harness != "" {
		t.Fatalf("err = %v, config = %+v", err, cfg)
	}
}

func TestRoutingLogFollowsWorkerModeAndDoesNotWaitForInsert(t *testing.T) {
	for _, tc := range []struct {
		name, category, suggestion, categorySource string
		mode                                       domain.SmartRoutingMode
		pinned, invalidPolicy                      bool
	}{
		{name: "on", mode: domain.SmartRoutingOn, category: "general", categorySource: "explicit"},
		{name: "preview", mode: domain.SmartRoutingPreview, suggestion: "general", categorySource: "classified"},
		{name: "pin", mode: domain.SmartRoutingOn, pinned: true, categorySource: "default"},
		{name: "pin with invalid policy", mode: domain.SmartRoutingOn, pinned: true, invalidPolicy: true, categorySource: "default"},
		{name: "preview with pin", mode: domain.SmartRoutingPreview, pinned: true, categorySource: "default"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, st, commander, _ := newBreakerService(t)
			project := st.projects["mer"]
			project.Config.Worker.Harness = domain.HarnessCodex
			project.Config.SmartRouting = &domain.SmartRoutingConfig{Mode: tc.mode}
			st.projects[project.ID] = project

			now := svc.now()
			root := t.TempDir()
			if err := os.Mkdir(filepath.Join(root, ".ao"), 0o700); err != nil {
				t.Fatal(err)
			}
			policy := "version: 1\ncategories: [{id: general, choices: [{harness: claude-code, model: opus}]}]\n"
			if tc.invalidPolicy {
				policy = "version: ["
			}
			if err := os.WriteFile(filepath.Join(root, ".ao", "routing.yaml"), []byte(policy), 0o600); err != nil {
				t.Fatal(err)
			}
			reset := now.Add(time.Hour)
			svc.SetRoutePreview(func(ctx context.Context, _ domain.ProjectRecord, in smartrouting.PreviewInput) (domain.RoutePreviewResult, error) {
				if tc.pinned && in.VerifyLaunchAccount {
					t.Error("the log-only preview must not verify the launch account")
				}
				return smartrouting.Preview(ctx, root, in, smartrouting.PreviewSources{
					Now: now,
					Catalog: func(context.Context, domain.AgentHarness) (ports.AgentModelCatalog, bool, error) {
						return ports.AgentModelCatalog{AgentID: "claude-code", Models: []ports.AgentModelInfo{{ID: "opus"}}}, true, nil
					},
					Accounts: func(context.Context, domain.AgentHarness) ([]smartrouting.RoutingAccount, string, error) {
						return []smartrouting.RoutingAccount{{ID: "a", Limits: &domain.AgentAccountLimits{FetchedAt: now, Windows: []domain.AgentAccountLimitWindow{
							{ID: "5h", UsedPercent: 37, ResetsAt: &reset},
							{ID: "weekly", UsedPercent: 52, ResetsAt: &reset},
						}}}}, "", nil
					},
				})
			})
			recorded := make(chan domain.RoutingLogRecord, 1)
			insertRelease := make(chan struct{})
			defer close(insertRelease)
			svc.SetRoutingLog(smartrouting.NewLogSink(t.Context(), func(ctx context.Context, row domain.RoutingLogRecord) error {
				recorded <- row
				select {
				case <-ctx.Done():
				case <-insertRelease:
				}
				return fmt.Errorf("database unavailable")
			}, slog.New(slog.NewTextHandler(io.Discard, nil))))
			commander.spawnFunc = func(cfg ports.SpawnConfig) domain.SessionRecord {
				harness := cfg.Harness
				if harness == "" {
					harness = project.Config.Worker.Harness
				}
				rec := domain.SessionRecord{ID: "mer-9", Kind: domain.KindWorker, ProjectID: "mer", Harness: harness}
				cfg.OnRoutingPrompt(rec, domain.RoutingLogChoice{
					RoutePreviewCandidate: domain.RoutePreviewCandidate{Harness: harness, Model: cfg.AgentConfig.Model, AccountID: cfg.AgentAccountID},
					Effort:                cfg.AgentConfig.Effort,
				}, "raw worker brief\n")
				return rec
			}
			cfg := manualStart
			cfg.DisplayName, cfg.IssueID = "Audit routing", "235"
			cfg.WorkerRouting = &ports.WorkerRoutingInput{Source: "ui", Category: tc.category, SuggestedCategory: tc.suggestion}
			wantSource := "ui"
			var wantPins []string
			if tc.pinned {
				const parent = "mer-orchestrator-1"
				st.sessions[parent] = domain.SessionRecord{ID: parent, Kind: domain.KindOrchestrator, ProjectID: "mer"}
				cfg.ParentSessionID = parent
				cfg.Harness = domain.HarnessCodex
				cfg.WorkerRouting.DefaultHarness = cfg.Harness
				cfg.AgentConfig.Model = "manual-model"
				wantPins = []string{"model"}
				if tc.mode == domain.SmartRoutingPreview {
					cfg.WorkerRouting.DefaultHarness = ""
					cfg.AgentConfig.Effort = "high"
					cfg.AgentAccountID = "manual-account"
					wantPins = []string{"harness", "model", "effort", "account"}
				}
				wantSource = "orchestrator"
			}
			sess, _, _, err := svc.Spawn(t.Context(), cfg)
			if err != nil || sess.ID != "mer-9" {
				t.Fatalf("spawn = %q (%v)", sess.ID, err)
			}
			select {
			case row := <-recorded:
				if row.Mode != tc.mode || row.Source != wantSource || row.OrchestratorSessionID != cfg.ParentSessionID || row.CategorySource != tc.categorySource || row.SessionID != sess.ID ||
					row.TaskName != cfg.DisplayName || row.IssueID != "235" || row.Prompt == nil || *row.Prompt != "raw worker brief\n" {
					t.Fatalf("decision = %+v", row)
				}
				if tc.pinned {
					if row.Reason != "manual_override" || !strings.Contains(row.Detail, "Routing skipped (manual pin)") ||
						!slices.Equal(row.Pins, wantPins) || row.Launch.Harness != domain.HarnessCodex ||
						row.Launch.Model != cfg.AgentConfig.Model || row.Launch.AccountID != cfg.AgentAccountID || row.Launch.Effort != cfg.AgentConfig.Effort {
						t.Fatalf("manual decision = %+v", row)
					}
					if tc.invalidPolicy {
						if row.Chosen != nil || len(row.Candidates) != 0 || !strings.Contains(row.Detail, "Could not evaluate the unpinned preview.") {
							t.Fatalf("manual decision omitted the preview failure: %+v", row)
						}
					} else if row.Chosen == nil || row.Chosen.Model != "opus" || row.Chosen.AccountID != "a" ||
						len(row.Candidates) != 1 || !strings.Contains(row.Detail, "Without pins:") {
						t.Fatalf("manual decision omitted the unpinned preview: %+v", row)
					}
				} else {
					wantLaunch := domain.HarnessClaudeCode
					if tc.mode == domain.SmartRoutingPreview {
						wantLaunch = domain.HarnessCodex
					}
					if row.Chosen == nil || row.Chosen.AccountID != "a" || row.Launch.Harness != wantLaunch ||
						row.Selection != "balanced" || len(row.Candidates) != 1 || len(row.Candidates[0].Windows) != 2 ||
						row.Candidates[0].Weight == nil || row.Candidates[0].Windows[1].Freshness != "fresh" {
						t.Fatalf("routed decision = %+v", row)
					}
				}
			case <-time.After(3 * time.Second):
				t.Fatal("routing decision was never queued")
			}
		})
	}
}

func TestWorkerRoutingRefusalSaysWhyAndWhereThereIsRoom(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	firstReset, laterReset := now.Add(time.Hour), now.Add(48*time.Hour)
	exhausted := func(reset time.Time) *domain.AgentAccountLimits {
		return &domain.AgentAccountLimits{FetchedAt: now, Windows: []domain.AgentAccountLimitWindow{{UsedPercent: 100, ResetsAt: &reset, DurationMinutes: 300}}}
	}
	roomy := now.Add(5 * time.Hour)
	accounts := map[domain.AgentHarness][]smartrouting.RoutingAccount{
		domain.HarnessCodex: {
			{ID: "codex-1", Name: "Codex Team B", Limits: exhausted(firstReset)},
			{ID: "codex-2", Name: "Codex Pro", Limits: exhausted(laterReset)},
		},
		domain.HarnessClaudeCode: {{ID: "claude-1", Name: "Claude Pro", Limits: &domain.AgentAccountLimits{
			FetchedAt: now, Windows: []domain.AgentAccountLimitWindow{{UsedPercent: 40, ResetsAt: &roomy, DurationMinutes: 300}},
		}}},
	}
	sources := smartrouting.PreviewSources{
		Now: now,
		Catalog: func(_ context.Context, h domain.AgentHarness) (ports.AgentModelCatalog, bool, error) {
			model := map[domain.AgentHarness]string{domain.HarnessCodex: "sol", domain.HarnessClaudeCode: "opus"}[h]
			return ports.AgentModelCatalog{AgentID: string(h), Models: []ports.AgentModelInfo{{ID: model}}}, true, nil
		},
		Accounts: func(_ context.Context, h domain.AgentHarness) ([]smartrouting.RoutingAccount, string, error) {
			return accounts[h], "", nil
		},
	}
	for _, tc := range []struct {
		name, policy, category string
		want                   []string
	}{
		{
			name:     "fast has no choices",
			policy:   "version: 1\ncategories: [{id: general, choices: [{harness: claude-code, model: opus}]}]\n",
			category: "fast",
			want:     []string{"fast category has no approved choices", "never switches a category", "--category general"},
		},
		{
			name: "every account is used up",
			policy: "version: 1\ncategories: [{id: general, choices: [{harness: codex, model: sol}]}," +
				" {id: docs, description: Docs, choices: [{harness: claude-code, model: opus}]}]\n",
			category: "general",
			want: []string{"No approved choice in the general category", "Codex Team B (session (5h) window)", "Codex Pro",
				"room again at " + firstReset.Local().Format("Mon Jan 2 15:04 MST"), "--category docs"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			if err := os.Mkdir(filepath.Join(root, ".ao"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, ".ao", "routing.yaml"), []byte(tc.policy), 0o600); err != nil {
				t.Fatal(err)
			}
			project := domain.ProjectRecord{ID: "mer", Path: root, Config: domain.ProjectConfig{SmartRouting: &domain.SmartRoutingConfig{Mode: domain.SmartRoutingOn}}}
			svc := &Service{}
			svc.SetRoutePreview(func(ctx context.Context, project domain.ProjectRecord, in smartrouting.PreviewInput) (domain.RoutePreviewResult, error) {
				return smartrouting.Preview(ctx, project.Path, in, sources)
			})
			cfg := ports.SpawnConfig{ProjectID: "mer", Kind: domain.KindWorker, WorkerRouting: &ports.WorkerRoutingInput{Category: tc.category}}
			err := svc.routeNewWorker(t.Context(), project, &cfg)
			if spawnCode(err) != "ROUTING_MANUAL_CHOICE_REQUIRED" || cfg.Harness != "" || cfg.AgentAccountID != "" {
				t.Fatalf("err = %v, config = %+v: the start must be refused, not switched", err, cfg)
			}
			for _, want := range tc.want {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("refusal %q does not say %q", err.Error(), want)
				}
			}
		})
	}
}

// A worker started on a server is routed with the server's sources, with the
// same exceptions as one here, and its log row names the server.
func TestRouteOnServerUsesTheServersSourcesAndKeepsExceptions(t *testing.T) {
	for _, tc := range []struct {
		name    string
		mode    domain.SmartRoutingMode
		cfg     ports.SpawnConfig
		reason  string
		applied bool
	}{
		{name: "on", mode: domain.SmartRoutingOn, reason: "approved_choice", applied: true},
		{name: "preview", mode: domain.SmartRoutingPreview, reason: "approved_choice"},
		{name: "pinned", mode: domain.SmartRoutingOn, cfg: ports.SpawnConfig{AgentConfig: ports.AgentConfig{Model: "opus"}}, reason: "manual_override"},
		{name: "off", mode: domain.SmartRoutingOff},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := newFakeStore()
			store.projects["mer"] = domain.ProjectRecord{ID: "mer", Config: domain.ProjectConfig{SmartRouting: &domain.SmartRoutingConfig{Mode: tc.mode}}}
			rows := make(chan domain.RoutingLogRecord, 1)
			svc := &Service{store: store}
			svc.SetRoutingLog(func(row domain.RoutingLogRecord) { rows <- row })
			var gotSources *smartrouting.PreviewSources
			svc.SetServerRoutePreview(func(_ context.Context, _ domain.ProjectRecord, in smartrouting.PreviewInput, sources *smartrouting.PreviewSources) (domain.RoutePreviewResult, error) {
				gotSources = sources
				return domain.RoutePreviewResult{Reason: "approved_choice", Candidate: &domain.RoutePreviewCandidate{Harness: domain.HarnessCodex, Model: "sol", AccountID: "server-acct"}}, nil
			})
			cfg := tc.cfg
			cfg.ProjectID, cfg.Kind, cfg.WorkerRouting = "mer", domain.KindWorker, &ports.WorkerRoutingInput{Category: "general"}
			route, err := svc.RouteOnServer(t.Context(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			if tc.mode == domain.SmartRoutingOff {
				if route.Route != nil {
					t.Fatal("Off must not route a server worker")
				}
				return
			}
			marker := time.Unix(42, 0)
			decision, err := route.Route(t.Context(), "vm", smartrouting.PreviewSources{Now: marker})
			if err != nil || decision == nil || decision.Reason != tc.reason || decision.Applied != tc.applied {
				t.Fatalf("decision = %+v, err = %v; want %s applied=%t", decision, err, tc.reason, tc.applied)
			}
			if tc.reason == "approved_choice" && (gotSources == nil || !gotSources.Now.Equal(marker)) {
				t.Fatal("the route did not use the server's sources")
			}
			route.Record(domain.SessionRecord{ID: "vm-1", DisplayName: "Task"}, domain.RoutingLogChoice{}, "brief")
			select {
			case row := <-rows:
				if row.WorkerHost != "vm" || row.Mode != tc.mode || row.Reason != tc.reason || row.SessionID != "vm-1" {
					t.Fatalf("log row = %+v", row)
				}
			default:
				t.Fatal("no log row")
			}
		})
	}
}
