package controllers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	settingssvc "github.com/aoagents/agent-orchestrator/backend/internal/service/settings"
)

type autoParkSettingsService struct {
	hibernationSettingsService
	snapshot      settingssvc.Snapshot
	idleCalls     int
	pressureCalls int
}

func (s *autoParkSettingsService) SetAutoPark(_ context.Context, enabled bool, idleMinutes int) (settingssvc.Snapshot, error) {
	s.idleCalls++
	s.snapshot.AutoPark, s.snapshot.AutoParkIdleMinutes = enabled, idleMinutes
	return s.snapshot, nil
}

func (s *autoParkSettingsService) SetAutoParkPressure(_ context.Context, enabled bool) (settingssvc.Snapshot, error) {
	s.pressureCalls++
	s.snapshot.AutoParkPressure = enabled
	return s.snapshot, nil
}

func patchAutoPark(c *SettingsController, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	c.setAutoPark(w, httptest.NewRequest(http.MethodPatch, "/api/v1/settings/auto-park", strings.NewReader(body)))
	return w
}

func TestSettingsAutoParkPressureAloneKeepsTheIdleSetting(t *testing.T) {
	svc := &autoParkSettingsService{snapshot: settingssvc.Snapshot{AutoPark: true, AutoParkIdleMinutes: 15, AutoParkPressure: true}}
	c := &SettingsController{Svc: svc}
	w := patchAutoPark(c, `{"pressure":false}`)
	var got SettingsResponse
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s err=%v", w.Code, w.Body, err)
	}
	if svc.idleCalls != 0 || svc.pressureCalls != 1 || got.AutoParkPressure || !got.AutoPark || got.AutoParkIdleMinutes != 15 {
		t.Fatalf("idle calls %d, pressure calls %d, response %+v", svc.idleCalls, svc.pressureCalls, got)
	}
}

func TestSettingsAutoParkSetsAllThreeTogether(t *testing.T) {
	svc := &autoParkSettingsService{}
	c := &SettingsController{Svc: svc}
	w := patchAutoPark(c, `{"enabled":true,"idleMinutes":30,"pressure":true}`)
	var got SettingsResponse
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s err=%v", w.Code, w.Body, err)
	}
	if !got.AutoPark || got.AutoParkIdleMinutes != 30 || !got.AutoParkPressure {
		t.Fatalf("response %+v", got)
	}
}

func TestSettingsAutoParkRejectsHalfAnIdleSetting(t *testing.T) {
	svc := &autoParkSettingsService{}
	c := &SettingsController{Svc: svc}
	for _, body := range []string{`{}`, `{"enabled":true}`, `{"idleMinutes":15,"pressure":true}`} {
		if w := patchAutoPark(c, body); w.Code != http.StatusBadRequest || svc.idleCalls+svc.pressureCalls != 0 {
			t.Fatalf("body=%s status=%d calls=%d/%d", body, w.Code, svc.idleCalls, svc.pressureCalls)
		}
	}
}
