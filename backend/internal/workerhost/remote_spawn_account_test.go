package workerhost

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/accountusage"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// serverAccount is a signed-in Codex subscription account on the fake server
// with a fresh weekly reading at used%; used < 0 leaves its usage unknown.
func serverAccount(id string, used float64, isDefault bool) remoteCodexAccount {
	row := remoteCodexAccount{Provider: domain.AgentAccountProviderCodex, Kind: domain.AgentAccountKindSubscription,
		CodexAccountView: CodexAccountView{ID: id, Name: "Name " + id, Email: id + "@example.test", SignedIn: true, Default: isDefault}}
	if used >= 0 {
		resets := time.Now().Add(30 * time.Hour)
		row.Limits = &domain.AgentAccountLimits{FetchedAt: time.Now().Add(-time.Minute), Windows: []domain.AgentAccountLimitWindow{{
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
