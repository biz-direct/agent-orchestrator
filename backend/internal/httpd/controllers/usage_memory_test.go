package controllers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/procmem"
)

type fakeSessionMemory struct {
	system    domain.SystemMemory
	systemErr error
}

func (f fakeSessionMemory) ListMemory(context.Context, domain.ProjectID) ([]domain.SessionMemory, error) {
	return nil, nil
}

func (f fakeSessionMemory) SystemMemory(context.Context) (domain.SystemMemory, error) {
	return f.system, f.systemErr
}

func (f fakeSessionMemory) AppMemory(context.Context) (domain.AppMemory, error) {
	return domain.AppMemory{}, procmem.ErrUnsupported
}

func listMemory(t *testing.T, mem SessionMemoryService) ListSessionMemoryResponse {
	t.Helper()
	r := chi.NewRouter()
	(&UsageController{Memory: mem}).Register(r)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/usage/sessions/memory", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body)
	}
	var got ListSessionMemoryResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	return got
}

// The host readings `ao session top` shows come from this route: the level
// is judged on the server with the board light's cut-offs, and the swap rate
// says whether it was measured.
func TestMemoryRouteReportsHostLoadWithPressureLevel(t *testing.T) {
	got := listMemory(t, fakeSessionMemory{system: domain.SystemMemory{
		TotalBytes: 32 << 30, AvailableBytes: 6 << 30, SwapUsedBytes: 1 << 30, SwapTotalBytes: 4 << 30,
		SwapBytesPerSec: 2 << 20, SwapMeasured: true, CPUCount: 10, Load1: 5,
		PressureRaw: 4, PressureSource: procmem.PressureSourceMemoryStatus,
	}})
	sys := got.System
	if sys == nil {
		t.Fatal("system reading missing")
	}
	if sys.PressureLevel != "critical" || sys.PressureSource != "memorystatus" || sys.PressureRaw != 4 {
		t.Fatalf("pressure = %q/%q/%v, want critical/memorystatus/4", sys.PressureLevel, sys.PressureSource, sys.PressureRaw)
	}
	if sys.TotalBytes != 32<<30 || sys.AvailableBytes != 6<<30 || sys.CPUCount != 10 || sys.Load1 != 5 {
		t.Fatalf("memory or load wrong: %+v", sys)
	}
	if !sys.SwapMeasured || sys.SwapBytesPerSec != 2<<20 {
		t.Fatalf("swap = %v measured=%v", sys.SwapBytesPerSec, sys.SwapMeasured)
	}
}

// A host the platform can't read leaves the system block out rather than
// failing the per-session list.
func TestMemoryRouteOmitsHostWhereUnsupported(t *testing.T) {
	if got := listMemory(t, fakeSessionMemory{systemErr: procmem.ErrUnsupported}); got.System != nil {
		t.Fatalf("system = %+v, want omitted", got.System)
	}
}
