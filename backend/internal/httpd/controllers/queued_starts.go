package controllers

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"maps"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"

	"github.com/aoagents/agent-orchestrator/backend/internal/access"
	"github.com/aoagents/agent-orchestrator/backend/internal/accountusage"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apispec"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/envelope"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/service/pipelineruns"
	queuedstartsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/queuedstart"
	sessionsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/session"
	"github.com/aoagents/agent-orchestrator/backend/internal/workerhost"
)

// QueuedStartsService keeps the starts that wait for an account with room.
type QueuedStartsService interface {
	Queue(ctx context.Context, in queuedstartsvc.QueueInput) (domain.QueuedStart, error)
	List(ctx context.Context, project domain.ProjectID) ([]domain.QueuedStart, error)
	Cancel(ctx context.Context, id string) (domain.QueuedStart, error)
	Dismiss(ctx context.Context, id string) error
	ForClientRequest(ctx context.Context, clientRequestID, hash string) (domain.QueuedStart, bool, error)
}

// QueuedStartResponse answers a start that was queued instead of made: 202.
type QueuedStartResponse struct {
	QueuedStart domain.QueuedStart `json:"queuedStart"`
}

// QueuedStartsResponse lists queued starts.
type QueuedStartsResponse struct {
	QueuedStarts []domain.QueuedStart `json:"queuedStarts"`
}

// ListQueuedStartsQuery filters the list.
type ListQueuedStartsQuery struct {
	ProjectID string `query:"projectId,omitempty" description:"Project id filter."`
}

// QueuedStartIDParam names a queued start.
type QueuedStartIDParam struct {
	QueuedStartID string `path:"queuedStartId" description:"Queued start identifier."`
}

// QueuedStartsController lists, cancels and dismisses queued starts.
type QueuedStartsController struct {
	Svc QueuedStartsService
}

// Register mounts the queued-start routes.
func (c *QueuedStartsController) Register(r chi.Router) {
	r.Get("/queued-starts", c.list)
	r.Post("/queued-starts/{queuedStartId}/cancel", c.cancel)
	r.Delete("/queued-starts/{queuedStartId}", c.dismiss)
}

func (c *QueuedStartsController) list(w http.ResponseWriter, r *http.Request) {
	if c.Svc == nil {
		apispec.NotImplemented(w, r, "GET", "/api/v1/queued-starts")
		return
	}
	starts, err := c.Svc.List(r.Context(), domain.ProjectID(strings.TrimSpace(r.URL.Query().Get("projectId"))))
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	for i := range starts {
		starts[i] = shownQueuedStart(starts[i])
	}
	envelope.WriteJSON(w, http.StatusOK, QueuedStartsResponse{QueuedStarts: starts})
}

func (c *QueuedStartsController) cancel(w http.ResponseWriter, r *http.Request) {
	if c.Svc == nil {
		apispec.NotImplemented(w, r, "POST", "/api/v1/queued-starts/{queuedStartId}/cancel")
		return
	}
	q, err := c.Svc.Cancel(r.Context(), strings.TrimSpace(chi.URLParam(r, "queuedStartId")))
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusOK, QueuedStartResponse{QueuedStart: shownQueuedStart(q)})
}

