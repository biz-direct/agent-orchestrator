package controllers

import (
	"context"
	"net/http"
	"strings"
	"sync"

	"github.com/go-chi/chi/v5"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apispec"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/envelope"
	"github.com/aoagents/agent-orchestrator/backend/internal/workerhost"
)

// ClientRequestStore reads which session a request id made, who placed it,
// and how long ended sessions are kept.
type ClientRequestStore interface {
	GetSessionByClientRequestID(ctx context.Context, key string) (domain.SessionRecord, bool, error)
	DelegatingController(ctx context.Context, id domain.SessionID) (string, bool, error)
	SessionRetentionDays(ctx context.Context) (int, error)
}

// ClientRequestsInFlight counts the session requests a controller placed
// that this server is handling now, by request id: one may yet make a session
// before its row exists.
type ClientRequestsInFlight struct {
	mu  sync.Mutex
	ids map[string]int
}

// NewClientRequestsInFlight makes an empty tracker.
func NewClientRequestsInFlight() *ClientRequestsInFlight {
	return &ClientRequestsInFlight{ids: map[string]int{}}
}

// Hold marks id as handled until the returned release is called.
func (f *ClientRequestsInFlight) Hold(id string) func() {
	f.mu.Lock()
	f.ids[id]++
	f.mu.Unlock()
	return func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.ids[id]--
		if f.ids[id] <= 0 {
			delete(f.ids, id)
		}
	}
}

// Has reports a request with id being handled now.
func (f *ClientRequestsInFlight) Has(id string) bool {
	if f == nil {
		return false
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.ids[id] > 0
}

// HostClientRequestsController lets the controller that sent a session
// request ask whether it made a session here, without making one.
type HostClientRequestsController struct {
	Store    ClientRequestStore
	Sessions interface {
		Get(context.Context, domain.SessionID) (domain.Session, error)
	}
	MessageRelay *workerhost.MessageRelay
	HostID       string
	// InFlight is shared with the sessions controller, which holds each
	// placed request while it handles it.
	InFlight *ClientRequestsInFlight
}

// ClientRequestIDParam names a session request id.
type ClientRequestIDParam struct {
	ClientRequestID string `path:"clientRequestId" description:"The clientRequestId the session request carried."`
}

// ClientRequestLookupResponse says whether a request id made a session here.
type ClientRequestLookupResponse struct {
	Exists        bool         `json:"exists" description:"A session holds the request id."`
	Committed     bool         `json:"committed" description:"Its start finished."`
	Ended         bool         `json:"ended" description:"That session ended."`
	InProgress    bool         `json:"inProgress" description:"A request with this id is being handled now and may yet make a session."`
	Session       *SessionView `json:"session,omitempty" description:"The session, when the caller placed it."`
	RetentionDays int          `json:"retentionDays" description:"Days an ended session's request id is kept; 0 keeps it."`
}

// Register mounts the route.
func (c *HostClientRequestsController) Register(r chi.Router) {
	r.Get("/remote-host/client-requests/{clientRequestId}", c.lookup)
}

func (c *HostClientRequestsController) lookup(w http.ResponseWriter, r *http.Request) {
	if c.Store == nil || c.Sessions == nil {
		apispec.NotImplemented(w, r, "GET", "/api/v1/remote-host/client-requests/{clientRequestId}")
		return
	}
	owner, err := controllerAccount(r, c.MessageRelay)
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	if owner == "" {
		envelope.WriteAPIError(w, r, http.StatusForbidden, "forbidden", "WORKER_HOST_CONTROLLER_REQUIRED", "Only the paired worker-host controller can look up the sessions it requested", nil)
		return
	}
	id := strings.TrimSpace(chi.URLParam(r, "clientRequestId"))
	if id == "" || len(id) > 128 {
		envelope.WriteAPIError(w, r, http.StatusBadRequest, "bad_request", "CLIENT_REQUEST_ID_INVALID", "A clientRequestId of at most 128 characters is required", nil)
		return
	}
	days, err := c.Store.SessionRetentionDays(r.Context())
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	// Read what is being handled before the row: a request that writes its
	// row and finishes between the two reads is then seen as one or the
	// other, never as neither.
	inProgress := c.InFlight.Has(id)
	rec, found, err := c.Store.GetSessionByClientRequestID(r.Context(), id)
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	out := ClientRequestLookupResponse{
		Exists: found, Committed: found && rec.ClientRequestCommitted, Ended: found && rec.IsTerminated,
		InProgress: inProgress, RetentionDays: days,
	}
	if found {
		placedBy, ok, err := c.Store.DelegatingController(r.Context(), rec.ID)
		if err != nil {
			envelope.WriteError(w, r, err)
			return
		}
		// Another controller's session is named only as taken.
		if ok && placedBy == owner {
			sess, err := c.Sessions.Get(r.Context(), rec.ID)
			if err != nil {
				envelope.WriteError(w, r, err)
				return
			}
			view := sessionView(r, c.HostID, sess)
			out.Session = &view
		}
	}
	envelope.WriteJSON(w, http.StatusOK, out)
}
