package controllers

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apispec"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/envelope"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	sessionsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/session"
	"github.com/aoagents/agent-orchestrator/backend/internal/smartrouting"
	"github.com/aoagents/agent-orchestrator/backend/internal/workerhost"
)

// LocalWorkerHost is the spawn route's workerHost value that keeps a session
// on this computer.
const LocalWorkerHost = "local"

// RemoteSessionRouter serves the sessions this daemon placed on worker hosts.
// The session routes ask it first; an id it does not own is a local session.
type RemoteSessionRouter interface {
	OwnsSession(ctx context.Context, sessionID string) (bool, error)
	GetRemoteSession(ctx context.Context, sessionID string) (workerhost.RemoteSession, error)
	ListRemoteSessions(ctx context.Context, filter workerhost.RemoteListFilter) ([]workerhost.RemoteSession, error)
	SendRemoteSession(ctx context.Context, sessionID string, in workerhost.SendInput) error
	KillRemoteSession(ctx context.Context, sessionID string) error
	ClaimRemotePR(ctx context.Context, sessionID, pr string, allowTakeover bool) (json.RawMessage, error)
	RestoreRemoteSession(ctx context.Context, sessionID string, in workerhost.RestoreInput) (workerhost.RemoteSession, string, error)
	SpawnRemoteSession(ctx context.Context, in workerhost.SpawnInput) (workerhost.RemoteSession, error)
	UpdateRemoteSession(ctx context.Context, sessionID, method, action string, body any) (workerhost.RemoteSession, json.RawMessage, error)
}

// SessionWorkerHost names the worker host a remote worker runs on and what
// this computer last knew about that host.
type SessionWorkerHost struct {
	Capacity   *workerhost.CapacityView `json:"capacity,omitempty"`
	Name       string                   `json:"name" description:"Name this computer saved the worker host under."`
	State      domain.WorkerHostState   `json:"state" enum:"unknown,connected,unreachable,needs_sign_in,needs_update" description:"The host's last known state. While it is unreachable the session's status is its last known one."`
	PoolChoice *WorkerPoolChoiceView    `json:"poolChoice,omitempty" description:"How this server was picked, for a worker placed from a pool of servers."`
}

// remoteSessionID reports whether the request's session belongs to a worker
// host. It writes the error and reports handled when the index cannot be read.
func (c *SessionsController) remoteSessionID(w http.ResponseWriter, r *http.Request) (remote, handled bool) {
	if c.Remote == nil {
		return false, false
	}
	// A session this computer runs is always served here, even when a worker
	// recorded before host projects carried the host's name has the same id.
	if _, err := c.Svc.GetRecord(r.Context(), sessionID(r)); err == nil {
		return false, false
	}
	owned, err := c.Remote.OwnsSession(r.Context(), string(sessionID(r)))
	if err != nil {
		envelope.WriteError(w, r, err)
		return false, true
	}
	return owned, false
}

func (c *SessionsController) remoteSessionView(rs workerhost.RemoteSession) SessionView {
	var view SessionView
	_ = json.Unmarshal(rs.Session, &view)
	view.ID = domain.SessionID(rs.ID)
	view.ProjectID = domain.ProjectID(rs.LocalProjectID)
	view.URL = sessionLinkURL(c.HostID, view.ProjectID, view.ID)
	view.PreviewURL = ""
	view.ArtifactFiles = nil
	if view.PRs == nil {
		view.PRs = []SessionPRFacts{}
	}
	view.WorkerHost = &SessionWorkerHost{Name: rs.Host, State: rs.HostState, Capacity: rs.Capacity, PoolChoice: poolChoiceView(rs.PoolChoice)}
	view.RoutingDecision = rs.RoutingDecision
	return view
}

func (c *SessionsController) getRemote(w http.ResponseWriter, r *http.Request) {
	rs, err := c.Remote.GetRemoteSession(r.Context(), string(sessionID(r)))
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusOK, SessionResponse{Session: c.remoteSessionView(rs)})
}

