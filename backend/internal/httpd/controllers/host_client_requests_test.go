package controllers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/aoagents/agent-orchestrator/backend/internal/access"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/requestscope"
	"github.com/aoagents/agent-orchestrator/backend/internal/mobilebridge"
	"github.com/aoagents/agent-orchestrator/backend/internal/workerhost"
)

// requestBook holds sessions by request id and who placed each.
type requestBook struct {
	byRequest map[string]domain.SessionRecord
	placedBy  map[domain.SessionID]string
	lookedUp  int
	// afterRead runs once the row was read, to finish a request then.
	afterRead func()
}

func (b *requestBook) GetSessionByClientRequestID(_ context.Context, key string) (domain.SessionRecord, bool, error) {
	b.lookedUp++
	rec, ok := b.byRequest[key]
	if b.afterRead != nil {
		b.afterRead()
	}
	return rec, ok, nil
}

func (b *requestBook) DelegatingController(_ context.Context, id domain.SessionID) (string, bool, error) {
	owner, ok := b.placedBy[id]
	return owner, ok, nil
}

func (b *requestBook) SessionRetentionDays(context.Context) (int, error) { return 5, nil }

func (b *requestBook) Get(_ context.Context, id domain.SessionID) (domain.Session, error) {
	return domain.Session{SessionRecord: domain.SessionRecord{ID: id, ProjectID: "app", Kind: domain.KindWorker}}, nil
}

// Only the paired controller may ask whether a request id made a session, and
// it sees the session only when it placed it; another's is named only as
// taken, and nothing is made.
func TestOnlyThePairedControllerLooksUpItsRequests(t *testing.T) {
	const owner, token = "controller:h_controller", "fixture-account-token"
	paired := mobilebridge.Path(t.TempDir())
	if err := mobilebridge.Save(paired, mobilebridge.State{Enabled: true, AccountTokenOwner: owner, AccountTokenHash: mobilebridge.HashPassword(token)}); err != nil {
		t.Fatal(err)
	}
	account := func(ctx context.Context) context.Context {
		return requestscope.WithCredential(requestscope.WithLAN(ctx), requestscope.Credential{Kind: requestscope.CredentialAccount})
	}
	book := &requestBook{
		byRequest: map[string]domain.SessionRecord{
			"mine":   {ID: "app-1", ClientRequestCommitted: true},
			"theirs": {ID: "app-2", ClientRequestCommitted: true},
			"half":   {ID: "app-3"},
			"failed": {ID: "app-4", IsTerminated: true},
		},
		placedBy: map[domain.SessionID]string{"app-1": owner, "app-2": "controller:h_other", "app-3": owner, "app-4": owner},
	}
	for _, tc := range []struct {
		name      string
		id        string
		ctx       func(context.Context) context.Context
		bearer    string
		status    int
		exists    bool
		committed bool
		session   bool
		ended     bool
		// inProgress is a request the server is handling now.
		inProgress bool
	}{
		{name: "its own session", id: "mine", ctx: account, bearer: token, status: http.StatusOK, exists: true, committed: true, session: true},
		{name: "another controller's", id: "theirs", ctx: account, bearer: token, status: http.StatusOK, exists: true, committed: true},
		{name: "one still starting", id: "half", ctx: account, bearer: token, status: http.StatusOK, exists: true, session: true},
		{name: "an id never seen", id: "none", ctx: account, bearer: token, status: http.StatusOK},
		{name: "an id still being handled", id: "handling", ctx: account, bearer: token, status: http.StatusOK, inProgress: true},
		{name: "a start that failed there", id: "failed", ctx: account, bearer: token, status: http.StatusOK, exists: true, ended: true, session: true},
		{name: "an id too long", id: strings.Repeat("x", 129), ctx: account, bearer: token, status: http.StatusBadRequest},
		{name: "unknown credential", id: "mine", ctx: account, bearer: "other-token", status: http.StatusForbidden},
		{name: "loopback", id: "mine", ctx: func(ctx context.Context) context.Context { return ctx }, bearer: token, status: http.StatusForbidden},
		{name: "phone on the LAN", id: "mine", ctx: func(ctx context.Context) context.Context {
			return requestscope.WithCredential(requestscope.WithLAN(ctx), requestscope.Credential{Kind: requestscope.CredentialDevice, DeviceID: "phone"})
		}, bearer: token, status: http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := book.lookedUp
			inFlight := NewClientRequestsInFlight()
			defer inFlight.Hold("handling")()
			c := &HostClientRequestsController{Store: book, Sessions: book, MessageRelay: workerhost.NewMessageRelay(noDelegations{}, paired), InFlight: inFlight}
			r := chi.NewRouter()
			c.Register(r)
			req := httptest.NewRequest(http.MethodGet, "/remote-host/client-requests/"+tc.id, nil)
			req.Header.Set("Authorization", "Bearer "+tc.bearer)
			req = req.WithContext(tc.ctx(req.Context()))
			res := httptest.NewRecorder()
			r.ServeHTTP(res, req)
			if res.Code != tc.status {
				t.Fatalf("status %d, want %d: %s", res.Code, tc.status, res.Body)
			}
			if tc.status != http.StatusOK {
				if book.lookedUp != before {
					t.Fatal("a refused caller was looked up for")
				}
				return
			}
			var out ClientRequestLookupResponse
			if err := json.Unmarshal(res.Body.Bytes(), &out); err != nil {
				t.Fatal(err)
			}
			if out.Exists != tc.exists || out.Committed != tc.committed || (out.Session != nil) != tc.session || out.RetentionDays != 5 ||
				out.Ended != tc.ended || out.InProgress != tc.inProgress {
				t.Fatalf("answer %+v", out)
			}
		})
	}
}

