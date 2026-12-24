package httpd

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/access"
	"github.com/aoagents/agent-orchestrator/backend/internal/caller"
	"github.com/aoagents/agent-orchestrator/backend/internal/config"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/service/masterchief"
	sessionsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/session"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/sqlitetest"
)

type noOrchestrators struct{}

func (noOrchestrators) List(context.Context, sessionsvc.ListFilter) ([]domain.Session, error) {
	return nil, nil
}

func TestMasterChiefIsOnlyForThisComputersUnscopedCallers(t *testing.T) {
	registry, err := access.LoadRegistry(access.TokensPath(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	grant, err := access.NewGrant(access.LevelManage, nil, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	_, token, err := registry.Create("bot", grant, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	svc := masterchief.New(masterchief.Deps{Store: sqlitetest.MustOpen(t), Sessions: noOrchestrators{}})
	router := NewRouterWithControl(config.Config{AllowedOrigins: []string{"app://renderer"}}, nil, nil,
		APIDeps{MasterChief: svc, Access: registry}, ControlDeps{})

	type call struct {
		name, method, path, body string
		headers                  map[string]string
		status                   int
		code, reason             string
	}
	for _, c := range []call{
		{name: "local native read", method: http.MethodGet, path: "/api/v1/masterchief", status: http.StatusOK},
		{name: "desktop read", method: http.MethodGet, path: "/api/v1/masterchief", headers: map[string]string{"Origin": "app://renderer"}, status: http.StatusOK},
		{name: "other origin", method: http.MethodGet, path: "/api/v1/masterchief", headers: map[string]string{"Origin": "http://127.0.0.1:5555"}, status: http.StatusForbidden, code: "ORIGIN_FORBIDDEN"},
		{name: "agent token", method: http.MethodGet, path: "/api/v1/masterchief", headers: map[string]string{"Authorization": "Bearer " + token}, status: http.StatusForbidden, code: "GRANT_REFUSED", reason: "not_in_catalog"},
		{name: "agent caller", method: http.MethodGet, path: "/api/v1/masterchief", headers: map[string]string{caller.Header: "api-1"}, status: http.StatusForbidden, code: "MASTERCHIEF_DENIED", reason: "agent_caller"},
		{name: "inspect while off", method: http.MethodGet, path: "/api/v1/masterchief/availability", status: http.StatusForbidden, code: "MASTERCHIEF_DENIED", reason: "not_active"},
		{name: "authority in body", method: http.MethodPut, path: "/api/v1/masterchief", body: `{"active":true,"expectedVersion":0,"role":"owner"}`, status: http.StatusBadRequest, code: "INVALID_MASTERCHIEF_REQUEST"},
		{name: "activate", method: http.MethodPut, path: "/api/v1/masterchief", body: `{"active":true,"expectedVersion":0}`, status: http.StatusOK},
		{name: "agent token after activation", method: http.MethodGet, path: "/api/v1/masterchief/availability", headers: map[string]string{"Authorization": "Bearer " + token}, status: http.StatusForbidden, code: "GRANT_REFUSED", reason: "not_in_catalog"},
		{name: "inspect", method: http.MethodGet, path: "/api/v1/masterchief/availability?limit=5", status: http.StatusOK},
		{name: "briefing", method: http.MethodGet, path: "/api/v1/masterchief/briefing", status: http.StatusOK},
		{name: "inbox", method: http.MethodGet, path: "/api/v1/masterchief/inbox", status: http.StatusOK},
		{name: "source", method: http.MethodGet, path: "/api/v1/masterchief/sources/s-1", status: http.StatusOK},
		{name: "agent token briefing", method: http.MethodGet, path: "/api/v1/masterchief/briefing", headers: map[string]string{"Authorization": "Bearer " + token}, status: http.StatusForbidden, code: "GRANT_REFUSED", reason: "not_in_catalog"},
		{name: "agent caller inbox", method: http.MethodGet, path: "/api/v1/masterchief/inbox", headers: map[string]string{caller.Header: "api-1"}, status: http.StatusForbidden, code: "MASTERCHIEF_DENIED", reason: "agent_caller"},
		{name: "agent caller handles item", method: http.MethodPut, path: "/api/v1/masterchief/inbox/x", body: `{"action":"acknowledge","expectedVersion":1}`, headers: map[string]string{caller.Header: "api-1"}, status: http.StatusForbidden, code: "MASTERCHIEF_DENIED", reason: "agent_caller"},
		{name: "unknown item", method: http.MethodPut, path: "/api/v1/masterchief/inbox/x", body: `{"action":"acknowledge","expectedVersion":1}`, status: http.StatusNotFound, code: "MASTERCHIEF_INBOX_ITEM_NOT_FOUND"},
		{name: "approval in body", method: http.MethodPut, path: "/api/v1/masterchief/inbox/x", body: `{"action":"acknowledge","expectedVersion":1,"approve":true}`, status: http.StatusBadRequest, code: "INVALID_MASTERCHIEF_REQUEST"},
		{name: "capacity", method: http.MethodGet, path: "/api/v1/masterchief/capacity", status: http.StatusOK},
		{name: "agent token capacity", method: http.MethodGet, path: "/api/v1/masterchief/capacity", headers: map[string]string{"Authorization": "Bearer " + token}, status: http.StatusForbidden, code: "GRANT_REFUSED", reason: "not_in_catalog"},
		{name: "agent caller sets capacity", method: http.MethodPut, path: "/api/v1/masterchief/capacity", body: `{"expectedVersion":0,"maxConcurrent":3,"windowUnits":20,"windowMinutes":60}`, headers: map[string]string{caller.Header: "api-1"}, status: http.StatusForbidden, code: "MASTERCHIEF_DENIED", reason: "agent_caller"},
		{name: "unknown thread", method: http.MethodPost, path: "/api/v1/masterchief/threads/x/messages", body: `{"clientKey":"desktop:abcdefgh","text":"hi"}`, status: http.StatusNotFound, code: "MASTERCHIEF_THREAD_NOT_FOUND"},
		{name: "agent caller writes", method: http.MethodPost, path: "/api/v1/masterchief/threads/x/messages", body: `{"clientKey":"desktop:abcdefgh","text":"hi"}`, headers: map[string]string{caller.Header: "api-1"}, status: http.StatusForbidden, code: "MASTERCHIEF_DENIED", reason: "agent_caller"},
		{name: "agent token reads thread", method: http.MethodGet, path: "/api/v1/masterchief/threads/x/messages", headers: map[string]string{"Authorization": "Bearer " + token}, status: http.StatusForbidden, code: "GRANT_REFUSED", reason: "not_in_catalog"},
		{name: "agent caller asks", method: http.MethodPost, path: "/api/v1/masterchief/requests", body: `{"clientKey":"desktop:abcdefgh","messageId":"m"}`, headers: map[string]string{caller.Header: "api-1"}, status: http.StatusForbidden, code: "MASTERCHIEF_DENIED", reason: "agent_caller"},
		{name: "agent token asks", method: http.MethodPost, path: "/api/v1/masterchief/requests", body: `{"clientKey":"desktop:abcdefgh","messageId":"m"}`, headers: map[string]string{"Authorization": "Bearer " + token}, status: http.StatusForbidden, code: "GRANT_REFUSED", reason: "not_in_catalog"},
		{name: "agent caller consents", method: http.MethodPut, path: "/api/v1/masterchief/chair", body: `{"expectedVersion":0,"consent":true}`, headers: map[string]string{caller.Header: "api-1"}, status: http.StatusForbidden, code: "MASTERCHIEF_DENIED", reason: "agent_caller"},
		{name: "agent caller runs the self-test", method: http.MethodPost, path: "/api/v1/masterchief/chair/self-test", headers: map[string]string{caller.Header: "api-1"}, status: http.StatusForbidden, code: "MASTERCHIEF_DENIED", reason: "agent_caller"},
		{name: "agent token reads setup", method: http.MethodGet, path: "/api/v1/masterchief/setup", headers: map[string]string{"Authorization": "Bearer " + token}, status: http.StatusForbidden, code: "GRANT_REFUSED", reason: "not_in_catalog"},
		{name: "tool grant in chair body", method: http.MethodPut, path: "/api/v1/masterchief/chair", body: `{"expectedVersion":0,"consent":true,"tools":["Bash"]}`, status: http.StatusBadRequest, code: "INVALID_MASTERCHIEF_REQUEST"},
		{name: "unknown request", method: http.MethodPost, path: "/api/v1/masterchief/requests/x/cancel", status: http.StatusNotFound, code: "MASTERCHIEF_REQUEST_NOT_FOUND"},
		{name: "dispatch in message body", method: http.MethodPost, path: "/api/v1/masterchief/threads/x/messages", body: `{"clientKey":"desktop:abcdefgh","text":"hi","targets":["p-1"]}`, status: http.StatusBadRequest, code: "INVALID_MASTERCHIEF_REQUEST"},
	} {
		req := httptest.NewRequest(c.method, c.path, strings.NewReader(c.body))
		for k, v := range c.headers {
			req.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		var body struct {
			Code      string         `json:"code"`
			RequestID string         `json:"requestId"`
			Details   map[string]any `json:"details"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &body)
		reason, _ := body.Details["reason"].(string)
		if w.Code != c.status || body.Code != c.code || reason != c.reason {
			t.Errorf("%s: %d %s/%s, want %d %s/%s (%s)", c.name, w.Code, body.Code, reason, c.status, c.code, c.reason, w.Body.String())
		}
		if c.code == "MASTERCHIEF_DENIED" && body.RequestID == "" {
			t.Errorf("%s: a denial must carry a request id", c.name)
		}
	}

	for _, path := range []string{"/api/v1/masterchief", "/api/v1/masterchief/availability", "/api/v1/masterchief/briefing", "/api/v1/masterchief/inbox", "/api/v1/masterchief/capacity", "/api/v1/masterchief/threads/x/messages", "/api/v1/masterchief/setup", "/api/v1/masterchief/chair", "/api/v1/masterchief/requests"} {
		w := httptest.NewRecorder()
		lanControlBlock(router).ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != http.StatusNotFound {
			t.Errorf("LAN %s = %d, want 404 as if unmounted", path, w.Code)
		}
	}
}
