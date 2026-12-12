package store_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

func TestRemoteWorkerSharedAcrossHostsIsAmbiguous(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	for _, name := range []string{"vm1", "vm2"} {
		if err := s.InsertWorkerHost(ctx, domain.WorkerHost{Name: name, URL: "http://" + name, HostID: "h_" + name, Settings: domain.DefaultWorkerHostSettings(), AddedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	add := func(host, id string) {
		t.Helper()
		if err := s.AddRemoteWorker(ctx, domain.RemoteWorker{Host: host, SessionID: id, RemoteProjectID: "app", LocalProjectID: "app", CreatedAt: time.Now()}); err != nil {
			t.Fatalf("add %s/%s: %v", host, id, err)
		}
	}
	add("vm1", "app-1")
	add("vm2", "app-1")
	add("vm1", "vm1-app-1")

	if _, ok, err := s.GetMirroredRemoteWorker(ctx, "app-1"); ok || !errors.Is(err, domain.ErrRemoteWorkerAmbiguous) {
		t.Fatalf("an id two hosts share names no single worker: ok=%v err=%v", ok, err)
	}
	if w, ok, err := s.GetMirroredRemoteWorker(ctx, "vm1-app-1"); err != nil || !ok || w.Host != "vm1" {
		t.Fatalf("a unique id is found: %+v %v %v", w, ok, err)
	}
	if _, ok, err := s.GetMirroredRemoteWorker(ctx, "nope-1"); err != nil || ok {
		t.Fatalf("an unknown id is not remote: %v %v", ok, err)
	}

	if err := s.AddWorkerHostProject(ctx, domain.WorkerHostProject{Host: "vm1", LocalProjectID: "app", RemoteProjectID: "app"}); err != nil {
		t.Fatal(err)
	}
	if err := s.RelinkWorkerHostProject(ctx, domain.WorkerHostProject{Host: "vm1", LocalProjectID: "app", RemoteProjectID: "vm1-app"}); err != nil {
		t.Fatal(err)
	}
	links, err := s.ListWorkerHostProjects(ctx)
	if err != nil || len(links) != 1 || links[0].RemoteProjectID != "vm1-app" {
		t.Fatalf("the link must point at the renamed project: %+v %v", links, err)
	}
}

func TestWorkerHostAutoUpdateIsOffByDefaultAndRoundTrips(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	if err := s.InsertWorkerHost(ctx, domain.WorkerHost{Name: "vm", URL: "http://vm", HostID: "h_vm", Settings: domain.DefaultWorkerHostSettings(), AddedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if on, err := s.WorkerHostAutoUpdateDefault(ctx); err != nil || on {
		t.Fatalf("global default = %v, %v; want off", on, err)
	}
	host, _, _ := s.GetWorkerHost(ctx, "vm")
	if host.AutoUpdate != nil || host.LastUpdatedAt != nil {
		t.Fatalf("a new host has a choice or an update: %+v", host)
	}
	on := true
	at := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	if err := s.SetWorkerHostAutoUpdateDefault(ctx, true); err != nil {
		t.Fatal(err)
	}
	if err := s.SetWorkerHostAutoUpdate(ctx, "vm", &on); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordWorkerHostUpdated(ctx, "vm", "0.3.4", at); err != nil {
		t.Fatal(err)
	}
	host, _, _ = s.GetWorkerHost(ctx, "vm")
	if host.AutoUpdate == nil || !*host.AutoUpdate || host.LastUpdatedTo != "0.3.4" || host.LastUpdatedAt == nil || !host.LastUpdatedAt.Equal(at) {
		t.Fatalf("host = %+v", host)
	}
	if on, err := s.WorkerHostAutoUpdateDefault(ctx); err != nil || !on {
		t.Fatalf("global default = %v, %v; want on", on, err)
	}
	if err := s.SetWorkerHostAutoUpdate(ctx, "vm", nil); err != nil {
		t.Fatal(err)
	}
	if host, _, _ = s.GetWorkerHost(ctx, "vm"); host.AutoUpdate != nil {
		t.Fatalf("clearing the choice left %v", *host.AutoUpdate)
	}
}
