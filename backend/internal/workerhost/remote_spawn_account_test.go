package workerhost

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/accountusage"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	"github.com/aoagents/agent-orchestrator/backend/internal/smartrouting"
)

// serverAccount is a signed-in Codex subscription account on the fake server
// with a fresh weekly reading at used%; used < 0 leaves its usage unknown.
func serverAccount(id string, used float64, isDefault bool) remoteCodexAccount {
	return serverAccountBy(id, used, isDefault, 0)
}

// serverAccountBy is serverAccount read by a server whose clock is skew from
// this computer's, just before it answered, as the server refreshes readings.
func serverAccountBy(id string, used float64, isDefault bool, skew time.Duration) remoteCodexAccount {
	row := remoteCodexAccount{Provider: domain.AgentAccountProviderCodex,
		CodexAccountView: CodexAccountView{ID: id, Name: "Name " + id, Email: id + "@example.test", SignedIn: true, Default: isDefault, Kind: domain.AgentAccountKindSubscription}}
	if used >= 0 {
		serverNow := time.Now().Add(skew)
		// The provider's reset is absolute: the server's clock does not move it.
		resets := time.Now().Add(30 * time.Hour).Truncate(time.Second)
		fetched := serverNow.Add(-time.Minute)
		if skew != 0 {
			fetched = serverNow
		}
		row.Limits = &domain.AgentAccountLimits{FetchedAt: fetched, Windows: []domain.AgentAccountLimitWindow{{
			ID: "codex:Weekly", Label: "Weekly", UsedPercent: used, ResetsAt: &resets, DurationMinutes: 7 * 24 * 60,
		}}}
	}
	return row
}

// roomyServer pairs a server with a clone and room for several workers.
func roomyServer(t *testing.T) (*Service, *fakeHost) {
	t.Helper()
	svc, host, _, _ := pairedWithClone(t)
	if _, err := svc.UpdateSettings(context.Background(), "vm", SettingsChange{WorkerLimit: roomy()}); err != nil {
		t.Fatal(err)
	}
	return svc, host
}

func setServerAccounts(host *fakeHost, rows ...remoteCodexAccount) {
	host.set(func(h *fakeHost) { h.savedAccounts.rows = rows })
}

func spawnedAccount(t *testing.T, host *fakeHost, i int) (string, bool) {
	t.Helper()
	host.mu.Lock()
	defer host.mu.Unlock()
	if len(host.spawned) <= i {
		t.Fatalf("spawned %d workers, want more than %d", len(host.spawned), i)
	}
	id, _ := host.spawned[i]["accountId"].(string)
	allow, _ := host.spawned[i]["allowExhaustedAccount"].(bool)
	return id, allow
}

// A worker with no account named starts on the server account with the most
// usage left, never the server's default just for being the default, and the
// spawn says which.
func TestRemoteSpawnPicksTheServerAccountWithMostUsage(t *testing.T) {
	ctx := context.Background()
	svc, host := roomyServer(t)
	setServerAccounts(host, serverAccount("work", 95, true), serverAccount("spare", 20, false))
	rs, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app", Harness: "codex", AccountUsage: domain.AccountUsageGuard})
	if err != nil {
		t.Fatal(err)
	}
	if id, allow := spawnedAccount(t, host, 0); id != "spare" || allow {
		t.Fatalf("accountId=%q allowExhausted=%v, want spare without the override", id, allow)
	}
	if rs.Account == nil || rs.Account.ID != "spare" || rs.Account.Source != SpawnAccountMostUsage || rs.Account.Server != "vm" ||
		rs.Account.RemainingPercent == nil || *rs.Account.RemainingPercent != 80 {
		t.Fatalf("account = %+v", rs.Account)
	}
}

// Back-to-back starts spread over the server's accounts: a worker already
// placed on an account counts against it, by the pick this computer made when
// the server does not report the worker's account.
func TestRemoteSpawnsSpreadOverServerAccounts(t *testing.T) {
	ctx := context.Background()
	svc, host := roomyServer(t)
	setServerAccounts(host, serverAccount("a", 30, true), serverAccount("b", 30, false))
	for i := range 2 {
		if _, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app", Harness: "codex"}); err != nil {
			t.Fatalf("spawn %d: %v", i, err)
		}
	}
	first, _ := spawnedAccount(t, host, 0)
	second, _ := spawnedAccount(t, host, 1)
	if first != "a" || second != "b" {
		t.Fatalf("picked %q then %q, want the default on a tie, then the idle account", first, second)
	}

	// The server reports where its workers run: two on b, so a takes the next.
	host.set(func(h *fakeHost) {
		h.sessionAccounts.current = map[string]string{"vm-app-1": "b", "vm-app-2": "b"}
	})
	if _, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app", Harness: "codex"}); err != nil {
		t.Fatal(err)
	}
	if third, _ := spawnedAccount(t, host, 2); third != "a" {
		t.Fatalf("third worker on %q, want a: the server reports both workers on b", third)
	}
}

