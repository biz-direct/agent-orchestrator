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