// remoteListFilter maps the list query to the remote workers it can match.
// Filters a remote worker cannot satisfy match none.
func remoteListFilter(filter sessionsvc.ListFilter) (workerhost.RemoteListFilter, bool) {
	if filter.Cursor != "" || filter.OrchestratorOnly || filter.ParentSessionID != "" || filter.PRState != "" {
		return workerhost.RemoteListFilter{}, false
	}
	return workerhost.RemoteListFilter{LocalProjectID: string(filter.ProjectID), Active: filter.Active, Kind: filter.Kind}, true
}

// appendRemoteSessions adds the matching remote workers to the first page of
// a session listing. A listing that cannot read them still lists local ones.
func (c *SessionsController) appendRemoteSessions(r *http.Request, filter sessionsvc.ListFilter, resp *ListSessionsResponse) {
	if c.Remote == nil {
		return
	}
	remoteFilter, ok := remoteListFilter(filter)
	if !ok {
		return
	}
	remote, err := c.Remote.ListRemoteSessions(r.Context(), remoteFilter)
	if err != nil {
		return
	}
	local := make(map[domain.SessionID]bool, len(resp.Sessions))
	for _, session := range resp.Sessions {
		local[session.ID] = true
	}
	for _, rs := range remote {
		if local[domain.SessionID(rs.ID)] {
			continue
		}
		resp.Sessions = append(resp.Sessions, c.remoteSessionView(rs))
	}
}

func (c *SessionsController) sendRemote(w http.ResponseWriter, r *http.Request, in SendSessionMessageRequest, message, sender string) {
	var attachment json.RawMessage
	if in.Attachment != nil {
		attachment, _ = json.Marshal(in.Attachment)
	}
	if in.SenderSessionID != "" && sender == "" {
		sender = in.SenderSessionID
	}
	var submissionPending, queued bool
	err := c.Remote.SendRemoteSession(r.Context(), string(sessionID(r)), workerhost.SendInput{
		Message: message, SenderName: sender, UserAuthored: in.UserAuthored, Attachment: attachment,
		SubmissionPending: &submissionPending, Queued: &queued, ClientMessageID: in.ClientMessageID,
	})
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	response := SendSessionMessageResponse{OK: true, SessionID: sessionID(r), Message: message, SubmissionPending: submissionPending, Queued: queued}
	if rs, getErr := c.Remote.GetRemoteSession(r.Context(), string(sessionID(r))); getErr == nil {
		response.URL = sessionLinkURL(c.HostID, domain.ProjectID(rs.LocalProjectID), sessionID(r))
	}
	envelope.WriteJSON(w, http.StatusOK, response)
}

// remotePRClaims applies this computer's PR ownership rules to a claim for a
// worker on a server.
type remotePRClaims interface {
	PrepareRemotePRClaim(ctx context.Context, projectID domain.ProjectID, claimant domain.SessionID, ref string, allowTakeover bool) (sessionsvc.RemotePRClaim, error)
	CompleteRemotePRClaim(ctx context.Context, claim sessionsvc.RemotePRClaim, claimant domain.SessionID)
}

// claimRemotePR checks the PR's owner on this computer the way a local claim
// does, has the server's worker claim it, then releases it here.
func (c *SessionsController) claimRemotePR(w http.ResponseWriter, r *http.Request, pr string, allowTakeover bool) {
	claims, checked := c.Svc.(remotePRClaims)
	var claim sessionsvc.RemotePRClaim
	if checked {
		rs, err := c.Remote.GetRemoteSession(r.Context(), string(sessionID(r)))
		if err != nil {
			envelope.WriteError(w, r, err)
			return
		}
		claim, err = claims.PrepareRemotePRClaim(r.Context(), domain.ProjectID(rs.LocalProjectID), sessionID(r), pr, allowTakeover)
		if err != nil {
			writeSessionPRError(w, r, err)
			return
		}
		pr = claim.URL
	}
	raw, err := c.Remote.ClaimRemotePR(r.Context(), string(sessionID(r)), pr, allowTakeover)
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	var res ClaimPRResponse
	_ = json.Unmarshal(raw, &res)
	res.SessionID = sessionID(r)
	if res.PRs == nil {
		res.PRs = []SessionPRFacts{}
	}
	if res.TakenOverFrom == nil {
		res.TakenOverFrom = []domain.SessionID{}
	}
	if checked {
		claims.CompleteRemotePRClaim(r.Context(), claim, sessionID(r))
		if claim.OwnerActive {
			res.TakenOverFrom = append(res.TakenOverFrom, claim.LocalOwner)
		}
	}
	envelope.WriteJSON(w, http.StatusOK, res)
}