// API key and metered accounts are never picked by themselves, however much
// usage they report, nor accounts of another agent or signed out.
func TestRemoteSpawnNeverPicksAPIKeyAccounts(t *testing.T) {
	ctx := context.Background()
	svc, host := roomyServer(t)
	key := serverAccount("key", 0, false)
	key.Kind = domain.AgentAccountKindAPIKey
	metered := serverAccount("metered", 0, false)
	metered.Kind = domain.AgentAccountKindMetered
	claude := serverAccount("claude", 0, false)
	claude.Provider = domain.AgentAccountProviderClaude
	out := serverAccount("out", 0, false)
	out.SignedIn = false
	setServerAccounts(host, key, metered, claude, out, serverAccount("sub", 70, true))
	if _, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app", Harness: "codex"}); err != nil {
		t.Fatal(err)
	}
	if id, _ := spawnedAccount(t, host, 0); id != "sub" {
		t.Fatalf("picked %q, want the only signed-in Codex subscription", id)
	}
}

// When every account on the server is used up, a guarded start is refused
// before anything is cloned or started, naming the earliest reset; started
// anyway, it goes to the server's default and tells the server so.
func TestRemoteSpawnOnUsedUpServerAccounts(t *testing.T) {
	ctx := context.Background()
	svc, host := roomyServer(t)
	setServerAccounts(host, serverAccount("work", 100, true), serverAccount("spare", 100, false))
	_, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app", Harness: "codex", AccountUsage: domain.AccountUsageGuard})
	if apiCode(err) != accountusage.Code || !strings.Contains(apiMessage(err), "Every Codex account on server vm is out of usage") {
		t.Fatalf("err = %v", err)
	}
	assertNothingStarted(t, svc, host)

	rs, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app", Harness: "codex", AccountUsage: domain.AccountUsageAllow})
	if err != nil {
		t.Fatal(err)
	}
	if id, allow := spawnedAccount(t, host, 0); id != "work" || !allow {
		t.Fatalf("accountId=%q allowExhausted=%v, want the default with the override", id, allow)
	}
	if rs.Account == nil || rs.Account.Source != SpawnAccountServerDefault {
		t.Fatalf("account = %+v", rs.Account)
	}
}

// An account named by name or email is resolved by the shared rules: one
// that matches two accounts is refused, and a used-up one is refused with the
// account that has usage.
func TestRemoteSpawnOnANamedServerAccount(t *testing.T) {
	ctx := context.Background()
	svc, host := roomyServer(t)
	twin := serverAccount("twin", 10, false)
	twin.Name = "Name spare"
	setServerAccounts(host, serverAccount("work", 100, true), serverAccount("spare", 50, false))
	if _, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app", Harness: "codex", Account: "spare@example.test"}); err != nil {
		t.Fatal(err)
	}
	if id, _ := spawnedAccount(t, host, 0); id != "spare" {
		t.Fatalf("accountId = %q, want spare by its email", id)
	}

	_, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app", Harness: "codex", Account: "Name work", AccountUsage: domain.AccountUsageGuard})
	if apiCode(err) != accountusage.Code || !strings.Contains(apiMessage(err), "--account spare") {
		t.Fatalf("err = %v", err)
	}

	setServerAccounts(host, serverAccount("spare", 50, false), twin)
	_, err = svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app", Harness: "codex", Account: "Name spare"})
	if apiCode(err) != "WORKER_HOST_ACCOUNT_AMBIGUOUS" {
		t.Fatalf("err = %v, want an ambiguous name refused", err)
	}
}

// With no accounts for the agent, the server picks as it always did.
func TestRemoteSpawnWithoutServerAccountsUsesTheServersOwn(t *testing.T) {
	ctx := context.Background()
	svc, host := roomyServer(t)
	rs, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app", Harness: "codex", AccountUsage: domain.AccountUsageGuard})
	if err != nil {
		t.Fatal(err)
	}
	if id, _ := spawnedAccount(t, host, 0); id != "" || rs.Account != nil {
		t.Fatalf("accountId=%q account=%+v, want none", id, rs.Account)
	}
}

