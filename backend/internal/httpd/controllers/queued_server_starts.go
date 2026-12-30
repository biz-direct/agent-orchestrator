package controllers

import (
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/aoagents/agent-orchestrator/backend/internal/access"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	rules "github.com/aoagents/agent-orchestrator/backend/internal/queuedstart"
	queuedstartsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/queuedstart"
	sessionsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/session"
	"github.com/aoagents/agent-orchestrator/backend/internal/smartrouting"
	"github.com/aoagents/agent-orchestrator/backend/internal/workerhost"
)

// queuedServerSender asks a server about a request sent to it before.
type queuedServerSender interface {
	ResendRemoteSession(ctx context.Context, to workerhost.SentTarget, body []byte) (workerhost.RemoteSession, error)
	LookupRemoteRequest(ctx context.Context, to workerhost.SentTarget, clientRequestID string) (workerhost.RequestLookup, error)
}

// StartOnServer makes q's start on a server: on the one a person named, else
// where placement puts it now, never on this computer instead.
func (s QueuedStarter) StartOnServer(ctx context.Context, q domain.QueuedStart, request []byte, record func(host, hostID string, body []byte) error, unsent func() error) (domain.SessionID, error) {
	c := s.C
	if c.Remote == nil {
		return "", refusedOnServer(q, "this daemon cannot run sessions on a server", nil)
	}
	ctx = queuedCaller(ctx, q)
	input, err := s.serverInput(ctx, q, request)
	if err != nil {
		return "", err
	}
	route, logged := s.queuedRoute(ctx, q, request)
	input.Route = route.Route
	input.Sending = func(host domain.WorkerHost, body []byte) error { return record(host.Name, host.HostID, body) }
	input.Unsent = func(string) error { return unsent() }
	rs, err := c.Remote.SpawnRemoteSession(ctx, input)
	if err != nil {
		return "", serverAttemptOf(q, err, false)
	}
	if logged != nil {
		c.recordServerRoute(ctx, c.remoteSessionView(rs), rs, route, *logged.Prompt, logged.routing, logged.RoutingLogRecord)
	}
	return domain.SessionID(rs.ID), nil
}

type queuedRouteLog struct {
	domain.RoutingLogRecord
	routing WorkerRoutingRequest
}

func (s QueuedStarter) queuedRoute(ctx context.Context, q domain.QueuedStart, request []byte) (sessionsvc.ServerRoute, *queuedRouteLog) {
	var cfg ports.SpawnConfig
	var logged queuedRouteLog
	switch q.Kind {
	case domain.QueuedStartSpawn:
		var in SpawnSessionRequest
		if json.Unmarshal(request, &in) != nil {
			return sessionsvc.ServerRoute{}, nil
		}
		cfg = spawnConfigFor(in, strings.TrimSpace(in.DisplayName), nil, "", false, spawnRouting(in.WorkerRoutingRequest, in.Pipeline, in.DefaultHarness))
		logged = queuedRouteLog{routing: in.WorkerRoutingRequest, RoutingLogRecord: domain.RoutingLogRecord{
			ProjectID: in.ProjectID, Source: "cli", OrchestratorSessionID: in.ParentSessionID, TaskName: strings.TrimSpace(in.DisplayName), IssueID: in.IssueID, Prompt: &in.Prompt,
			Pins: smartrouting.LogPins(in.Harness != "" && in.Harness != in.DefaultHarness, in.Model != "", in.Effort != "", strings.TrimSpace(in.AccountID) != "", in.FastMode, in.AutoCompactWindow != ""),
		}}
	case domain.QueuedStartDelegate:
		var in DelegateTaskRequest
		if json.Unmarshal(request, &in) != nil {
			return sessionsvc.ServerRoute{}, nil
		}
		cfg = delegateRouteConfig(in)
		prompt := domain.SanitizeControlChars(in.Brief)
		logged = queuedRouteLog{routing: in.WorkerRoutingRequest, RoutingLogRecord: domain.RoutingLogRecord{
			ProjectID: in.ProjectID, Source: "ui", Prompt: &prompt,
			Pins: smartrouting.LogPins(in.Agent != "", in.Model != "", in.Effort != nil, strings.TrimSpace(in.AccountID) != "", in.FastMode, in.AutoCompactWindow != ""),
		}}
	default:
		return sessionsvc.ServerRoute{}, nil
	}
	route, err := s.C.serverRoute(ctx, cfg)
	if err != nil {
		route = sessionsvc.ServerRoute{}
	}
	return route, &logged
}