// forwardedToRemote forwards a remote worker's mutation and reports whether the request was answered.
func (c *SessionsController) forwardedToRemote(w http.ResponseWriter, r *http.Request, method, action string, body any) bool {
	remote, handled := c.remoteSessionID(w, r)
	if remote {
		c.updateRemote(w, r, method, action, body)
	}
	return remote || handled
}

// updateRemote answers with the host's response, its session swapped for this computer's view.
func (c *SessionsController) updateRemote(w http.ResponseWriter, r *http.Request, method, action string, body any) {
	rs, answer, err := c.Remote.UpdateRemoteSession(r.Context(), string(sessionID(r)), method, action, body)
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	fields := map[string]json.RawMessage{}
	_ = json.Unmarshal(answer, &fields)
	if fields == nil {
		fields = map[string]json.RawMessage{}
	}
	if _, ok := fields["session"]; ok {
		fields["session"], _ = json.Marshal(c.remoteSessionView(rs))
	}
	if _, ok := fields["sessionId"]; ok {
		fields["sessionId"], _ = json.Marshal(sessionID(r))
	}
	envelope.WriteJSON(w, http.StatusOK, fields)
}

func (c *SessionsController) killRemote(w http.ResponseWriter, r *http.Request) {
	if err := c.Remote.KillRemoteSession(r.Context(), string(sessionID(r))); err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusOK, KillSessionResponse{OK: true, SessionID: sessionID(r), Freed: true})
}

func (c *SessionsController) restoreRemote(w http.ResponseWriter, r *http.Request, picks sessionsvc.RestoreSettings) {
	rs, mode, err := c.Remote.RestoreRemoteSession(r.Context(), string(sessionID(r)), workerhost.RestoreInput{Model: picks.Model, Effort: picks.Effort, AccountUsage: picks.AccountUsage})
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusOK, RestoreSessionResponse{OK: true, SessionID: sessionID(r), RestoreMode: sessionsvc.RestoreModeView(mode), Session: c.remoteSessionView(rs)})
}

// expireDelegated deletes, with their local branch, the remote workers a
// controller placed on this host that were destroyed retentionDays ago.
func (c *SessionsController) expireDelegated(w http.ResponseWriter, r *http.Request) {
	svc, ok := c.Svc.(interface {
		ExpireDelegated(ctx context.Context, retention time.Duration) ([]sessionsvc.ExpiredDelegatedSession, error)
	})
	if !ok {
		apispec.NotImplemented(w, r, http.MethodPost, "/api/v1/sessions/expire-delegated")
		return
	}
	var in ExpireDelegatedSessionsRequest
	if err := decodeJSON(r, &in); err != nil || in.RetentionDays < 1 || in.RetentionDays > domain.MaxWorkerHostRetentionDays {
		envelope.WriteAPIError(w, r, http.StatusBadRequest, "validation", "SESSION_EXPIRY_INVALID", "retentionDays must be between 1 and 3650", nil)
		return
	}
	expired, err := svc.ExpireDelegated(r.Context(), time.Duration(in.RetentionDays)*24*time.Hour)
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	out := ExpireDelegatedSessionsResponse{Expired: make([]ExpiredDelegatedSession, 0, len(expired))}
	for _, e := range expired {
		out.Expired = append(out.Expired, ExpiredDelegatedSession{SessionID: e.ID, TerminatedAt: e.TerminatedAt, Deleted: e.Deleted, Reason: e.Reason})
	}
	envelope.WriteJSON(w, http.StatusOK, out)
}

// remoteSpawnHost returns the worker host a spawn request names, or "" when
// the session runs on this computer.
func remoteSpawnHost(in SpawnSessionRequest) string {
	host := strings.TrimSpace(in.WorkerHost)
	if host == LocalWorkerHost {
		return ""
	}
	return host
}