// A pool whose every server is used up answers with the usage refusal, so the
// caller can start anyway or wait for the reset.
func TestPoolOfUsedUpServersAnswersWithTheUsageRefusal(t *testing.T) {
	ctx := context.Background()
	svc, hosts := newPool(t, map[string]int{"a": 3, "b": 3})
	for _, name := range []string{"a", "b"} {
		setServerAccounts(hosts[name].fake, serverAccount("only", 100, true))
	}
	_, err := svc.SpawnRemoteSession(ctx, SpawnInput{Pool: []string{"a", "b"}, LocalProjectID: "app", Harness: "codex", AccountUsage: domain.AccountUsageGuard})
	if apiCode(err) != accountusage.Code {
		t.Fatalf("err = %v, want %s", err, accountusage.Code)
	}
	// Healthy servers whose accounts are used up are not cooled down as failing.
	for _, name := range []string{"a", "b"} {
		if svc.rotation.coolingDown(name, "app", svc.now()) {
			t.Fatalf("server %s is cooling down after a usage refusal", name)
		}
	}

	setServerAccounts(hosts["b"].fake, serverAccount("only", 10, true))
	rs, err := svc.SpawnRemoteSession(ctx, SpawnInput{Pool: []string{"a", "b"}, LocalProjectID: "app", Harness: "codex", AccountUsage: domain.AccountUsageGuard})
	if err != nil || rs.Host != "b" {
		t.Fatalf("rs=%+v err=%v, want the server with usage", rs, err)
	}
}

func TestServerWindowScope(t *testing.T) {
	cases := []struct {
		provider domain.AgentAccountProvider
		window   domain.AgentAccountLimitWindow
		want     string
	}{
		{domain.AgentAccountProviderClaude, domain.AgentAccountLimitWindow{ID: "five_hour", Label: "Session (5h)"}, ""},
		{domain.AgentAccountProviderClaude, domain.AgentAccountLimitWindow{ID: "seven_day", Label: "Weekly"}, ""},
		{domain.AgentAccountProviderClaude, domain.AgentAccountLimitWindow{ID: "seven_day_opus", Label: "Weekly · Opus"}, "opus"},
		{domain.AgentAccountProviderClaude, domain.AgentAccountLimitWindow{ID: "model:Fable", Label: "Weekly · Fable"}, "Fable"},
		{domain.AgentAccountProviderCodex, domain.AgentAccountLimitWindow{ID: "codex:Weekly", Label: "Weekly"}, ""},
		{domain.AgentAccountProviderCodex, domain.AgentAccountLimitWindow{ID: "spark:spark · Weekly", Label: "spark · Weekly"}, "spark"},
	}
	for _, c := range cases {
		if got := serverWindowScope(c.provider, c.window); got != c.want {
			t.Errorf("%s %s: scope %q, want %q", c.provider, c.window.ID, got, c.want)
		}
	}
}

// A server clock ahead or behind this computer's must not make fresh readings
// look unknown or stale: the default at 0% left would then win.
func TestRemoteSpawnCorrectsTheServersClock(t *testing.T) {
	for _, skew := range []time.Duration{2 * time.Second, 10 * time.Minute, -10 * time.Minute} {
		t.Run(skew.String(), func(t *testing.T) {
			ctx := context.Background()
			svc, host := roomyServer(t)
			setServerAccounts(host, serverAccountBy("work", 100, true, skew), serverAccountBy("spare", 40, false, skew))
			host.set(func(h *fakeHost) { h.savedAccounts.clockSkew = skew })
			rs, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app", Harness: "codex", AccountUsage: domain.AccountUsageGuard})
			if err != nil {
				t.Fatal(err)
			}
			if id, _ := spawnedAccount(t, host, 0); id != "spare" || rs.Account == nil || rs.Account.Source != SpawnAccountMostUsage ||
				rs.Account.RemainingPercent == nil || *rs.Account.RemainingPercent != 60 {
				t.Fatalf("accountId=%q account=%+v, want spare with 60%% left", id, rs.Account)
			}
			// The reset shown is the provider's, uncorrected by the server's clock.
			host.mu.Lock()
			want := *host.savedAccounts.rows[1].Limits.Windows[0].ResetsAt
			host.mu.Unlock()
			if rs.Account.ResetsAt == nil || !rs.Account.ResetsAt.Equal(want) {
				t.Fatalf("resets at %v, want the provider's %v", rs.Account.ResetsAt, want)
			}
			// Named explicitly, the used-up default is refused, not taken as unknown.
			_, err = svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app", Harness: "codex", Account: "work", AccountUsage: domain.AccountUsageGuard})
			if apiCode(err) != accountusage.Code {
				t.Fatalf("err = %v, want %s", err, accountusage.Code)
			}
		})
	}
}