// The lookup is a server's own route for its controller, not an action an
// access grant can be given.
func TestTheRequestLookupIsNotAGrantAction(t *testing.T) {
	if action, ok := access.ActionForRoute(http.MethodGet, "/api/v1/remote-host/client-requests/abc"); ok {
		t.Fatalf("the lookup is grant action %+v", action)
	}
}

// K6: a request that writes its row and finishes right after the row was read
// is still seen as being handled, never as neither made nor in progress.
func TestALookupNeverMissesARequestThatFinishesMeanwhile(t *testing.T) {
	const owner, token = "controller:h_controller", "fixture-account-token"
	paired := mobilebridge.Path(t.TempDir())
	if err := mobilebridge.Save(paired, mobilebridge.State{Enabled: true, AccountTokenOwner: owner, AccountTokenHash: mobilebridge.HashPassword(token)}); err != nil {
		t.Fatal(err)
	}
	inFlight := NewClientRequestsInFlight()
	release := inFlight.Hold("late")
	book := &requestBook{byRequest: map[string]domain.SessionRecord{}, placedBy: map[domain.SessionID]string{}}
	book.afterRead = func() {
		book.byRequest["late"] = domain.SessionRecord{ID: "app-9", ClientRequestCommitted: true}
		release()
	}
	c := &HostClientRequestsController{Store: book, Sessions: book, MessageRelay: workerhost.NewMessageRelay(noDelegations{}, paired), InFlight: inFlight}
	r := chi.NewRouter()
	c.Register(r)
	req := httptest.NewRequest(http.MethodGet, "/remote-host/client-requests/late", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	req = req.WithContext(requestscope.WithCredential(requestscope.WithLAN(req.Context()), requestscope.Credential{Kind: requestscope.CredentialAccount}))
	res := httptest.NewRecorder()
	r.ServeHTTP(res, req)
	var out ClientRequestLookupResponse
	if err := json.Unmarshal(res.Body.Bytes(), &out); err != nil || res.Code != http.StatusOK {
		t.Fatalf("%d %s", res.Code, res.Body)
	}
	if !out.Exists && !out.InProgress {
		t.Fatalf("a request finishing meanwhile read as neither made nor in progress: %+v", out)
	}
}
