package controllers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/requestscope"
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

// Only the paired controller, over the LAN with the account credential, may
// set the handoff setting of the workers it placed; it reaches only the
// sessions recorded under that controller.
func TestOnlyThePairedControllerSetsItsWorkersHandoffSetting(t *testing.T) {
	controller := func(ctx context.Context) context.Context {
		return requestscope.WithCredential(requestscope.WithLAN(ctx), requestscope.Credential{Kind: requestscope.CredentialAccount})
	}
	for _, tc := range []struct {
		name   string
		ctx    func(context.Context) context.Context
		body   string
		status int
	}{
		{name: "paired controller", ctx: controller, body: `{"enabled":false}`, status: http.StatusOK},
		{name: "no value", ctx: controller, body: `{}`, status: http.StatusBadRequest},
		{name: "loopback", ctx: func(ctx context.Context) context.Context { return ctx }, body: `{"enabled":true}`, status: http.StatusForbidden},
		{name: "phone on the LAN", ctx: func(ctx context.Context) context.Context {
			return requestscope.WithCredential(requestscope.WithLAN(ctx), requestscope.Credential{Kind: requestscope.CredentialDevice, DeviceID: "phone"})
		}, body: `{"enabled":true}`, status: http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &recordedHandoff{}
			changed := 0
			c := &HostAccountHandoffController{Store: store, Changed: func() { changed++ }}
			r := chi.NewRouter()
			c.Register(r)
			req := httptest.NewRequest(http.MethodPut, "/remote-host/account-handoff", strings.NewReader(tc.body))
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
			if stored && (store.on || store.controller != "") {
				t.Fatalf("stored %+v, want off for this host's relay-less controller", store)
			}
		})
	}
}