func TestClockFromDate(t *testing.T) {
	received := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	ahead := clockFromDate(received.Add(10*time.Minute).Format(http.TimeFormat), received)
	if got := ahead.local(received.Add(10 * time.Minute)); got.Sub(received).Abs() > time.Second {
		t.Fatalf("a server 10 minutes ahead: %v maps to %v", received.Add(10*time.Minute), got)
	}
	if none := clockFromDate("", received); none.offset != 0 {
		t.Fatalf("no Date header moved times by %v", none.offset)
	}
	limits := serverLimits(domain.AgentAccountProviderCodex, &domain.AgentAccountLimits{FetchedAt: received.Add(900 * time.Millisecond)}, clockFromDate("", received))
	if !limits.FetchedAt.Equal(received) {
		t.Fatalf("a reading after the answer arrived kept %v", limits.FetchedAt)
	}
}

// When the server's accounts cannot be read, the worker still starts, on the
// server's default, and the spawn says its usage was not checked.
func TestRemoteSpawnSaysWhenUsageCouldNotBeChecked(t *testing.T) {
	ctx := context.Background()
	svc, host := roomyServer(t)
	setServerAccounts(host, serverAccount("work", 100, true))
	host.set(func(h *fakeHost) { h.savedAccounts.listFails = true })
	rs, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app", Harness: "codex", AccountUsage: domain.AccountUsageGuard})
	if err != nil {
		t.Fatal(err)
	}
	if id, _ := spawnedAccount(t, host, 0); id != "" || rs.Account == nil || rs.Account.Source != SpawnAccountUnchecked || rs.Account.ID != "" || rs.Account.Server != "vm" {
		t.Fatalf("accountId=%q account=%+v, want the server's default, unchecked", id, rs.Account)
	}
}

// A server that refuses for usage itself (its own check ran because this
// computer could not read the usage) is named in the refusal, so the desktop
// keeps the start on that server and offers no local account.
func TestServerRaisedUsageRefusalNamesTheServer(t *testing.T) {
	ctx := context.Background()
	svc, host := roomyServer(t)
	usedUp := &RemoteError{Status: http.StatusConflict, Code: accountusage.Code,
		Message: "Account Work has no usage left in its weekly window. Start on another account with --account spare (Spare, 54% left), or start anyway with --allow-exhausted-account."}
	assertNamed := func(what string, err error) {
		t.Helper()
		var api *apierr.Error
		if !errors.As(err, &api) || api.Code != accountusage.Code || api.Details["server"] != "vm" || !strings.HasPrefix(api.Message, "On server vm: Account Work has no usage left") {
			t.Fatalf("%s: err = %#v", what, err)
		}
		if what == "restore" {
			// --account is refused for a session on a server: say what works.
			if strings.Contains(api.Message, "--account") || !strings.Contains(api.Message, "restores on the account it has: restore it anyway with --allow-exhausted-account, or wait for the reset.") {
				t.Fatalf("restore message = %q", api.Message)
			}
			return
		}
		if !strings.Contains(api.Message, "--worker-host vm --account") {
			t.Fatalf("spawn message = %q", api.Message)
		}
	}

	host.set(func(h *fakeHost) { h.spawnRefusal = usedUp })
	_, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app", Harness: "codex", AccountUsage: domain.AccountUsageGuard})
	assertNamed("spawn", err)

	host.set(func(h *fakeHost) { h.spawnRefusal = nil })
	rs, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app", Harness: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.KillRemoteSession(ctx, rs.ID); err != nil {
		t.Fatal(err)
	}
	host.set(func(h *fakeHost) { h.restoreRefusal = usedUp })
	_, _, err = svc.RestoreRemoteSession(ctx, rs.ID, RestoreInput{AccountUsage: domain.AccountUsageGuard})
	assertNamed("restore", err)

	// Any other refusal is relayed as it was.
	if got := serverUsageFailure("vm", apierr.Conflict("OTHER", "nope", nil)); apiCode(got) != "OTHER" || apiMessage(got) != "nope" {
		t.Fatalf("other refusal = %v", got)
	}
}

