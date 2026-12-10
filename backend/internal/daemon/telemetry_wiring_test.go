package daemon

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	telemetryadapter "github.com/aoagents/agent-orchestrator/backend/internal/adapters/telemetry"
	"github.com/aoagents/agent-orchestrator/backend/internal/config"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/sqlitetest"
)

func TestNewTelemetrySink_DefaultsToNoopWhenDisabled(t *testing.T) {
	sink, _, active := newTelemetrySink(config.Config{}, nil, slog.Default())
	if active {
		t.Fatal("remote export active while events disabled")
	}
	if _, ok := sink.(telemetryadapter.NoopSink); !ok {
		t.Fatalf("sink type = %T, want telemetry.NoopSink", sink)
	}
}

func TestNewTelemetrySink_MetricsOnlyDoesNotEnableEvents(t *testing.T) {
	sink, _, active := newTelemetrySink(config.Config{Telemetry: config.TelemetryConfig{Metrics: true}}, nil, slog.Default())
	if active {
		t.Fatal("remote export active with metrics only")
	}
	if _, ok := sink.(telemetryadapter.NoopSink); !ok {
		t.Fatalf("sink type = %T, want telemetry.NoopSink when only metrics are enabled", sink)
	}
}

func TestNewTelemetrySink_UsesLocalSQLiteWhenEnabled(t *testing.T) {
	dataDir := t.TempDir()
	store, err := sqlitetest.Open(dataDir)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	sink, _, active := newTelemetrySink(config.Config{Telemetry: config.TelemetryConfig{Events: true}, DataDir: dataDir}, store, slog.Default())
	if active {
		t.Fatal("remote export active with local sink")
	}
	local, ok := sink.(*telemetryadapter.LocalSQLiteSink)
	if !ok {
		t.Fatalf("sink type = %T, want *telemetry.LocalSQLiteSink", sink)
	}
	t.Cleanup(func() { _ = local.Close(t.Context()) })
}

func TestNewTelemetrySink_MissingRemoteCredentialsDisablesRemoteUsage(t *testing.T) {
	dataDir := t.TempDir()
	store, err := sqlitetest.Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	cfg := config.Config{DataDir: dataDir,
		Telemetry: config.TelemetryConfig{Events: true, Remote: config.TelemetryRemotePostHog}}
	sink, identity, active := newTelemetrySink(cfg, store, slog.Default())
	if active || identity == nil {
		t.Fatalf("active = %v, identity = %T, want inactive local sink with identity", active, identity)
	}
	if _, ok := sink.(*telemetryadapter.LocalSQLiteSink); !ok {
		t.Fatalf("sink type = %T, want local sink", sink)
	}
	t.Cleanup(func() { _ = sink.Close(t.Context()) })
	configureUsageRecording(cfg, store, identity)
	now := time.Now().UTC()
	if err := store.UpsertProject(t.Context(), domain.ProjectRecord{ID: "project", Path: dataDir, RegisteredAt: now}); err != nil {
		t.Fatal(err)
	}
	session, err := store.CreateSession(t.Context(), domain.SessionRecord{ProjectID: "project", Kind: domain.KindWorker,
		Harness: domain.HarnessClaudeCode, Activity: domain.Activity{State: domain.ActivityActive, LastActivityAt: now},
		CreatedAt: now, UpdatedAt: now})
	if err != nil {
		t.Fatal(err)
	}
	conversation, err := store.CreateConversation(t.Context(), "conversation", domain.ConversationScopeSession, "project", session.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	if created, err := store.AppendUserMessage(t.Context(), conversation.ID, session.ID, "generation",
		domain.ConversationMessage{ID: "message", Text: "private", Origin: domain.MessageOriginHuman}, "turn", now); err != nil || !created {
		t.Fatalf("message created = %v, err = %v", created, err)
	}
	batches, err := store.DrainUsageMessages(t.Context(), 10, false, identity.Snapshot().InstallID)
	if err != nil || len(batches) != 1 || batches[0].Count != 1 {
		t.Fatalf("pending usage with unavailable remote = %+v, err = %v", batches, err)
	}
}

func TestNewTelemetrySink_FanoutIncludesPostHogWhenConfigured(t *testing.T) {
	t.Setenv("AO_TELEMETRY_REMOTE", "posthog")
	dataDir := t.TempDir()
	store, err := sqlitetest.Open(dataDir)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	sink, _, active := newTelemetrySink(config.Config{
		DataDir: dataDir,
		Telemetry: config.TelemetryConfig{
			Events:      true,
			Remote:      config.TelemetryRemotePostHog,
			PostHogKey:  "phc_test",
			PostHogHost: "https://us.i.posthog.com",
		},
	}, store, slog.Default())
	if !active {
		t.Fatal("remote export inactive with PostHog sink")
	}
	fanout, ok := sink.(*telemetryadapter.OnboardingSink)
	if !ok {
		t.Fatalf("sink type = %T, want *telemetry.OnboardingSink", sink)
	}
	t.Cleanup(func() { _ = fanout.Close(t.Context()) })
}

type wiringTestRoundTripper func(*http.Request) (*http.Response, error)

func (f wiringTestRoundTripper) Do(req *http.Request) (*http.Response, error) { return f(req) }

// TestTelemetryWiringDailyUsageSummaryPreservesCountOnTheWire builds the
// daily summary in front of PostHog, the shape newTelemetrySink wires up, and
// asserts ao.usage.cli_usage_errors becomes one event whose count survives the
// allowlist. Raw error text must not.
func TestTelemetryWiringDailyUsageSummaryPreservesCountOnTheWire(t *testing.T) {
	requests := make(chan map[string]any, 1)
	remote, err := telemetryadapter.NewPostHogSink(t.TempDir(), "phc_test", "https://us.i.posthog.com", "", "",
		wiringTestRoundTripper(func(req *http.Request) (*http.Response, error) {
			defer req.Body.Close()
			var body map[string]any
			if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
				return nil, err
			}
			requests <- body
			return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: http.NoBody}, nil
		}), slog.Default())
	if err != nil {
		t.Fatalf("NewPostHogSink: %v", err)
	}

	daily := telemetryadapter.NewDailySummarySink(remote, filepath.Join(t.TempDir(), "cli-usage.json"))
	day := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	for i := 0; i < 3; i++ {
		daily.Emit(context.Background(), ports.TelemetryEvent{
			Name:       "ao.usage.cli_usage_errors",
			Source:     "cli",
			OccurredAt: day,
			Level:      ports.TelemetryLevelWarn,
			Payload: map[string]any{
				"component":    "cli",
				"operation":    "command_parse",
				"error_kind":   "usage",
				"command_path": "ao session",
				"error":        "do not send raw text",
			},
		})
	}
	daily.FlushCompleted(context.Background(), day.Add(24*time.Hour))

	select {
	case req := <-requests:
		if got := req["event"]; got != "ao.usage.cli_usage_errors" {
			t.Fatalf("event = %#v, want ao.usage.cli_usage_errors (aggregatedEventNames entry must match the real emit site)", got)
		}
		props, ok := req["properties"].(map[string]any)
		if !ok {
			t.Fatalf("properties type = %T, want map[string]any", req["properties"])
		}
		count, ok := props["count"].(float64) // JSON numbers decode as float64
		if !ok || count != 3 {
			t.Fatalf("properties.count = %#v, want 3 (rollup count must survive the PostHog allowlist)", props["count"])
		}
		if props["component"] != "cli" || props["operation"] != "command_parse" {
			t.Fatalf("summary lost sample dims: %#v", props)
		}
		if props["command_path"] != "ao session" || props["error_kind"] != "usage" {
			t.Fatalf("command properties = %#v", props)
		}
		if props["error"] != nil {
			t.Fatalf("raw error reached PostHog: %#v", props["error"])
		}
	case <-time.After(2 * time.Second):
		t.Fatal("PostHog sink did not send the aggregated rollup")
	}
}