func (c *SessionsController) spawnRemote(w http.ResponseWriter, r *http.Request, in SpawnSessionRequest, host string, pool []string, placement *SpawnPlacement, queue func(error) bool) {
	if c.Remote == nil {
		envelope.WriteAPIError(w, r, http.StatusBadRequest, "validation", "WORKER_HOST_UNAVAILABLE", "This daemon cannot run sessions on a server", nil)
		return
	}
	if refuseRemoteSpawn(w, r, remoteTarget(host, pool), remoteSpawnUnsupported(in.Kind, len(in.Attachments) > 0 || referencesStagedAttachments(in.Prompt), runsPipeline(in.Pipeline), in.RequestedOutput)) {
		return
	}
	pins := smartrouting.LogPins(in.Harness != "" && in.Harness != in.DefaultHarness, in.Model != "", in.Effort != "", strings.TrimSpace(in.AccountID) != "", in.FastMode, in.AutoCompactWindow != "")
	route, err := c.serverRoute(r.Context(), spawnRouteConfig(in))
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	if in.Harness == "" {
		in.Harness = in.DefaultHarness
	}
	approval, err := c.remoteSpawnApproval(r.Context(), in)
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	input := remoteSpawnInput(in, host, pool, approval)
	input.Route = route.Route
	rs, err := c.Remote.SpawnRemoteSession(r.Context(), input)
	if err != nil {
		if queue != nil && queue(err) {
			return
		}
		envelope.WriteError(w, r, err)
		return
	}
	view := c.remoteSessionView(rs)
	view.RoutingDecision = c.recordServerRoute(r.Context(), view, rs, route, in.Prompt, in.WorkerRoutingRequest, domain.RoutingLogRecord{
		ProjectID: in.ProjectID, Source: "cli", OrchestratorSessionID: in.ParentSessionID,
		TaskName: strings.TrimSpace(in.DisplayName), IssueID: in.IssueID, Pins: pins, Prompt: &in.Prompt,
	})
	envelope.WriteJSON(w, http.StatusCreated, SpawnSessionResponse{Session: view, Placement: placedFromPool(placement, rs), Account: rs.Account})
}

// remoteSpawnInput is the server start POST /api/v1/sessions makes for in,
// shared with the start of a queued one. in.Harness is already defaulted.
func remoteSpawnInput(in SpawnSessionRequest, host string, pool []string, approval domain.PermissionMode) workerhost.SpawnInput {
	return workerhost.SpawnInput{
		Host: host, Pool: pool, LocalProjectID: string(in.ProjectID), ClientRequestID: in.ClientRequestID,
		DisplayName: strings.TrimSpace(in.DisplayName), Prompt: in.Prompt, Harness: string(in.Harness),
		Model: strings.TrimSpace(in.Model), Effort: strings.TrimSpace(in.Effort), Mode: string(in.Mode),
		Branch: in.Branch, BaseBranch: strings.TrimSpace(in.BaseBranch), IssueID: string(in.IssueID),
		ApprovalMode: string(approval), TrackerProvider: string(in.TrackerProvider),
		TerminateOnPRMerge: in.TerminateOnPRMerge, FastMode: in.FastMode, AutoCompactWindow: in.AutoCompactWindow,
		Account: strings.TrimSpace(in.AccountID), AccountUsage: domain.AccountUsagePolicyFor(in.AllowExhaustedAccount),
	}
}

// remoteDelegateInput is the server start POST /api/v1/orchestrators/delegate
// makes for in, shared with the start of a queued one.
func remoteDelegateInput(in DelegateTaskRequest, host string, pool []string, approval domain.PermissionMode) workerhost.SpawnInput {
	effort := ""
	if in.Effort != nil {
		effort = strings.TrimSpace(*in.Effort)
	}
	return workerhost.SpawnInput{
		Host: host, Pool: pool, LocalProjectID: string(in.ProjectID), ClientRequestID: in.ClientRequestID,
		Prompt: domain.SanitizeControlChars(in.Brief), Harness: string(in.Agent),
		Model: domain.SanitizeControlChars(strings.TrimSpace(in.Model)), Effort: effort, Mode: string(in.Mode),
		Branch: domain.SanitizeControlChars(strings.TrimSpace(in.Branch)), BaseBranch: strings.TrimSpace(in.BaseBranch),
		ApprovalMode: string(approval), FastMode: in.FastMode, AutoCompactWindow: in.AutoCompactWindow,
		Account: strings.TrimSpace(in.AccountID), AccountUsage: domain.AccountUsagePolicyFor(in.AllowExhaustedAccount),
	}
}