// A pool server that refuses for usage itself is skipped for the next one.
func TestPoolSkipsAServerThatRefusesForUsage(t *testing.T) {
	ctx := context.Background()
	svc, hosts := newPool(t, map[string]int{"a": 3, "b": 3})
	hosts["a"].fake.set(func(h *fakeHost) {
		h.spawnRefusal = &RemoteError{Status: http.StatusConflict, Code: accountusage.Code, Message: "Account Work has no usage left."}
	})
	hosts["b"].fake.set(func(h *fakeHost) {
		h.spawnRefusal = &RemoteError{Status: http.StatusConflict, Code: accountusage.Code, Message: "Account Work has no usage left."}
	})
	_, err := svc.SpawnRemoteSession(ctx, SpawnInput{Pool: []string{"a", "b"}, LocalProjectID: "app", Harness: "codex", AccountUsage: domain.AccountUsageGuard})
	var api *apierr.Error
	if !errors.As(err, &api) || api.Code != accountusage.Code || api.Details["server"] == nil {
		t.Fatalf("err = %#v, want the usage refusal naming a server", err)
	}
	hosts["b"].fake.set(func(h *fakeHost) { h.spawnRefusal = nil })
	rs, err := svc.SpawnRemoteSession(ctx, SpawnInput{Pool: []string{"a", "b"}, LocalProjectID: "app", Harness: "codex", AccountUsage: domain.AccountUsageGuard})
	if err != nil || rs.Host != "b" {
		t.Fatalf("rs=%+v err=%v, want the next server", rs, err)
	}
	if svc.rotation.coolingDown("a", "app", svc.now()) {
		t.Fatal("a server refusing for usage is cooling down")
	}
}

// A usage-based plan bills by use: it is never picked or offered by itself,
// however much room it reports, but it can still be named.
func TestRemoteSpawnNeverPicksAUsageBasedPlan(t *testing.T) {
	ctx := context.Background()
	svc, host := roomyServer(t)
	billed := serverAccount("billed", 0, false)
	billed.Plan = "enterprise_usage_based"
	setServerAccounts(host, billed, serverAccount("sub", 70, true))
	if _, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app", Harness: "codex"}); err != nil {
		t.Fatal(err)
	}
	if id, _ := spawnedAccount(t, host, 0); id != "sub" {
		t.Fatalf("picked %q, want the subscription over a usage-based plan", id)
	}

	// The subscription used up: the usage-based plan is no alternative.
	setServerAccounts(host, billed, serverAccount("sub", 100, true))
	_, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app", Harness: "codex", AccountUsage: domain.AccountUsageGuard})
	var api *apierr.Error
	if !errors.As(err, &api) || api.Code != accountusage.Code || api.Details["allExhausted"] != true {
		t.Fatalf("err = %#v, want every subscription used up with no usage-based alternative", err)
	}

	// Named, it runs there.
	setServerAccounts(host, billed, serverAccount("sub", 70, true))
	if _, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app", Harness: "codex", Account: "billed"}); err != nil {
		t.Fatal(err)
	}
	if id, _ := spawnedAccount(t, host, 1); id != "billed" {
		t.Fatalf("named account %q, want billed", id)
	}
}

// A server account under the reserve line is held back while another has
// more room, as Smart Routing holds back local accounts, and is still a start
// when nothing else has room.
func TestRemoteSpawnHoldsBackAServerAccountInReserve(t *testing.T) {
	ctx := context.Background()
	svc, host := roomyServer(t)
	setServerAccounts(host, serverAccount("nearly", 95, true), serverAccount("roomy", 60, false))
	if _, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app", Harness: "codex", AccountUsage: domain.AccountUsageGuard}); err != nil {
		t.Fatal(err)
	}
	if id, _ := spawnedAccount(t, host, 0); id != "roomy" {
		t.Fatalf("picked %q, want roomy over the default held in reserve", id)
	}

	setServerAccounts(host, serverAccount("nearly", 95, true), serverAccount("used", 100, false))
	rs, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app", Harness: "codex", AccountUsage: domain.AccountUsageGuard})
	if err != nil {
		t.Fatal(err)
	}
	if id, _ := spawnedAccount(t, host, 1); id != "nearly" || rs.Account == nil || rs.Account.RemainingPercent == nil || *rs.Account.RemainingPercent > 10 {
		t.Fatalf("accountId=%q account=%+v, want the reserve account over a used-up one", id, rs.Account)
	}
}

