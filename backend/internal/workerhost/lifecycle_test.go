package workerhost

import (
	"context"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// The server decides when a remote worker ends (its PRs merged or closed);
// this computer decides whether, so the spawn always says.
func TestRemoteSpawnAlwaysSendsThisComputersMergePolicy(t *testing.T) {
	yes, no := true, false
	cases := []struct {
		name       string
		explicit   *bool
		project    domain.ProjectConfig
		macDefault *bool
		want       bool
	}{
		{name: "nothing set ends the worker", want: true},
		{name: "project turns it off", project: domain.ProjectConfig{TerminateOnPRMerge: &no}, want: false},
		{name: "worker role turns it off", project: domain.ProjectConfig{Worker: domain.RoleOverride{AgentConfig: domain.AgentConfig{TerminateOnPRMerge: &no}}}, want: false},
		{name: "project agent config turns it off", project: domain.ProjectConfig{AgentConfig: domain.AgentConfig{TerminateOnPRMerge: &no}}, want: false},
		{name: "this computer's default turns it off", macDefault: &no, want: false},
		{name: "project wins over this computer's default", project: domain.ProjectConfig{TerminateOnPRMerge: &yes}, macDefault: &no, want: true},
		{name: "explicit choice wins", explicit: &no, project: domain.ProjectConfig{TerminateOnPRMerge: &yes}, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			svc, host, _, url, _ := newTestService(t, "https://github.com/acme/app.git")
			project := tc.project
			svc.projects = fakeProjects{repo: "https://github.com/acme/app.git", config: &project}
			svc.terminateDefault = tc.macDefault
			if _, err := svc.Pair(ctx, PairInput{Name: "vm", URL: url, Password: testPassword, WorkerLimit: roomy()}); err != nil {
				t.Fatal(err)
			}
			if _, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app", Prompt: "do it", TerminateOnPRMerge: tc.explicit}); err != nil {
				t.Fatal(err)
			}
			host.mu.Lock()
			spawned := host.spawned[0]
			host.mu.Unlock()
			got, sent := spawned["terminateOnPrMerge"].(bool)
			if !sent || got != tc.want {
				t.Fatalf("terminateOnPrMerge sent=%v value=%v, want %v: %+v", sent, got, tc.want, spawned)
			}
		})
	}
}

// A worker the server ends on its own, once its PR is merged or closed,
// frees its slot: the next spawn on the full server is admitted.
func TestWorkerEndedByTheServerFreesItsSlot(t *testing.T) {
	ctx := context.Background()
	svc, host, _, url, _ := newTestService(t, "https://github.com/acme/app")
	pairWithLimit(t, svc, url, 3) // the fake host already runs two workers
	rs, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app"}); err == nil {
		t.Fatal("the server should be full")
	} else {
		fullDetails(t, err)
	}
	host.set(func(h *fakeHost) {
		session := h.session(rs.ID)
		session["isTerminated"], session["status"] = true, "terminated"
	})
	if _, err := svc.SpawnRemoteSession(ctx, SpawnInput{Host: "vm", LocalProjectID: "app"}); err != nil {
		t.Fatalf("the ended worker's slot was not freed: %v", err)
	}
}