// A default (fresh install) config must build no sink that can reach the network.
func TestNewTelemetrySink_DefaultConfigIsNoop(t *testing.T) {
	cfg := config.Config{DataDir: t.TempDir()}
	sink, _, _ := newTelemetrySink(cfg, nil, slog.New(slog.DiscardHandler))
	if _, ok := sink.(telemetryadapter.NoopSink); !ok {
		t.Fatalf("default config sink = %T, want NoopSink", sink)
	}
}

type consentCountingSink struct{ events int }

func (s *consentCountingSink) Emit(context.Context, ports.TelemetryEvent) { s.events++ }
func (s *consentCountingSink) Close(context.Context) error                { return nil }

// A saved opt-out must veto product events even when the environment turns
// telemetry on, and lifting it must let them through again.
func TestPolicyGatedSinkFollowsThePersistedConsent(t *testing.T) {
	var allowed atomic.Bool
	inner := &consentCountingSink{}
	sink := policyGatedSink(inner, &allowed)

	sink.Emit(context.Background(), ports.TelemetryEvent{Name: "ao.daemon.started"})
	if inner.events != 0 {
		t.Fatalf("exported %d events while the policy said no", inner.events)
	}
	allowed.Store(true)
	sink.Emit(context.Background(), ports.TelemetryEvent{Name: "ao.daemon.started"})
	if inner.events != 1 {
		t.Fatalf("exported %d events after consent, want 1", inner.events)
	}
	allowed.Store(false)
	sink.Emit(context.Background(), ports.TelemetryEvent{Name: "ao.daemon.started"})
	if inner.events != 1 {
		t.Fatal("a revoked consent kept exporting")
	}
}