// serverInput is the server start q's stored request asks for, under q's own
// request id and with the approval mode its caller may give it now, on the
// server a person named or where placement puts it now.
func (s QueuedStarter) serverInput(ctx context.Context, q domain.QueuedStart, request []byte) (workerhost.SpawnInput, error) {
	c := s.C
	input, override, pipeline, err := s.requestedInput(ctx, q, request)
	if err != nil {
		return input, err
	}
	if q.ServerNamed {
		input.Host = q.Server
		return input, nil
	}
	if c.Placement == nil {
		return input, refusedOnServer(q, "this daemon no longer places workers on servers; it was not started on this computer", nil)
	}
	placed, err := c.Placement.Place(ctx, workerhost.PlacementInput{Override: override, ProjectID: q.ProjectID, Kind: domain.KindWorker, Pipeline: pipeline})
	if err != nil {
		return input, serverAttemptOf(q, err, false)
	}
	switch {
	case len(placed.Pool) > 0:
		input.Pool = placed.Pool
	case placed.Host != "" && placed.Host != LocalWorkerHost:
		input.Host = placed.Host
	default:
		return input, refusedOnServer(q, "its project no longer starts workers on a server; it was not started on this computer", nil)
	}
	return input, nil
}

// requestedInput reads q's stored request and the approval mode its caller
// may give it now, with no destination.
func (s QueuedStarter) requestedInput(ctx context.Context, q domain.QueuedStart, request []byte) (workerhost.SpawnInput, string, *domain.PipelineSelection, error) {
	c := s.C
	var input workerhost.SpawnInput
	var override string
	var pipeline *domain.PipelineSelection
	output := domain.RequestedOutput("")
	switch q.Kind {
	case domain.QueuedStartSpawn:
		var in SpawnSessionRequest
		if err := json.Unmarshal(request, &in); err != nil {
			return input, override, pipeline, refusedOnServer(q, "its request could not be read", err)
		}
		if in.Harness == "" {
			in.Harness = in.DefaultHarness
		}
		in.ClientRequestID = q.StartRequestID()
		approval, err := c.remoteSpawnApproval(ctx, in)
		if err != nil {
			return input, override, pipeline, refusedOnServer(q, "its approval mode is no longer allowed: "+errorMessage(err), err)
		}
		input, override, pipeline, output = remoteSpawnInput(in, "", nil, approval), in.WorkerHost, in.Pipeline, in.RequestedOutput
	case domain.QueuedStartDelegate:
		var in DelegateTaskRequest
		if err := json.Unmarshal(request, &in); err != nil {
			return input, override, pipeline, refusedOnServer(q, "its request could not be read", err)
		}
		in.ClientRequestID, in.TaskPreparation = q.StartRequestID(), ""
		approval, err := c.remoteDelegateApproval(ctx, in)
		if err != nil {
			return input, override, pipeline, refusedOnServer(q, "its approval mode is no longer allowed: "+errorMessage(err), err)
		}
		input, override, pipeline = remoteDelegateInput(in, "", nil, approval), in.WorkerHost, in.Pipeline
	default:
		return input, override, pipeline, refusedOnServer(q, "its kind of start is unknown", nil)
	}
	if unsupported := remoteSpawnUnsupported(domain.KindWorker, false, runsPipeline(pipeline), output); unsupported != "" {
		return input, override, pipeline, refusedOnServer(q, unsupported, nil)
	}
	return input, override, pipeline, nil
}

// ResendOnServer sends q's request again, exactly as it was sent, to the
// server it was sent to, which answers a request id it has seen with the
// worker it made. A request whose approval mode was tightened since is not
// sent again: the server cannot say whether it made the worker, so it is held.
func (s QueuedStarter) ResendOnServer(ctx context.Context, q domain.QueuedStart, request []byte) (domain.SessionID, error) {
	sender, ok := s.C.Remote.(queuedServerSender)
	if !ok || q.SentTo == nil {
		return "", refusedOnServer(q, "this daemon cannot ask a server about a start", nil)
	}
	ctx = queuedCaller(ctx, q)
	if wider, err := s.sentWiderThanAllowed(ctx, q, request); err != nil || wider {
		return "", &rules.ServerAttemptError{
			Outcome: rules.ServerUncertain, Server: q.SentTo.Host, Err: err,
			Reason: "its approval mode was tightened after it was sent, and server " + q.SentTo.Host + " cannot say whether it already started, so it is held; " + rules.MayBeRunning(q.SentTo.Host) + ": cancel it, or check there",
		}
	}
	rs, err := sender.ResendRemoteSession(ctx, sentTarget(q), q.SentTo.Body)
	if err != nil {
		return "", serverAttemptOf(q, err, true)
	}
	return domain.SessionID(rs.ID), nil
}