// remoteDelegateApproval is the approval mode a task started on a server
// from the composer starts with.
func (c *SessionsController) remoteDelegateApproval(ctx context.Context, in DelegateTaskRequest) (domain.PermissionMode, error) {
	return c.remoteApproval(ctx, ports.SpawnConfig{
		ProjectID: in.ProjectID, Kind: domain.KindWorker, Harness: in.Agent,
		AgentConfig: ports.AgentConfig{Permissions: in.ApprovalMode},
	})
}

// remoteSpawnApproval is the approval mode a remote worker starts with. The
// parent session lives on this computer, so its inherited mode and ceiling are
// applied here; the host never hears of the parent.
func (c *SessionsController) remoteSpawnApproval(ctx context.Context, in SpawnSessionRequest) (domain.PermissionMode, error) {
	return c.remoteApproval(ctx, ports.SpawnConfig{
		ProjectID: in.ProjectID, ParentSessionID: in.ParentSessionID, Kind: in.Kind, Harness: in.Harness,
		AgentConfig: ports.AgentConfig{Permissions: in.ApprovalMode},
	})
}

// remoteApproval applies the parent's ceiling and the verified caller's limit
// to the approval mode of a session started on a server, which applies
// neither.
func (c *SessionsController) remoteApproval(ctx context.Context, cfg ports.SpawnConfig) (domain.PermissionMode, error) {
	resolver, ok := c.Svc.(interface {
		RemoteSpawnPermission(ctx context.Context, cfg ports.SpawnConfig) (domain.PermissionMode, error)
	})
	if !ok {
		return cfg.AgentConfig.Permissions, nil
	}
	return resolver.RemoteSpawnPermission(ctx, cfg)
}

// runsPipeline reports a selection that runs a workflow. The explicit
// normal-worker choice (--no-pipeline) is an ordinary worker.
func runsPipeline(sel *domain.PipelineSelection) bool {
	return sel != nil && sel.Mode != domain.PipelineModeNormalWorker
}

// remoteSpawnUnsupported says why a session cannot start on a server, or ""
// when it can.
func remoteSpawnUnsupported(kind domain.SessionKind, attachments, pipeline bool, output domain.RequestedOutput) string {
	switch {
	case kind != domain.KindWorker:
		return "only workers can run on a server"
	case attachments:
		return "attachments cannot be sent to a worker on a server yet"
	case pipeline:
		return "a pipeline cannot run on a server"
	case output != "":
		return "a session that produces an artifact or onboarding stays on this computer"
	}
	return ""
}

// remoteTarget names where a remote spawn goes, for its refusals.
func remoteTarget(host string, pool []string) string {
	if host == "" && len(pool) > 0 {
		return "the server pool (" + strings.Join(pool, ", ") + ")"
	}
	return host
}

func refuseRemoteSpawn(w http.ResponseWriter, r *http.Request, host, unsupported string) bool {
	if unsupported == "" {
		return false
	}
	envelope.WriteAPIError(w, r, http.StatusBadRequest, "validation", "WORKER_HOST_SPAWN_UNSUPPORTED", "Cannot start this session on "+host+": "+unsupported, nil)
	return true
}