// Persisted consent is enforced where telemetry leaves the process: a stored
// daily summary from an earlier run must not be flushed at shutdown while the
// policy says no, and is exported once consent is on (so the seed is real).
func TestGatedTelemetrySinkDoesNotFlushStoredSummaryWithoutConsent(t *testing.T) {
	for _, tc := range []struct {
		name    string
		allowed bool
		want    int
	}{{"consent off", false, 0}, {"consent on", true, 1}} {
		t.Run(tc.name, func(t *testing.T) {
			dataDir := t.TempDir()
			if err := os.MkdirAll(filepath.Join(dataDir, "telemetry"), 0o700); err != nil {
				t.Fatal(err)
			}
			stored := `{"day":"2026-01-01","counts":{"ao session\u0000usage":2},"sent":false}`
			if err := os.WriteFile(filepath.Join(dataDir, "telemetry", "cli-usage-daily.json"), []byte(stored), 0o600); err != nil {
				t.Fatal(err)
			}
			var requests atomic.Int32
			telemetryHTTPClient = wiringTestRoundTripper(func(req *http.Request) (*http.Response, error) {
				requests.Add(1)
				return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: http.NoBody}, nil
			})
			t.Cleanup(func() { telemetryHTTPClient = nil })

			cfg := config.Config{DataDir: dataDir, Telemetry: config.TelemetryConfig{
				Events: true, EventsExplicit: true, Remote: config.TelemetryRemotePostHog,
				PostHogKey: "phc_test", PostHogHost: "https://us.i.posthog.com",
			}}
			store, err := sqlitetest.Open(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = store.Close() })
			sink, _, _ := newGatedTelemetrySink(cfg, store, slog.New(slog.DiscardHandler), func() bool { return tc.allowed })
			if err := sink.Close(context.Background()); err != nil {
				t.Fatal(err)
			}
			if got := int(requests.Load()); got != tc.want {
				t.Fatalf("PostHog requests = %d, want %d", got, tc.want)
			}
		})
	}
}

type lifecycleCaptureSink struct{ names []string }

func (s *lifecycleCaptureSink) Emit(_ context.Context, ev ports.TelemetryEvent) {
	s.names = append(s.names, ev.Name+":"+ev.Payload["launcher"].(string))
}
func (s *lifecycleCaptureSink) Close(context.Context) error { return nil }

func TestEmitInstallLifecycleEventsFreshInstallOnce(t *testing.T) {
	dataDir := t.TempDir()
	cfg := config.Config{DataDir: dataDir, Telemetry: config.TelemetryConfig{
		Events: true, Remote: config.TelemetryRemotePostHog, PostHogKey: "phc_test", PostHogHost: "https://us.i.posthog.com",
	}}
	t.Setenv("AO_OWNER", "app")
	empty := func(context.Context) bool { return false }
	ident, err := telemetryadapter.NewIdentity(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	sink := &lifecycleCaptureSink{}
	emitInstallLifecycleEvents(cfg, ident, sink, empty, slog.Default())
	if want := []string{"ao.app.installed:desktop"}; !reflect.DeepEqual(sink.names, want) {
		t.Fatalf("first start = %v, want %v", sink.names, want)
	}

	restarted, err := telemetryadapter.NewIdentity(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	sink = &lifecycleCaptureSink{}
	emitInstallLifecycleEvents(cfg, restarted, sink, empty, slog.Default())
	if len(sink.names) != 0 {
		t.Fatalf("restart re-sent %v", sink.names)
	}
}

// An upgrade can create the install ID file today (an older build never wrote
// one, or it was lost). Existing projects or sessions prove it is not new: the
// install event is spent without being sent, and never sent later either.
func TestEmitInstallLifecycleEventsSkipsUpgradeWithPriorState(t *testing.T) {
	dataDir := t.TempDir()
	cfg := config.Config{DataDir: dataDir, Telemetry: config.TelemetryConfig{Events: true}}
	t.Setenv("AO_OWNER", "")
	ident, err := telemetryadapter.NewIdentity(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if !ident.FreshInstall() {
		t.Fatal("precondition: a just-created install ID looks fresh")
	}
	sink := &lifecycleCaptureSink{}
	emitInstallLifecycleEvents(cfg, ident, sink, func(context.Context) bool { return true }, slog.Default())
	if len(sink.names) != 0 {
		t.Fatalf("upgrade sent %v, want nothing", sink.names)
	}
	restarted, err := telemetryadapter.NewIdentity(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	emitInstallLifecycleEvents(cfg, restarted, sink, func(context.Context) bool { return false }, slog.Default())
	if len(sink.names) != 0 {
		t.Fatalf("later start sent %v, want nothing", sink.names)
	}
}

func TestStoreHasPriorState(t *testing.T) {
	ctx := context.Background()
	store := sqlitetest.MustOpen(t)
	if storeHasPriorState(store)(ctx) {
		t.Fatal("empty store reported prior state")
	}
	if err := store.UpsertProject(ctx, domain.ProjectRecord{ID: "existing", Path: "/repo/existing", RegisteredAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	if !storeHasPriorState(store)(ctx) {
		t.Fatal("store with a project reported no prior state")
	}
}

func TestDaemonLauncher(t *testing.T) {
	for owner, want := range map[string]string{"app": "desktop", "persistent": "desktop", "": "cli"} {
		if got := daemonLauncher(func(string) string { return owner }); got != want {
			t.Errorf("AO_OWNER=%q launcher = %q, want %q", owner, got, want)
		}
	}
}