// sentWiderThanAllowed reports a sent request whose approval mode is wider
// than the one its caller may start it with now.
func (s QueuedStarter) sentWiderThanAllowed(ctx context.Context, q domain.QueuedStart, request []byte) (bool, error) {
	var sent struct {
		Harness      domain.AgentHarness   `json:"harness"`
		ApprovalMode domain.PermissionMode `json:"approvalMode"`
	}
	if err := json.Unmarshal(q.SentTo.Body, &sent); err != nil {
		return true, err
	}
	// The destination is fixed: only the approval is compared, and one that
	// cannot be read or given holds the start.
	input, _, _, err := s.requestedInput(ctx, q, request)
	if err != nil {
		return true, err
	}
	return looserThan(sent.Harness, sent.ApprovalMode, domain.PermissionMode(input.ApprovalMode)), nil
}

// looserThan reports mode a asking less often than b on harness.
func looserThan(harness domain.AgentHarness, a, b domain.PermissionMode) bool {
	rank := func(m domain.PermissionMode) int {
		return slices.Index(ports.PermissionModesStrictestFirst, domain.PortablePermissionMode(harness, ports.NormalizePermissionMode(m)))
	}
	return rank(a) > rank(b)
}

// LookupOnServer asks q's server whether its sent request made a worker.
func (s QueuedStarter) LookupOnServer(ctx context.Context, q domain.QueuedStart) (queuedstartsvc.ServerLookup, error) {
	sender, ok := s.C.Remote.(queuedServerSender)
	if !ok || q.SentTo == nil {
		return queuedstartsvc.ServerLookup{}, nil
	}
	found, err := sender.LookupRemoteRequest(queuedCaller(ctx, q), sentTarget(q), q.StartRequestID())
	if err != nil {
		return queuedstartsvc.ServerLookup{}, serverAttemptOf(q, err, true)
	}
	out := queuedstartsvc.ServerLookup{
		Supported: found.Supported, Exists: found.Exists, Committed: found.Committed,
		Ended: found.Ended, InProgress: found.InProgress, RetentionDays: found.RetentionDays,
	}
	if found.Session != nil {
		out.Session = domain.SessionID(found.Session.ID)
	}
	return out, nil
}

func sentTarget(q domain.QueuedStart) workerhost.SentTarget {
	name := ""
	if q.Kind == domain.QueuedStartSpawn {
		name = q.DisplayName
	}
	return workerhost.SentTarget{Host: q.SentTo.Host, HostID: q.SentTo.HostID, LocalProjectID: string(q.ProjectID), DisplayName: name}
}

func queuedCaller(ctx context.Context, q domain.QueuedStart) context.Context {
	if q.CallerSessionID != "" {
		return access.WithCaller(ctx, access.Caller{Kind: access.CallerSession, ID: string(q.CallerSessionID)})
	}
	return ctx
}

func refusedOnServer(q domain.QueuedStart, reason string, err error) error {
	return &rules.ServerAttemptError{Outcome: rules.ServerRefused, Server: q.Server, Reason: reason, Err: err}
}

// serverAttemptOf says what a failed start on a server came to. sent is a
// request that may have reached the server before: anything that does not
// prove otherwise keeps it there.
func serverAttemptOf(q domain.QueuedStart, err error, sent bool) error {
	attempt := sortServerFailure(q, err, sent)
	var none *workerhost.NoWorkerError
	if errors.As(err, &none) {
		var sorted *rules.ServerAttemptError
		if errors.As(attempt, &sorted) {
			sorted.NoWorker = true
		}
	}
	return attempt
}