// delegateRemote starts a task from the New Task composer on a server. The
// server's own daemon names it and picks the project's agent when none is set.
func (c *SessionsController) delegateRemote(w http.ResponseWriter, r *http.Request, in DelegateTaskRequest, host string, pool []string, placement *SpawnPlacement, queue func(error) bool) {
	if c.Remote == nil {
		envelope.WriteAPIError(w, r, http.StatusBadRequest, "validation", "WORKER_HOST_UNAVAILABLE", "This daemon cannot run sessions on a server", nil)
		return
	}
	if refuseRemoteSpawn(w, r, remoteTarget(host, pool), remoteSpawnUnsupported(domain.KindWorker, len(in.Attachments) > 0 || referencesStagedAttachments(in.Brief), runsPipeline(in.Pipeline), "")) {
		return
	}
	approval, err := c.remoteDelegateApproval(r.Context(), in)
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	prompt := domain.SanitizeControlChars(in.Brief)
	route, err := c.serverRoute(r.Context(), delegateRouteConfig(in))
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	input := remoteDelegateInput(in, host, pool, approval)
	input.Route = route.Route
	rs, err := c.Remote.SpawnRemoteSession(r.Context(), input)
	if err != nil {
		if queue != nil && queue(err) {
			return
		}
		envelope.WriteError(w, r, err)
		return
	}
	decision := c.recordServerRoute(r.Context(), c.remoteSessionView(rs), rs, route, prompt, in.WorkerRoutingRequest, domain.RoutingLogRecord{
		ProjectID: in.ProjectID, Source: "ui", Prompt: &prompt,
		Pins: smartrouting.LogPins(in.Agent != "", in.Model != "", in.Effort != nil, strings.TrimSpace(in.AccountID) != "", in.FastMode, in.AutoCompactWindow != ""),
	})
	envelope.WriteJSON(w, http.StatusAccepted, DelegateTaskResponse{OK: true, WorkerID: domain.SessionID(rs.ID), Placement: placedFromPool(placement, rs), Account: rs.Account, RoutingDecision: decision})
}

func (c *SessionsController) recordRemoteRouting(ctx context.Context, view SessionView, routing WorkerRoutingRequest, record domain.RoutingLogRecord) *domain.RoutePreviewResult {
	record.Mode = c.projectRoutingMode(ctx, record.ProjectID)
	record.Category = strings.TrimSpace(cmp.Or(routing.Category, routing.SuggestedCategory))
	var decision *domain.RoutePreviewResult
	switch {
	case record.Mode == domain.SmartRoutingOff:
		record.Reason = "remote_placement"
		record.Detail = "The worker host chose the launch configuration; local Smart Routing did not select a subscription."
	case len(record.Pins) != 0:
		record.Reason = "manual_override"
		record.Detail = "Routing skipped (manual pin)."
		decision = &domain.RoutePreviewResult{Reason: record.Reason, Detail: record.Detail, Pins: record.Pins, Category: record.Category}
	default:
		record.Reason = "server_placement"
		record.Detail = serverPlacementDetail(view.WorkerHost.Name, strings.TrimSpace(routing.Category))
		decision = &domain.RoutePreviewResult{Reason: record.Reason, Detail: record.Detail, Category: record.Category}
	}
	if record.Mode != domain.SmartRoutingOff {
		record.CategorySource = smartrouting.CategorySource(strings.TrimSpace(routing.Category), strings.TrimSpace(routing.SuggestedCategory))
	}
	c.writeRemoteRouting(view, record)
	return decision
}

func (c *SessionsController) writeRemoteRouting(view SessionView, record domain.RoutingLogRecord) {
	if c.RoutingLog == nil {
		return
	}
	record.At, record.SessionID = time.Now().UTC(), view.ID
	record.WorkerHost = view.WorkerHost.Name
	if record.OrchestratorSessionID != "" {
		record.Source = "orchestrator"
	}
	if record.TaskName == "" {
		record.TaskName = view.DisplayName
	}
	record.Launch = &domain.RoutingLogChoice{
		RoutePreviewCandidate: domain.RoutePreviewCandidate{Harness: view.Harness, Model: view.Model}, Effort: view.Effort,
	}
	c.RoutingLog(record)
}

type serverRouter interface {
	RouteOnServer(ctx context.Context, cfg ports.SpawnConfig) (sessionsvc.ServerRoute, error)
}

func (c *SessionsController) serverRoute(ctx context.Context, cfg ports.SpawnConfig) (sessionsvc.ServerRoute, error) {
	router, ok := c.Svc.(serverRouter)
	if !ok {
		return sessionsvc.ServerRoute{}, nil
	}
	return router.RouteOnServer(ctx, cfg)
}