// A server window last read at 100% with its reset still ahead stays used up
// when the reading is stale (its refresh failed on the server): the account
// is neither picked nor started on without the alert.
func TestRemoteSpawnKeepsAStaleUsedUpServerWindowUsedUp(t *testing.T) {
	ctx := context.Background()
	svc, host := roomyServer(t)
	stale := serverAccount("work", 100, true)
	stale.Limits.FetchedAt = time.Now().Add(-3 * time.Hour)
	setServerAccounts(host, stale, serverAccount("spare", 50, false))
	if _, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app", Harness: "codex", AccountUsage: domain.AccountUsageGuard}); err != nil {
		t.Fatal(err)
	}
	if id, _ := spawnedAccount(t, host, 0); id != "spare" {
		t.Fatalf("picked %q, want spare over the stale used-up default", id)
	}
	_, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app", Harness: "codex", Account: "work", AccountUsage: domain.AccountUsageGuard})
	if apiCode(err) != accountusage.Code {
		t.Fatalf("err = %v, want the usage refusal for a stale used-up window", err)
	}
}

func claudeServerAccount(id string, used float64, isDefault bool) remoteCodexAccount {
	row := serverAccount(id, used, isDefault)
	row.Provider = domain.AgentAccountProviderClaude
	if row.Limits != nil {
		row.Limits.Windows[0].ID = "seven_day"
	}
	return row
}

// testServerRoute routes with policy as a project's On mode does: an applied
// choice, or a refusal naming the server when none can run there.
func testServerRoute(t *testing.T, policy string) ServerRoute {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".ao"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".ao", "routing.yaml"), []byte(policy), 0o600); err != nil {
		t.Fatal(err)
	}
	return func(ctx context.Context, server string, sources smartrouting.PreviewSources) (*domain.RoutePreviewResult, error) {
		decision, err := smartrouting.Preview(ctx, root, smartrouting.PreviewInput{CaptureLog: true, VerifyLaunchAccount: true}, sources)
		if err != nil {
			return nil, err
		}
		if decision.Candidate == nil {
			return &decision, apierr.Conflict("ROUTING_MANUAL_CHOICE_REQUIRED", "no approved choice can run on "+server+": "+decision.Detail, nil)
		}
		decision.Applied = true
		return &decision, nil
	}
}

const codexThenClaude = `version: 1
categories:
  - id: general
    choices:
      - harness: codex
        model: gpt-sol
      - harness: claude-code
        model: opus
`

func skippedReasons(d *domain.RoutePreviewResult) string {
	var out []string
	for _, c := range d.LogCandidates {
		if c.Skipped != "" {
			out = append(out, string(c.Harness)+": "+c.Skipped)
		}
	}
	return strings.Join(out, "; ")
}

func spawnedRequest(t *testing.T, host *fakeHost, i int) map[string]any {
	t.Helper()
	host.mu.Lock()
	defer host.mu.Unlock()
	if len(host.spawned) <= i {
		t.Fatalf("spawned %d workers, want more than %d", len(host.spawned), i)
	}
	return host.spawned[i]
}

