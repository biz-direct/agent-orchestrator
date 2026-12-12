package controllers_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/config"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/controllers"
)

// pressureSessionService parks the given workers, or warns, before a spawn.
type pressureSessionService struct {
	*fakeSessionService
	parked  []domain.SessionID
	warning string
	calls   int
}

func (s *pressureSessionService) RelievePressureForSpawn(context.Context) ([]domain.SessionID, string) {
	s.calls++
	return s.parked, s.warning
}

func spawnUnderPressure(t *testing.T, svc *pressureSessionService) controllers.SpawnSessionResponse {
	t.Helper()
	srv := httptest.NewServer(httpd.NewRouterWithControl(config.Config{}, slog.New(slog.NewTextHandler(io.Discard, nil)), nil, httpd.APIDeps{Sessions: svc}, httpd.ControlDeps{}))
	t.Cleanup(srv.Close)
	body, status, _ := doRequest(t, srv, "POST", "/api/v1/sessions", `{"projectId":"ao","harness":"codex","displayName":"Fix"}`)
	if status != http.StatusCreated {
		t.Fatalf("status %d: %s", status, body)
	}
	var resp controllers.SpawnSessionResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatal(err)
	}
	if svc.calls != 1 || svc.lastSpawn.ProjectID != "ao" {
		t.Fatalf("relief calls %d, spawned %+v", svc.calls, svc.lastSpawn)
	}
	return resp
}

func TestSpawnUnderPressureListsTheWorkersItParked(t *testing.T) {
	resp := spawnUnderPressure(t, &pressureSessionService{fakeSessionService: newFakeSessionService(), parked: []domain.SessionID{"ao-2", "ao-3"}})
	if resp.Pressure == nil || !slices.Equal(resp.Pressure.Parked, []string{"ao-2", "ao-3"}) || resp.Pressure.Warning != "" {
		t.Fatalf("pressure = %+v, want parked ao-2, ao-3", resp.Pressure)
	}
}

func TestSpawnUnderPressureWithNothingToParkStillSpawnsAndWarns(t *testing.T) {
	resp := spawnUnderPressure(t, &pressureSessionService{fakeSessionService: newFakeSessionService(), warning: "memory pressure is critical"})
	if resp.Pressure == nil || len(resp.Pressure.Parked) != 0 || resp.Pressure.Warning == "" {
		t.Fatalf("pressure = %+v, want a warning and no parks", resp.Pressure)
	}
}

func TestSpawnWithoutPressureHasNoPressureField(t *testing.T) {
	resp := spawnUnderPressure(t, &pressureSessionService{fakeSessionService: newFakeSessionService()})
	if resp.Pressure != nil {
		t.Fatalf("pressure = %+v, want none", resp.Pressure)
	}
}