func (c *QueuedStartsController) dismiss(w http.ResponseWriter, r *http.Request) {
	if c.Svc == nil {
		apispec.NotImplemented(w, r, "DELETE", "/api/v1/queued-starts/{queuedStartId}")
		return
	}
	if err := c.Svc.Dismiss(r.Context(), strings.TrimSpace(chi.URLParam(r, "queuedStartId"))); err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// queueableTarget reports a start that may wait for an account with room:
// one that runs here, on an account Smart Routing picks, not one chosen by
// hand. A start on a server queues through its own refusal (queueOnServer).
func queueableTarget(workerHost, accountID string) bool {
	host := strings.TrimSpace(workerHost)
	return (host == "" || host == "local") && strings.TrimSpace(accountID) == ""
}

// namesServer reports a request that names one server, which its start
// never leaves.
func namesServer(workerHost string) bool {
	host := strings.TrimSpace(workerHost)
	return host != "" && host != LocalWorkerHost && host != workerhost.RunsOnPool
}

// offerQueue answers a server start refused because every account there is
// used up, by a request that did not ask to wait, with that refusal marked
// as one it may wait out: asked again with queueUntilReset, it begins by
// itself once an account there has room.
func (c *SessionsController) offerQueue(w http.ResponseWriter, r *http.Request, refusal error) bool {
	usedUp, resetsAt := serverUsedUp(refusal)
	var api *apierr.Error
	// A caller with a grant cannot queue a start, so it is not offered one.
	if !usedUp || !errors.As(refusal, &api) || access.CallerFrom(r.Context()).Grant != nil {
		return false
	}
	offered := *api
	offered.Details = maps.Clone(api.Details)
	offered.Details["queueable"] = true
	if resetsAt != nil {
		offered.Details["resetsAt"] = resetsAt.UTC().Format(time.RFC3339)
	}
	offered.Message = strings.TrimSpace(api.Message) + " Or queue it to start by itself when an account there has room."
	envelope.WriteError(w, r, &offered)
	return true
}

// serverUsedUp reads a server start's refusal because every account there is
// used up, with the earliest reset the server named.
func serverUsedUp(refusal error) (bool, *time.Time) {
	var api *apierr.Error
	if !errors.As(refusal, &api) || api.Code != accountusage.Code {
		return false, nil
	}
	if all, _ := api.Details["allExhausted"].(bool); !all {
		return false, nil
	}
	switch at := api.Details["earliestResetAt"].(type) {
	case time.Time:
		return true, &at
	case string:
		if t, err := time.Parse(time.RFC3339Nano, at); err == nil {
			return true, &t
		}
	}
	return true, nil
}

// shownQueuedStart leaves out what only the daemon uses: the held upload ids,
// the caller's request id and its fingerprint, and the calling session.
func shownQueuedStart(q domain.QueuedStart) domain.QueuedStart {
	q.Uploads, q.ClientRequestID, q.ClientRequestHash, q.CallerSessionID = nil, "", "", ""
	if q.SentTo != nil {
		sent := *q.SentTo
		sent.Body, sent.HostID = nil, ""
		q.SentTo = &sent
	}
	return q
}

// answerQueuedRequest answers a repeated request whose id a queued start
// holds, so a client that lost the 202 never makes a second worker: the
// queued start while it waits or after it ended, its session once it
// started. It returns false when no queued start holds the id.
func (c *SessionsController) answerQueuedRequest(w http.ResponseWriter, r *http.Request, kind domain.QueuedStartKind, clientRequestID, hash string) bool {
	if c.QueuedStarts == nil || clientRequestID == "" {
		return false
	}
	q, found, err := c.QueuedStarts.ForClientRequest(r.Context(), clientRequestID, hash)
	if err != nil {
		envelope.WriteError(w, r, err)
		return true
	}
	if !found {
		return false
	}
	if q.State == domain.QueuedStartStarted && q.SessionID != "" {
		if kind == domain.QueuedStartDelegate {
			envelope.WriteJSON(w, http.StatusAccepted, DelegateTaskResponse{OK: true, WorkerID: q.SessionID})
			return true
		}
		sess, err := c.Svc.Get(r.Context(), q.SessionID)
		if err != nil {
			envelope.WriteError(w, r, err)
			return true
		}
		envelope.WriteJSON(w, http.StatusCreated, SpawnSessionResponse{Session: sessionView(r, c.HostID, sess)})
		return true
	}
	writeQueuedStart(w, kind, q)
	return true
}

// queuedRequestFingerprint is the fingerprint a queued start keeps of the
// request as it was sent, before placement or pipeline checks change it:
// without its id, the queueUntilReset flag, or (for a new task) the dialog's
// prepared worktree, which a queued start never uses. Empty without an id.
func queuedRequestFingerprint(route string, request any) string {
	switch in := request.(type) {
	case SpawnSessionRequest:
		if in.ClientRequestID == "" {
			return ""
		}
		in.ClientRequestID, in.QueueUntilReset = "", false
		return clientRequestFingerprint("queued-"+route, in, nil)
	case DelegateTaskRequest:
		if in.ClientRequestID == "" {
			return ""
		}
		in.ClientRequestID, in.QueueUntilReset, in.TaskPreparation = "", false, ""
		return clientRequestFingerprint("queued-"+route, in, nil)
	}
	return ""
}

// writeQueuedStart answers 202 with a queued start.
func writeQueuedStart(w http.ResponseWriter, kind domain.QueuedStartKind, q domain.QueuedStart) {
	q = shownQueuedStart(q)
	if kind == domain.QueuedStartDelegate {
		// The desktop's new task already answers 202: it says the task was
		// queued instead of naming a worker.
		envelope.WriteJSON(w, http.StatusAccepted, DelegateTaskResponse{OK: true, QueuedStart: &q})
		return
	}
	envelope.WriteJSON(w, http.StatusAccepted, QueuedStartResponse{QueuedStart: q})
}

// queuedRequest is what a refused start needs to be kept.
type queuedRequest struct {
	kind            domain.QueuedStartKind
	project         domain.ProjectID
	clientRequestID string
	// hash fingerprints the request, without its id and queueUntilReset.
	hash   string
	parent domain.SessionID
	// admit, when set, refuses a request its caller could not start: routing
	// refused it before the spawn's own approval checks ran.
	admit       func(context.Context) error
	issue       domain.IssueID
	tracker     domain.TrackerProvider
	displayName string
	category    string
	brief       string
	// kindOK is false for a start that may not wait: not a worker's, or on
	// an account chosen by hand.
	kindOK bool
	// server is where a start refused on a server waits for: the server or
	// workerhost.RunsOnPool; serverNamed when the request named it.
	server      string
	serverNamed bool
	attachments []AttachmentInput
	// encode stores the request with files naming the held uploads, its own
	// request id dropped (the replay uses the queued start's), and nothing
	// tied to this one request (a prepared worktree, async).
	encode func(files []AttachmentInput) ([]byte, error)
}

// queueRefusedStart keeps a start that Smart Routing refused because every
// eligible account is used up, when the request asked for it
// (queueUntilReset): it answers 202 with the queued start and returns true.
// Any other refusal returns false, and the caller writes it as usual.
func (c *SessionsController) queueRefusedStart(w http.ResponseWriter, r *http.Request, refusal error, in queuedRequest) bool {
	var api *apierr.Error
	if c.QueuedStarts == nil || !errors.As(refusal, &api) || in.project == "" || !in.kindOK {
		return false
	}
	var decision domain.RoutePreviewResult
	usedUpThere, resetsAt := false, (*time.Time)(nil)
	if in.server != "" {
		if usedUpThere, resetsAt = serverUsedUp(refusal); !usedUpThere {
			return false
		}
	} else {
		d, ok := api.Details["routingDecision"].(domain.RoutePreviewResult)
		if api.Code != "ROUTING_MANUAL_CHOICE_REQUIRED" || !ok || !d.AllUsedUp() {
			return false
		}
		decision = d
	}
	// A caller with a grant cannot list or cancel queued starts (those
	// routes are not in the grant catalog), so it may not leave one waiting.
	who := access.CallerFrom(r.Context())
	if who.Grant != nil {
		envelope.WriteError(w, r, apierr.Conflict("QUEUED_START_NOT_ALLOWED",
			"A caller with a grant cannot queue a start, because it could not see or cancel it. Start the task from the desktop, or with a harness, model or account of your choice.", nil))
		return true
	}
	if in.admit != nil {
		if err := in.admit(r.Context()); err != nil {
			envelope.WriteError(w, r, err)
			return true
		}
	}
	parent, callerSession := in.parent, domain.SessionID("")
	if who.Kind == access.CallerSession {
		callerSession = domain.SessionID(who.ID)
		if parent == "" {
			parent = callerSession
		}
	}
	if referencesStagedAttachments(in.brief) {
		envelope.WriteError(w, r, apierr.Conflict("QUEUED_START_STAGED_FILES",
			"This task's brief points at files staged in a prepared worktree, which a start that waits cannot keep. Attach the files instead, or start it now with a harness, model or account of your choice.", nil))
		return true
	}
	files, uploads, err := c.uploadsFor(r.Context(), in.attachments)
	if err != nil {
		envelope.WriteError(w, r, apierr.Conflict("QUEUED_START_FILES_GONE",
			"The task's files could not be kept until it starts, so it was not queued. Attach them again and retry.", nil))
		return true
	}
	request, err := in.encode(files)
	if err != nil {
		envelope.WriteError(w, r, err)
		return true
	}
	q, err := c.QueuedStarts.Queue(r.Context(), queuedstartsvc.QueueInput{
		Start: domain.QueuedStart{
			ProjectID: in.project, Kind: in.kind, ClientRequestID: in.clientRequestID, ClientRequestHash: in.hash,
			CallerSessionID: callerSession, ParentSessionID: parent,
			IssueID: in.issue, TrackerProvider: in.tracker, DisplayName: in.displayName, Category: in.category, Uploads: uploads,
			Server: in.server, ServerNamed: in.serverNamed,
		},
		Request: request, Decision: decision, ServerUsedUp: usedUpThere, ResetsAt: resetsAt,
	})
	if err != nil {
		envelope.WriteError(w, r, err)
		return true
	}
	writeQueuedStart(w, in.kind, q)
	return true
}

// uploadsFor makes every attachment an upload, so a start that waits keeps no
// file bytes in the database: inline data is written as an upload, and
// uploads are kept as they are. It returns the attachments naming them and
// the upload ids.
func (c *SessionsController) uploadsFor(ctx context.Context, in []AttachmentInput) ([]AttachmentInput, []string, error) {
	if len(in) == 0 {
		return nil, nil, nil
	}
	if c.Attachments == nil {
		return nil, nil, errors.New("no attachment store")
	}
	out := make([]AttachmentInput, 0, len(in))
	uploads := make([]string, 0, len(in))
	for _, a := range in {
		upload := strings.TrimSpace(a.UploadID)
		if upload == "" {
			data, err := base64.StdEncoding.DecodeString(strings.TrimSpace(a.Data))
			if err != nil {
				return nil, nil, err
			}
			id, _, err := c.Attachments.Upload(ctx, bytes.NewReader(data))
			if err != nil {
				return nil, nil, err
			}
			upload = id
		}
		out = append(out, AttachmentInput{MimeType: a.MimeType, UploadID: upload})
		uploads = append(uploads, upload)
	}
	return out, uploads, nil
}

// spawnConfigFor is the start POST /api/v1/sessions makes, shared with the
// replay of a queued one. The caller adds what only a live request knows
// (controller placement).
func spawnConfigFor(in SpawnSessionRequest, displayName string, attachments []ports.SpawnAttachment, requestHash string, async bool, routing *ports.WorkerRoutingInput) ports.SpawnConfig {
	return ports.SpawnConfig{
		ProjectID: in.ProjectID, IssueID: in.IssueID, ParentSessionID: in.ParentSessionID, TrackerProvider: in.TrackerProvider,
		Kind: in.Kind, Harness: in.Harness, Branch: in.Branch, BaseBranch: strings.TrimSpace(in.BaseBranch), RequestedMode: in.Mode,
		Prompt: in.Prompt, RequestedOutput: in.RequestedOutput, DisplayName: displayName,
		DisplayNameExplicit: in.DisplayNameExplicit && displayName != "", TerminateOnPRMerge: in.TerminateOnPRMerge,
		Attachments: attachments, AgentConfig: ports.AgentConfig{Model: in.Model, Effort: in.Effort, Permissions: in.ApprovalMode},
		EffortOverride: strings.TrimSpace(in.Effort) != "", AgentAccountID: strings.TrimSpace(in.AccountID),
		ClientRequestID: in.ClientRequestID, ClientRequestHash: requestHash, Async: async, FastMode: in.FastMode,
		AutoCompactWindow: in.AutoCompactWindow, WorkerRouting: routing, Pipeline: in.Pipeline, RecordsPipeline: true,
		AccountUsage: domain.AccountUsagePolicyFor(in.AllowExhaustedAccount),
	}
}

// delegateInputFor is the start POST /api/v1/orchestrators/delegate makes,
// shared with the replay of a queued one.
func delegateInputFor(in DelegateTaskRequest, routing *ports.WorkerRoutingInput, attachments []ports.SpawnAttachment, requestHash string) sessionsvc.DelegateTaskInput {
	return sessionsvc.DelegateTaskInput{
		WorkerRouting:     routing,
		Pipeline:          in.Pipeline,
		ClientRequestID:   in.ClientRequestID,
		ClientRequestHash: requestHash,
		ProjectID:         in.ProjectID,
		Brief:             domain.SanitizeControlChars(in.Brief),
		BaseBranch:        strings.TrimSpace(in.BaseBranch),
		Branch:            domain.SanitizeControlChars(strings.TrimSpace(in.Branch)),
		RequestedAgent:    in.Agent,
		Model:             domain.SanitizeControlChars(strings.TrimSpace(in.Model)),
		Effort:            sanitizedOptionalString(in.Effort),
		ApprovalMode:      in.ApprovalMode,
		RequestedMode:     in.Mode,
		AccountID:         strings.TrimSpace(in.AccountID),
		AccountUsage:      domain.AccountUsagePolicyFor(in.AllowExhaustedAccount),
		Attachments:       attachments,
		TaskPreparation:   domain.TaskPreparationToken(strings.TrimSpace(in.TaskPreparation)),
		FastMode:          in.FastMode,
		AutoCompactWindow: in.AutoCompactWindow,
	}
}

// delegatedTaskName is the queued start's label for a task brief: its first
// words, as the started worker's provisional name.
func delegatedTaskName(brief string) string {
	name := strings.Join(strings.Fields(domain.WithoutRelayHeader(brief)), " ")
	if utf8.RuneCountInString(name) > 60 {
		name = string([]rune(name)[:59]) + "…"
	}
	return name
}

// queuedRoutePreviewer is the session service's preview for a queued start.
type queuedRoutePreviewer interface {
	PreviewQueuedRoute(ctx context.Context, projectID domain.ProjectID, routing ports.WorkerRoutingInput) (domain.RoutePreviewResult, error)
}

// QueuedStarter replays queued starts through the same start the request
// asked for. It is the queued-start service's Starter.
type QueuedStarter struct {
	C *SessionsController
}

// Preview is what Smart Routing would pick for q now.
func (s QueuedStarter) Preview(ctx context.Context, q domain.QueuedStart, request []byte) (domain.RoutePreviewResult, error) {
	previewer, ok := s.C.Svc.(queuedRoutePreviewer)
	if !ok {
		return domain.RoutePreviewResult{}, errors.New("this build cannot preview a queued start")
	}
	routing, err := storedRouting(q.Kind, request)
	if err != nil {
		return domain.RoutePreviewResult{}, err
	}
	return previewer.PreviewQueuedRoute(ctx, q.ProjectID, routing)
}

// Start makes q's start under its own request id: the spawn's replay of that
// id returns the session already made, so a repeat never makes a second.
func (s QueuedStarter) Start(ctx context.Context, q domain.QueuedStart, request []byte) (domain.SessionID, error) {
	c := s.C
	if q.CallerSessionID != "" {
		// Routing reads the calling session, as for the live request.
		ctx = access.WithCaller(ctx, access.Caller{Kind: access.CallerSession, ID: string(q.CallerSessionID)})
	}
	switch q.Kind {
	case domain.QueuedStartSpawn:
		var in SpawnSessionRequest
		if err := json.Unmarshal(request, &in); err != nil {
			return "", errors.Errorf("decode queued spawn: %w", err)
		}
		in.ClientRequestID = q.StartRequestID()
		attachments, attachErr := decodeSpawnAttachments(in.Attachments)
		if attachErr != nil {
			return "", apierr.Invalid(attachErr.code, attachErr.message, nil)
		}
		keyless := in
		keyless.ClientRequestID, keyless.Attachments = "", nil
		hash := clientRequestFingerprint("session", keyless, attachments)
		displayName := strings.TrimSpace(in.DisplayName)
		// The routing the live request had (spawnRouting): a queued start is
		// never controller-placed.
		sess, _, _, err := c.Svc.Spawn(ctx, spawnConfigFor(in, displayName, attachments, hash, false, spawnRouting(in.WorkerRoutingRequest, in.Pipeline, in.DefaultHarness)))
		if err != nil {
			return "", err
		}
		return sess.ID, nil
	case domain.QueuedStartDelegate:
		var in DelegateTaskRequest
		if err := json.Unmarshal(request, &in); err != nil {
			return "", errors.Errorf("decode queued task: %w", err)
		}
		in.ClientRequestID, in.TaskPreparation = q.StartRequestID(), ""
		attachments, attachErr := decodeSpawnAttachments(in.Attachments)
		if attachErr != nil {
			return "", apierr.Invalid(attachErr.code, attachErr.message, nil)
		}
		keyless := in
		keyless.ClientRequestID, keyless.TaskPreparation, keyless.Attachments = "", "", nil
		hash := clientRequestFingerprint("delegate", keyless, attachments)
		out, err := c.Svc.DelegateTask(ctx, delegateInputFor(in, delegateRouting(in.WorkerRoutingRequest, in.Pipeline), attachments, hash))
		if err != nil {
			return "", err
		}
		return out.WorkerID, nil
	}
	return "", apierr.Invalid("QUEUED_START_KIND_UNKNOWN", "Unknown queued start kind", nil)
}

// RecordPipeline records the workflow q's request asked its worker to run,
// as the live request does after its start; recording it again is a no-op.
func (s QueuedStarter) RecordPipeline(ctx context.Context, q domain.QueuedStart, request []byte, session domain.SessionID) error {
	c := s.C
	if c.Pipelines == nil || session == "" || q.ProjectID == "" {
		return nil
	}
	var in struct {
		ParentSessionID domain.SessionID          `json:"parentSessionId,omitempty"`
		Pipeline        *domain.PipelineSelection `json:"pipeline,omitempty"`
	}
	if err := json.Unmarshal(request, &in); err != nil {
		return errors.Errorf("decode queued %s: %w", q.Kind, err)
	}
	requester := domain.PipelineRequestedByUser
	if q.Kind == domain.QueuedStartSpawn && in.ParentSessionID != "" {
		requester = domain.PipelineRequestedByOrchestrator
	}
	_, err := c.Pipelines.RecordIntent(ctx, pipelineruns.IntentInput{SessionID: session, ProjectID: q.ProjectID, Explicit: in.Pipeline, RequestedBy: requester})
	return err
}

// storedRouting reads the routing hints of a stored request.
func storedRouting(kind domain.QueuedStartKind, request []byte) (ports.WorkerRoutingInput, error) {
	var hints struct {
		WorkerRoutingRequest
		Pipeline *domain.PipelineSelection `json:"pipeline,omitempty"`
	}
	if err := json.Unmarshal(request, &hints); err != nil {
		return ports.WorkerRoutingInput{}, errors.Errorf("decode queued %s: %w", kind, err)
	}
	return ports.WorkerRoutingInput{Category: hints.Category, SuggestedCategory: hints.SuggestedCategory, EffortHint: hints.EffortHint, Pipeline: hints.Pipeline}, nil
}