func delegateRouteConfig(in DelegateTaskRequest) ports.SpawnConfig {
	effort := ""
	if in.Effort != nil {
		effort = strings.TrimSpace(*in.Effort)
	}
	return ports.SpawnConfig{
		ProjectID: in.ProjectID, Kind: domain.KindWorker, Harness: in.Agent, Prompt: domain.SanitizeControlChars(in.Brief),
		AgentConfig:    ports.AgentConfig{Model: strings.TrimSpace(in.Model), Effort: effort, Permissions: in.ApprovalMode},
		EffortOverride: in.Effort != nil, AgentAccountID: strings.TrimSpace(in.AccountID), FastMode: in.FastMode,
		AutoCompactWindow: in.AutoCompactWindow, WorkerRouting: delegateRouting(in.WorkerRoutingRequest, in.Pipeline), Pipeline: in.Pipeline,
	}
}

func (c *SessionsController) recordServerRoute(ctx context.Context, view SessionView, rs workerhost.RemoteSession, route sessionsvc.ServerRoute, prompt string, routing WorkerRoutingRequest, record domain.RoutingLogRecord) *domain.RoutePreviewResult {
	if route.Route == nil {
		return c.recordRemoteRouting(ctx, view, routing, record)
	}
	if rs.RoutingDecision == nil {
		record.Mode = c.projectRoutingMode(ctx, record.ProjectID)
		record.Reason = "remote_placement"
		record.Detail = "Smart Routing does not apply to this start."
		c.writeRemoteRouting(view, record)
		return nil
	}
	launch := domain.RoutingLogChoice{RoutePreviewCandidate: domain.RoutePreviewCandidate{Harness: view.Harness, Model: view.Model}, Effort: view.Effort}
	if rs.Account != nil {
		launch.AccountID = rs.Account.ID
	}
	if route.Record != nil {
		route.Record(domain.SessionRecord{ID: view.ID, DisplayName: view.DisplayName}, launch, prompt)
	}
	return rs.RoutingDecision
}

func serverPlacementDetail(server, category string) string {
	detail := "Smart Routing skipped: server placement. It routes only workers on this computer, so " + cmp.Or(server, "the server") + " started this task with the usual settings."
	if category != "" {
		detail += " The " + category + " category was not applied."
	}
	return detail + " Run the task on this computer to route it."
}

func (c *SessionsController) projectRoutingMode(ctx context.Context, id domain.ProjectID) domain.SmartRoutingMode {
	if c.Projects == nil || id == "" {
		return domain.SmartRoutingOff
	}
	result, err := c.Projects.Get(ctx, id)
	if err != nil || result.Project == nil || result.Project.Config == nil || result.Project.Config.SmartRouting == nil {
		return domain.SmartRoutingOff
	}
	switch mode := result.Project.Config.SmartRouting.Mode; mode {
	case domain.SmartRoutingPreview, domain.SmartRoutingOn:
		return mode
	}
	return domain.SmartRoutingOff
}

// stagedAttachmentPath is a file the composer staged into a prepared worktree
// on this computer (attachmentstore.WorkspaceDir), named in the brief.
var stagedAttachmentPath = regexp.MustCompile(`(?:^|[\s(])\.ao/attachments/(?:attachment|image)-[A-Za-z0-9]`)

// referencesStagedAttachments reports a brief that points at files staged on
// this computer: a server would get the words but not the files, so the task
// counts as one with attachments and stays here.
func referencesStagedAttachments(brief string) bool {
	return stagedAttachmentPath.MatchString(brief)
}

// spawnRouteConfig is the config a server start is routed with. The CLI sends
// the project's default agent with a server start; that is no pin.
func spawnRouteConfig(in SpawnSessionRequest) ports.SpawnConfig {
	if in.Harness == in.DefaultHarness {
		in.Harness = ""
	}
	return spawnConfigFor(in, strings.TrimSpace(in.DisplayName), nil, "", false, spawnRouting(in.WorkerRoutingRequest, in.Pipeline, in.DefaultHarness))
}