// A routed worker on a server takes the policy's choice with the server's
// account that has the most room, and skips a choice the server cannot run.
func TestRemoteSpawnRoutesWithTheServersAccountsAndModels(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name                 string
		codex                bool
		codexUsed            float64
		oldServer            bool
		harness, account     string
		skipped              string
		wantNoRoutableChoice bool
	}{
		{name: "first choice", codex: true, codexUsed: 10, harness: "codex", account: "cx-spare"},
		{name: "server without codex", harness: "claude-code", account: "cl-main", skipped: "codex is not installed on vm"},
		{name: "first choice used up there", codex: true, codexUsed: 100, harness: "claude-code", account: "cl-main", skipped: "codex"},
		{name: "older server", oldServer: true, wantNoRoutableChoice: true, skipped: "update vm to route its workers"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, host := roomyServer(t)
			host.set(func(h *fakeHost) {
				h.models = map[string][]string{"claude-code": {"opus"}}
				h.noModelRoute = tc.oldServer
				if tc.codex {
					h.codexAuth = "authorized"
					h.models["codex"] = []string{"gpt-sol"}
				}
			})
			svc.CheckAll(ctx)
			setServerAccounts(host, serverAccount("cx-main", 100, true), serverAccount("cx-spare", tc.codexUsed, false), claudeServerAccount("cl-main", 40, true))
			rs, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app", AccountUsage: domain.AccountUsageGuard, Route: testServerRoute(t, codexThenClaude)})
			if tc.wantNoRoutableChoice {
				if apiCode(err) != "ROUTING_MANUAL_CHOICE_REQUIRED" || !strings.Contains(apiMessage(err), tc.skipped) {
					t.Fatalf("err = %v, want a refusal that says %q", err, tc.skipped)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			sent := spawnedRequest(t, host, 0)
			if sent["harness"] != tc.harness || sent["accountId"] != tc.account {
				t.Fatalf("sent harness=%v account=%v, want %s on %s", sent["harness"], sent["accountId"], tc.harness, tc.account)
			}
			if rs.RoutingDecision == nil || !rs.RoutingDecision.Applied || rs.Account == nil || rs.Account.Source != SpawnAccountRouted {
				t.Fatalf("decision=%+v account=%+v", rs.RoutingDecision, rs.Account)
			}
			if tc.skipped != "" && !strings.Contains(skippedReasons(rs.RoutingDecision), tc.skipped) {
				t.Fatalf("skipped = %q, want it to mention %q", skippedReasons(rs.RoutingDecision), tc.skipped)
			}
			if again, err := svc.GetRemoteSession(ctx, rs.ID); err != nil || again.RoutingDecision == nil || again.RoutingDecision.Candidate.Harness != domain.AgentHarness(tc.harness) {
				t.Fatalf("read back %+v, %v: the decision was not kept with the worker", again.RoutingDecision, err)
			}
		})
	}
}

// A pool moves on from a server where no approved choice can run.
func TestPoolSkipsAServerWithNoRoutableChoice(t *testing.T) {
	ctx := context.Background()
	svc, hosts := newPool(t, map[string]int{"a": 3, "b": 3})
	for name, ready := range map[string]bool{"a": false, "b": true} {
		hosts[name].fake.set(func(h *fakeHost) {
			h.models = map[string][]string{}
			if ready {
				h.codexAuth = "authorized"
				h.models["codex"] = []string{"gpt-sol"}
			}
		})
		setServerAccounts(hosts[name].fake, serverAccount("cx", 10, true))
	}
	svc.CheckAll(ctx)
	codexOnly := "version: 1\ncategories:\n  - id: general\n    choices:\n      - harness: codex\n        model: gpt-sol\n"
	rs, err := svc.SpawnRemoteSession(ctx, SpawnInput{Pool: []string{"a", "b"}, LocalProjectID: "app", AccountUsage: domain.AccountUsageGuard, Route: testServerRoute(t, codexOnly)})
	if err != nil || rs.Host != "b" || rs.RoutingDecision == nil || rs.RoutingDecision.Candidate.Harness != domain.HarnessCodex {
		t.Fatalf("rs=%+v err=%v, want codex on b", rs, err)
	}
	if svc.rotation.coolingDown("a", "app", svc.now()) {
		t.Fatal("a healthy server with no routable choice is cooled down as failing")
	}
	_, err = svc.SpawnRemoteSession(ctx, SpawnInput{Pool: []string{"a"}, LocalProjectID: "app", AccountUsage: domain.AccountUsageGuard, Route: testServerRoute(t, codexOnly)})
	if apiCode(err) != "ROUTING_MANUAL_CHOICE_REQUIRED" {
		t.Fatalf("err = %v, want the routing refusal when no server can run a choice", err)
	}
}

