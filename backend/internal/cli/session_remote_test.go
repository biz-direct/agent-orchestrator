package cli

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
)

func TestSessionListNamesTheServerOfRemoteWorkers(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	local := sessionDTO{ID: "app-1", ProjectID: "app", Kind: "worker", Status: "working"}
	local.Activity.State = "active"
	remote := sessionDTO{ID: "vm-app-1", ProjectID: "app", Kind: "worker", Status: "working", WorkerHost: &sessionWorkerHostDTO{Name: "vm", State: "connected"}}
	remote.Activity.State = "active"
	away := sessionDTO{ID: "vm-app-2", ProjectID: "app", Kind: "worker", Status: "working", WorkerHost: &sessionWorkerHostDTO{Name: "vm", State: "unreachable"}}
	away.Activity.State = "active"

	render := func(sessions ...sessionDTO) string {
		t.Helper()
		var out bytes.Buffer
		cmd := &cobra.Command{}
		cmd.SetOut(&out)
		if err := writeSessionList(cmd, sessions, nil, 0, 0, 0, now); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}

	onlyLocal := render(local)
	if strings.Contains(onlyLocal, "HOST") {
		t.Fatalf("a list of local sessions must keep its columns:\n%s", onlyLocal)
	}
	mixed := render(local, remote, away)
	for _, want := range []string{"SESSION   HOST", "app-1     local", "vm-app-1  vm", "vm-app-2  vm"} {
		if !strings.Contains(mixed, want) {
			t.Fatalf("output is missing %q:\n%s", want, mixed)
		}
	}
	lines := strings.Split(mixed, "\n")
	for _, line := range lines {
		if strings.Contains(line, "vm-app-2") && !strings.Contains(line, "unreachable") {
			t.Fatalf("a worker on an unreachable server must read unreachable: %q", line)
		}
		if strings.Contains(line, "vm-app-2") && (strings.Contains(line, "exited") || strings.Contains(line, "terminated")) {
			t.Fatalf("a worker on an unreachable server must not read as dead: %q", line)
		}
	}
}

func TestSessionListAndGetShowTheCheckedOutBranch(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	remote := sessionDTO{
		ID: "vm-app-1", ProjectID: "app", Kind: "worker", Status: "working",
		Branch:      "orchestrator/vm-app-1/root",
		BranchState: &branchStateDTO{Branch: "orchestrator/vm-app-1/fix-clock", Commits: 2, Unpushed: 2},
		WorkerHost:  &sessionWorkerHostDTO{Name: "vm", State: "connected"},
	}
	remote.Activity.State = "active"
	var out bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetOut(&out)
	if err := writeSessionList(cmd, []sessionDTO{remote}, nil, 0, 0, 0, now); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "orchestrator/vm-app-1/fix-clock") || strings.Contains(out.String(), "/root") {
		t.Fatalf("the list must show the branch the worker has checked out:\n%s", out.String())
	}
	if got, want := formatBranchState(remote), "orchestrator/vm-app-1/fix-clock (2 commits, not pushed)"; got != want {
		t.Fatalf("formatBranchState = %q, want %q", got, want)
	}
	remote.BranchState = nil
	if got := checkedOutBranch(remote); got != "orchestrator/vm-app-1/root" {
		t.Fatalf("without an observed branch the recorded one is shown, got %q", got)
	}
}
