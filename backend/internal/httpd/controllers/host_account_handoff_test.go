package controllers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/requestscope"
	"github.com/aoagents/agent-orchestrator/backend/internal/mobilebridge"
	"github.com/aoagents/agent-orchestrator/backend/internal/workerhost"
)

type recordedHandoff struct {
	controller string
	on         bool
	calls      int
}

func (r *recordedHandoff) SetControllerAccountHandoff(_ context.Context, controller string, on bool) (int64, error) {
	r.controller, r.on = controller, on
	r.calls++
	return 2, nil
}

type noDelegations struct{}

func (noDelegations) DelegatingController(context.Context, domain.SessionID) (string, bool, error) {
	return "", false, nil
}

// Only the paired controller, over the LAN with its account credential, may
// set the handoff setting of the workers it placed, and only under its own
// account: a failed lookup, an unknown credential or a host with no relay
// stores nothing, so no shared bucket is ever changed.
func TestOnlyThePairedControllerSetsItsWorkersHandoffSetting(t *testing.T) {
	const owner, token = "controller:h_controller", "fixture-account-token"
	paired := mobilebridge.Path(t.TempDir())
	if err := mobilebridge.Save(paired, mobilebridge.State{
		Enabled: true, AccountTokenOwner: owner, AccountTokenHash: mobilebridge.HashPassword(token),
	}); err != nil {
		t.Fatal(err)
	}
	broken := mobilebridge.Path(t.TempDir())
	if err := os.MkdirAll(filepath.Dir(broken), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(broken, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	account := func(ctx context.Context) context.Context {
		return requestscope.WithCredential(requestscope.WithLAN(ctx), requestscope.Credential{Kind: requestscope.CredentialAccount})
	}
	for _, tc := range []struct {
		name    string
		pairing string
		noRelay bool
		ctx     func(context.Context) context.Context
		bearer  string
		body    string
		status  int
	}{
		{name: "paired controller", pairing: paired, ctx: account, bearer: token, body: `{"enabled":false}`, status: http.StatusOK},
		{name: "no value", pairing: paired, ctx: account, bearer: token, body: `{}`, status: http.StatusBadRequest},
		{name: "unknown credential", pairing: paired, ctx: account, bearer: "other-token", body: `{"enabled":true}`, status: http.StatusForbidden},
		{name: "no bearer", pairing: paired, ctx: account, body: `{"enabled":true}`, status: http.StatusForbidden},
		{name: "lookup fails", pairing: broken, ctx: account, bearer: token, body: `{"enabled":true}`, status: http.StatusInternalServerError},
		{name: "no relay", noRelay: true, ctx: account, bearer: token, body: `{"enabled":true}`, status: http.StatusForbidden},
		{name: "loopback", pairing: paired, ctx: func(ctx context.Context) context.Context { return ctx }, bearer: token, body: `{"enabled":true}`, status: http.StatusForbidden},
		{name: "phone on the LAN", pairing: paired, ctx: func(ctx context.Context) context.Context {
			return requestscope.WithCredential(requestscope.WithLAN(ctx), requestscope.Credential{Kind: requestscope.CredentialDevice, DeviceID: "phone"})
		}, bearer: token, body: `{"enabled":true}`, status: http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &recordedHandoff{}
			changed := 0
			c := &HostAccountHandoffController{Store: store, Changed: func() { changed++ }}
			if !tc.noRelay {
				c.MessageRelay = workerhost.NewMessageRelay(noDelegations{}, tc.pairing)
			}
			r := chi.NewRouter()
			c.Register(r)
			req := httptest.NewRequest(http.MethodPut, "/remote-host/account-handoff", strings.NewReader(tc.body))
			if tc.bearer != "" {
				req.Header.Set("Authorization", "Bearer "+tc.bearer)
			}
			req = req.WithContext(tc.ctx(req.Context()))
			res := httptest.NewRecorder()
			r.ServeHTTP(res, req)
			if res.Code != tc.status {
				t.Fatalf("status %d, want %d: %s", res.Code, tc.status, res.Body.String())
			}
			stored := tc.status == http.StatusOK
			if (store.calls == 1) != stored || (changed == 1) != stored {
				t.Fatalf("stored %d, changed %d; want stored = %v", store.calls, changed, stored)
			}
			if stored && (store.on || store.controller != owner) {
				t.Fatalf("stored %+v, want off under %s only", store, owner)
			}
		})
	}
}