// Among pool servers with a free slot, the one where the routed choice has
// the most usage left wins over the least loaded one.
func TestPoolPicksTheServerWithTheMostUsageForTheRoute(t *testing.T) {
	ctx := context.Background()
	svc, hosts := newPool(t, map[string]int{"a": 5, "b": 2})
	for name, used := range map[string]float64{"a": 80, "b": 10} {
		hosts[name].fake.set(func(h *fakeHost) {
			h.codexAuth = "authorized"
			h.models = map[string][]string{"codex": {"gpt-sol"}}
		})
		setServerAccounts(hosts[name].fake, serverAccount("cx", used, true))
	}
	svc.CheckAll(ctx)
	codexOnly := "version: 1\ncategories:\n  - id: general\n    choices:\n      - harness: codex\n        model: gpt-sol\n"
	rs, err := svc.SpawnRemoteSession(ctx, SpawnInput{Pool: []string{"a", "b"}, LocalProjectID: "app", AccountUsage: domain.AccountUsageGuard, Route: testServerRoute(t, codexOnly)})
	if err != nil || rs.Host != "b" || rs.PoolChoice == nil || rs.PoolChoice.Rule != domain.PoolRuleMostUsage {
		t.Fatalf("rs=%+v choice=%+v err=%v, want b picked for most usage", rs, rs.PoolChoice, err)
	}
	rs, err = svc.SpawnRemoteSession(ctx, SpawnInput{Pool: []string{"a", "b"}, LocalProjectID: "app", Harness: "codex", AccountUsage: domain.AccountUsageGuard})
	if err != nil || rs.Host != "a" || rs.PoolChoice.Rule != domain.PoolRuleLeastLoaded {
		t.Fatalf("an unrouted start: rs=%+v choice=%+v err=%v, want the least loaded", rs, rs.PoolChoice, err)
	}
}

// A subscription signed in on this computer and on several servers counts
// its live workers on all of them when a server account is chosen.
func TestServerAccountCountsWorkersOnTheSameSubscriptionElsewhere(t *testing.T) {
	ctx := context.Background()
	svc, hosts := newPool(t, map[string]int{"a": 4, "b": 4})
	for _, name := range []string{"a", "b"} {
		hosts[name].fake.set(func(h *fakeHost) { h.codexAuth = "authorized" })
		setServerAccounts(hosts[name].fake, serverAccount("cx1", 40, name == "a"), serverAccount("cx2", 40, name == "b"))
	}
	svc.CheckAll(ctx)
	svc.localSubscriptionLoads = func(context.Context, domain.AgentHarness) (map[string]int, error) {
		return map[string]int{domain.SubscriptionKey(domain.AgentAccountProviderCodex, "CX1@example.test"): 1}, nil
	}
	if _, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "a", LocalProjectID: "app", Harness: "codex"}); err != nil {
		t.Fatal(err)
	}
	if id, _ := spawnedAccount(t, hosts["a"].fake, 0); id != "cx2" {
		t.Fatalf("on a: started on %q, want cx2: cx1 runs a worker on this computer", id)
	}
	if loads := svc.SubscriptionLoads(ctx, ""); loads["codex:cx2@example.test"] != 1 {
		t.Fatalf("subscription loads = %v, want the worker on a counted for cx2", loads)
	}
	svc.localSubscriptionLoads = nil
	if _, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "b", LocalProjectID: "app", Harness: "codex"}); err != nil {
		t.Fatal(err)
	}
	if id, _ := spawnedAccount(t, hosts["b"].fake, 0); id != "cx1" {
		t.Fatalf("on b: started on %q, want cx1: cx2 runs a worker on server a", id)
	}
}

// A model list that could not be read for a passing reason is not kept: the
// next start routes as soon as the server answers again.
func TestAPassingModelListFailureIsNotKept(t *testing.T) {
	ctx := context.Background()
	svc, host := roomyServer(t)
	host.set(func(h *fakeHost) {
		h.codexAuth = "authorized"
		h.models = map[string][]string{"codex": {"gpt-sol"}, "claude-code": {"opus"}}
		h.modelRouteFails = true
	})
	svc.CheckAll(ctx)
	setServerAccounts(host, serverAccount("cx-main", 10, true), claudeServerAccount("cl-main", 40, true))
	_, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app", Route: testServerRoute(t, codexThenClaude)})
	if apiCode(err) != "ROUTING_MANUAL_CHOICE_REQUIRED" || !strings.Contains(apiMessage(err), "could not be read just now") || strings.Contains(apiMessage(err), "update vm") {
		t.Fatalf("err = %v, want a refusal that the list could not be read just now, without asking for an update", err)
	}
	host.set(func(h *fakeHost) { h.modelRouteFails = false })
	if _, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app", Route: testServerRoute(t, codexThenClaude)}); err != nil {
		t.Fatal(err)
	}
	if sent := spawnedRequest(t, host, 0); sent["harness"] != "codex" {
		t.Fatalf("sent harness %v, want codex once the server answers", sent["harness"])
	}
}