func sortServerFailure(q domain.QueuedStart, err error, sent bool) error {
	// A refusal of a request sent again that proves no worker is a real
	// answer, like one to a first send.
	var none *workerhost.NoWorkerError
	if errors.As(err, &none) {
		sent = false
	}
	server := q.Server
	if q.SentTo != nil {
		server = q.SentTo.Host
	}
	var unknown *workerhost.SpawnUnknownError
	if errors.As(err, &unknown) {
		if unknown.Uncertain {
			return &rules.ServerAttemptError{Outcome: rules.ServerUncertain, Server: unknown.Host, Err: err,
				Reason: "server " + unknown.Host + " holds a start under this request that did not finish or does not match; " + rules.MayBeRunning(unknown.Host)}
		}
		return &rules.ServerAttemptError{Outcome: rules.ServerUnknown, Server: unknown.Host, Reason: rules.NoAnswer(unknown.Host), Err: err}
	}
	if errors.Is(err, workerhost.ErrSentHostChanged) {
		return &rules.ServerAttemptError{Outcome: rules.ServerGone, Server: server, Err: err,
			Reason: "server " + server + " was removed or replaced after the start was sent; it was not moved to another server, and " + rules.MayBeRunning(server)}
	}
	if usedUp, resetsAt := serverUsedUp(err); usedUp {
		return &rules.ServerAttemptError{Outcome: rules.ServerUsedUp, Server: server, ResetsAt: resetsAt, Reason: rules.Waiting(resetsAt), Err: err}
	}
	var api *apierr.Error
	if !errors.As(err, &api) {
		if sent {
			return &rules.ServerAttemptError{Outcome: rules.ServerUnknown, Server: server, Reason: rules.NoAnswer(server), Err: err}
		}
		return err
	}
	message := strings.TrimSpace(api.Message)
	switch api.Code {
	case "WORKER_HOST_NOT_FOUND", "WORKER_HOST_REMOVED":
		if q.ServerNamed || sent {
			return &rules.ServerAttemptError{Outcome: rules.ServerGone, Server: server, Err: err,
				Reason: "server " + server + " was removed; the start was not moved to another server"}
		}
		return &rules.ServerAttemptError{Outcome: rules.ServerWait, Server: server, Reason: message, Err: err}
	case "WORKER_HOST_BRANCH_NOT_PUSHED":
		return &rules.ServerAttemptError{Outcome: rules.ServerRefused, Server: server, Reason: message, Err: err}
	}
	if slices.Contains(serverWaitCodes, api.Code) || api.Kind == apierr.KindUnavailable || api.Kind == apierr.KindTooManyRequests || api.Kind == apierr.KindInternal {
		return &rules.ServerAttemptError{Outcome: rules.ServerWait, Server: server, Reason: "it waits for server " + server + ": " + message, Err: err}
	}
	if sent {
		return &rules.ServerAttemptError{Outcome: rules.ServerUnknown, Server: server, Reason: rules.NoAnswer(server), Err: err}
	}
	return &rules.ServerAttemptError{Outcome: rules.ServerRefused, Server: server, Reason: "the start failed: " + message, Err: err}
}

// serverWaitCodes are refusals of a server that cannot take a worker now
// but may later: full, down, signed out, too old, or paired anew.
var serverWaitCodes = []string{
	"WORKER_HOST_UNREACHABLE", "WORKER_HOST_UNAVAILABLE", "WORKER_HOST_FULL", "WORKER_HOST_AT_CAPACITY",
	"WORKER_HOST_CAPACITY_UNAVAILABLE", "WORKER_HOST_POOL_UNAVAILABLE", "WORKER_HOST_NEEDS_SIGN_IN",
	"WORKER_HOST_SIGN_IN_REQUIRED", "WORKER_HOST_NEEDS_UPDATE", "WORKER_HOST_INCOMPATIBLE",
	"WORKER_HOST_CREDENTIAL_MISSING", "WORKER_HOST_CREDENTIAL_REJECTED", "WORKER_HOST_ACCOUNTS_UNAVAILABLE",
	"WORKER_HOST_STARTING_WORKER", "WORKER_HOST_RULES_SYNC_FAILED", "WORKER_HOST_MIRROR_UNAVAILABLE",
}

func errorMessage(err error) string {
	var api *apierr.Error
	if errors.As(err, &api) && api.Message != "" {
		return api.Message
	}
	return err.Error()
}
