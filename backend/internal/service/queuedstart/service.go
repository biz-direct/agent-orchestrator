// Package queuedstart runs the worker starts that wait for an account with
// room: it stores them when Smart Routing refuses a start because every
// eligible account is used up, looks for room at the earliest reset (and at
// least every CheckEvery), and makes the start once routing picks an account.
// The rules live in the pure internal/queuedstart package, shared with the
// server path (#257); this service only reads, writes and calls out.
package queuedstart

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	"github.com/aoagents/agent-orchestrator/backend/internal/limitrecovery"
	rules "github.com/aoagents/agent-orchestrator/backend/internal/queuedstart"
)

// Store keeps queued starts.
type Store interface {
	// InsertQueuedStart stores q while its project has fewer than maxActive
	// active queued starts, in one statement; false means the project was full.
	InsertQueuedStart(ctx context.Context, q domain.QueuedStart, request []byte, maxActive int) (bool, error)
	UpdateQueuedStart(ctx context.Context, q domain.QueuedStart, revision int64) (bool, error)
	DismissQueuedStart(ctx context.Context, id string) (bool, error)
	GetQueuedStart(ctx context.Context, id string) (domain.QueuedStart, bool, error)
	GetQueuedStartByClientRequest(ctx context.Context, clientRequestID string) (domain.QueuedStart, bool, error)
	GetQueuedStartRequest(ctx context.Context, id string) ([]byte, error)
	ListActiveQueuedStarts(ctx context.Context) ([]domain.QueuedStart, error)
	ListVisibleQueuedStarts(ctx context.Context) ([]domain.QueuedStart, error)
	CountActiveQueuedStarts(ctx context.Context, project domain.ProjectID) (int, error)
	GetSessionByClientRequestID(ctx context.Context, key string) (domain.SessionRecord, bool, error)
	GetSession(ctx context.Context, id domain.SessionID) (domain.SessionRecord, bool, error)
}

// Starter previews and makes the start a queued start replays. The HTTP
// controllers implement it, so a replay is the same start the request asked
// for.
type Starter interface {
	// Preview is what Smart Routing would pick for it now.
	Preview(ctx context.Context, q domain.QueuedStart, request []byte) (domain.RoutePreviewResult, error)
	// Start makes the start under q.StartRequestID(), so a repeat after a
	// crash returns the session it already made.
	Start(ctx context.Context, q domain.QueuedStart, request []byte) (domain.SessionID, error)
	// RecordPipeline records the workflow the request asked session to
	// run. Recording it again is a no-op, so a start settled after a crash
	// records it too.
	RecordPipeline(ctx context.Context, q domain.QueuedStart, request []byte, session domain.SessionID) error
}

// ServerStarter makes and checks the starts that wait for a server: the HTTP
// controllers implement it beside Starter.
type ServerStarter interface {
	// StartOnServer makes q's start on its server. record is given the
	// server and exact request just before it is sent, and unsent is told a
	// pool server proved it made no worker; an error from either stops the
	// send. A failure is a *rules.ServerAttemptError.
	StartOnServer(ctx context.Context, q domain.QueuedStart, request []byte, record func(host, hostID string, body []byte) error, unsent func() error) (domain.SessionID, error)
	// ResendOnServer sends q.SentTo's request to its server again.
	ResendOnServer(ctx context.Context, q domain.QueuedStart, request []byte) (domain.SessionID, error)
	// LookupOnServer asks q.SentTo's server whether its request made a
	// worker, without making one.
	LookupOnServer(ctx context.Context, q domain.QueuedStart) (ServerLookup, error)
}

// ServerLookup is what a server said about a sent request.
type ServerLookup struct {
	// Supported is false for a server that cannot be asked.
	Supported bool
	Exists    bool
	Committed bool
	// Ended is a session under the id that ended; InProgress a request with
	// the id the server is still handling.
	Ended      bool
	InProgress bool
	// Session is set when the worker is this computer's to follow.
	Session domain.SessionID
	// RetentionDays is how long the server surely remembers the id.
	RetentionDays int
}

// Checker reads what a start checks just before it is made.
type Checker interface {
	QueuedStartFacts(ctx context.Context, q domain.QueuedStart) (rules.Facts, error)
	// EndDeadQueuedAttempt ends a session an earlier attempt left failed, so
	// it cannot be started again beside the attempt that runs. One with work
	// in its worktree, or that is not a failed start, is kept: kept says so.
	EndDeadQueuedAttempt(ctx context.Context, id domain.SessionID) (kept bool, err error)
}

// Files keeps the uploads of a queued start until it ends.
type Files interface {
	HoldUploads(ctx context.Context, hold string, uploads []string) error
	RestoreHeldUploads(ctx context.Context, hold string, uploads []string) error
	HeldUploadsPresent(hold string, uploads []string) bool
	ReleaseHold(hold string) error
	// ListHolds names every hold kept, with when it was last written.
	ListHolds() (map[string]time.Time, error)
}

// Outcome is a queued start that ended, for the notification and the session
// that asked for it.
type Outcome struct {
	Start domain.QueuedStart
	// Session is the session it made, when it started.
	Session domain.SessionRecord
	// PipelineError says the workflow it asked for could not be recorded:
	// the worker runs as an ordinary one.
	PipelineError string
	// KeptAttempts are sessions earlier attempts left that were not ended,
	// because their worktree has work in it.
	KeptAttempts []domain.SessionID
}

// Config wires the service.
type Config struct {
	// ServerStepDeadline bounds one server step; zero uses
	// rules.ServerStepDeadline.
	ServerStepDeadline time.Duration
	Store              Store
	Checker            Checker
	Files              Files
	// Pacer spaces automatic starts on one account, shared with the
	// usage-limit recovery's continues.
	Pacer *limitrecovery.Pacer
	// Pressured reports critical memory pressure; no start is made under it.
	Pressured func(context.Context) (bool, error)
	// Notify tells the user a queued start started, or could not be made.
	Notify func(context.Context, Outcome)
	// Tell sends the session that asked for it a short note, under
	// deliveryID so a repeat is not delivered twice.
	Tell   func(ctx context.Context, session domain.SessionID, deliveryID, text string) error
	Clock  func() time.Time
	Logger *slog.Logger
}

// Service runs queued starts.
type Service struct {
	cfg  Config
	wake chan struct{}

	mu       sync.Mutex
	starter  Starter
	sweeping bool
	// onServer holds the starts whose server step runs outside the pass,
	// so a slow server never holds up the others.
	onServer    map[string]*serverStep
	serverSteps sync.WaitGroup
}

// New builds the service. SetStarter wires the start once HTTP is up.
func New(cfg Config) *Service {
	if cfg.Clock == nil {
		cfg.Clock = func() time.Time { return time.Now().UTC() }
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	if cfg.Pacer == nil {
		cfg.Pacer = limitrecovery.NewPacer()
	}
	if cfg.ServerStepDeadline <= 0 {
		cfg.ServerStepDeadline = rules.ServerStepDeadline
	}
	return &Service{cfg: cfg, wake: make(chan struct{}, 1), onServer: map[string]*serverStep{}}
}

// SetStarter wires the start a queued start replays.
func (s *Service) SetStarter(starter Starter) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.starter = starter
}

func (s *Service) currentStarter() Starter {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.starter
}

// Wake is signalled when a start is queued, so the sweep looks at once.
func (s *Service) Wake() <-chan struct{} { return s.wake }

func (s *Service) signal() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// QueueInput is a start to keep waiting.
type QueueInput struct {
	// Start carries the request's facts: project, kind, client request id,
	// parent, issue, name, category, server and the uploads it names.
	Start domain.QueuedStart
	// ServerUsedUp is a start every account on its server refused, with
	// ResetsAt the earliest reset the server named.
	ServerUsedUp bool
	ResetsAt     *time.Time
	// Request is the start to replay. It holds no credential: the
	// controllers store the request body, which carries none.
	Request []byte
	// Decision is the routing refusal that asked for the wait.
	Decision domain.RoutePreviewResult
}

// Queue keeps a refused start to begin by itself once an account has room.
// Asking again under the same client request id returns the same queued
// start.
func (s *Service) Queue(ctx context.Context, in QueueInput) (domain.QueuedStart, error) {
	if !in.Decision.AllUsedUp() && !in.ServerUsedUp {
		return domain.QueuedStart{}, apierr.Conflict("QUEUED_START_NOT_USED_UP", "Only a start refused because every eligible account is used up can wait for one to have room.", nil)
	}
	if existing, found, err := s.ForClientRequest(ctx, in.Start.ClientRequestID, in.Start.ClientRequestHash); err != nil || found {
		return existing, err
	}
	id, err := newID()
	if err != nil {
		return domain.QueuedStart{}, err
	}
	q := in.Start
	q.ID, q.Files = id, len(q.Uploads) > 0
	resetsAt := in.Decision.EarliestResetAt
	if in.ServerUsedUp {
		resetsAt = in.ResetsAt
	}
	q = rules.New(q, resetsAt, s.cfg.Clock())
	if q.Files {
		if s.cfg.Files == nil {
			return domain.QueuedStart{}, apierr.Conflict("QUEUED_START_FILES_UNSUPPORTED", "Files cannot be kept for a start that waits here. Start the task without them, or choose an account.", nil)
		}
		if err := s.cfg.Files.HoldUploads(ctx, q.ID, q.Uploads); err != nil {
			_ = s.cfg.Files.ReleaseHold(q.ID)
			return domain.QueuedStart{}, apierr.Conflict("QUEUED_START_FILES_GONE",
				"The task's files could not be kept until it starts, so it was not queued. Attach them again and retry.", nil)
		}
	}
	inserted, err := s.cfg.Store.InsertQueuedStart(ctx, q, in.Request, rules.MaxPerProject)
	if err != nil || !inserted {
		if q.Files {
			_ = s.cfg.Files.ReleaseHold(q.ID)
		}
		// The same request, queued by another call between the look above
		// and this insert, is that queued start.
		if existing, found, ferr := s.ForClientRequest(ctx, in.Start.ClientRequestID, in.Start.ClientRequestHash); ferr != nil || found {
			return existing, ferr
		}
		if err != nil {
			return domain.QueuedStart{}, err
		}
		return domain.QueuedStart{}, apierr.Conflict("QUEUED_STARTS_FULL",
			"This project already has 20 starts waiting for an account with room. Cancel one, or start this task with a harness, model or account of your choice.", nil)
	}
	stored, _, err := s.cfg.Store.GetQueuedStart(ctx, q.ID)
	if err != nil {
		return domain.QueuedStart{}, err
	}
	s.cfg.Logger.Info("queued start: waiting for an account with room", "id", q.ID, "project", q.ProjectID, "resets_at", q.ResetsAt)
	s.signal()
	return stored, nil
}

// ForClientRequest is the queued start asked for under a client's request
// id, so a repeated request is answered with it (and, once it started, its
// session) instead of making another worker. The same id with another
// request is refused.
func (s *Service) ForClientRequest(ctx context.Context, clientRequestID, hash string) (domain.QueuedStart, bool, error) {
	if clientRequestID == "" {
		return domain.QueuedStart{}, false, nil
	}
	q, found, err := s.cfg.Store.GetQueuedStartByClientRequest(ctx, clientRequestID)
	if err != nil || !found {
		return domain.QueuedStart{}, false, err
	}
	if q.ClientRequestHash != hash {
		return domain.QueuedStart{}, false, apierr.Conflict("CLIENT_REQUEST_CONFLICT", "clientRequestId belongs to a different task", nil)
	}
	return q, true, nil
}

// ReleaseOrphanHolds removes kept files no active queued start names: a
// crash between holding them and storing the start, or a release that
// failed. A hold written in the last OrphanHoldAge may belong to a start
// being queued now, and is kept.
func (s *Service) ReleaseOrphanHolds(ctx context.Context) error {
	if s.cfg.Files == nil {
		return nil
	}
	holds, err := s.cfg.Files.ListHolds()
	if err != nil {
		return err
	}
	if len(holds) == 0 {
		return nil
	}
	active, err := s.cfg.Store.ListActiveQueuedStarts(ctx)
	if err != nil {
		return err
	}
	keep := make(map[string]bool, len(active))
	for _, q := range active {
		keep[q.ID] = true
	}
	now := s.cfg.Clock()
	var errs []error
	for hold, at := range holds {
		if !rules.OrphanHold(keep[hold], at, now) {
			continue
		}
		if err := s.cfg.Files.ReleaseHold(hold); err != nil {
			errs = append(errs, err)
			continue
		}
		s.cfg.Logger.Info("queued start: removed files no queued start keeps", "hold", hold)
	}
	return errors.Join(errs...)
}

// List returns the queued starts people see, for project when it is set.
func (s *Service) List(ctx context.Context, project domain.ProjectID) ([]domain.QueuedStart, error) {
	all, err := s.cfg.Store.ListVisibleQueuedStarts(ctx)
	if err != nil {
		return nil, err
	}
	if project == "" {
		return all, nil
	}
	return slices.DeleteFunc(all, func(q domain.QueuedStart) bool { return q.ProjectID != project }), nil
}

// Cancel stops a queued start that still waits. One already being started is
// not stopped half-way: it is refused, and starts.
func (s *Service) Cancel(ctx context.Context, id string) (domain.QueuedStart, error) {
	for range 3 {
		q, found, err := s.cfg.Store.GetQueuedStart(ctx, id)
		if err != nil {
			return domain.QueuedStart{}, err
		}
		if !found {
			return domain.QueuedStart{}, apierr.NotFound("QUEUED_START_NOT_FOUND", "Unknown queued start")
		}
		switch q.State {
		case domain.QueuedStartCancelled:
			return q, nil
		case domain.QueuedStartStarting:
			// A start on a server whose call still runs is stopped: its outcome
			// is then unknown, and the cancel asks the server as for one.
			if q.Server != "" && s.stopServerStep(q.ID) {
				continue
			}
			return domain.QueuedStart{}, apierr.Conflict("QUEUED_START_STARTING", "This task is starting now and can no longer be cancelled.", nil)
		case domain.QueuedStartQueued:
		default:
			return domain.QueuedStart{}, apierr.Conflict("QUEUED_START_ENDED", "This queued start already ended.", nil)
		}
		ended := rules.End(q, domain.QueuedStartCancelled, domain.QueuedStartCancelledByPerson, s.cfg.Clock())
		ok, err := s.cfg.Store.UpdateQueuedStart(ctx, ended, q.Revision)
		if err != nil {
			return domain.QueuedStart{}, err
		}
		if ok {
			s.release(ended)
			ended.Revision = q.Revision + 1
			if ended.SentTo != nil {
				// Re-sending stopped; the server says whether it already made it.
				return s.cancelSent(ctx, ended), nil
			}
			return ended, nil
		}
	}
	return domain.QueuedStart{}, apierr.Conflict("QUEUED_START_BUSY", "This queued start changed while it was cancelled; try again.", nil)
}

// cancelSent asks the server a cancelled start was sent to whether it made
// the worker: one that exists is adopted and said to have started already;
// one the server cannot rule out is said to maybe run there.
func (s *Service) cancelSent(ctx context.Context, q domain.QueuedStart) domain.QueuedStart {
	host := q.SentTo.Host
	outcome := q
	server, _ := s.currentStarter().(ServerStarter)
	var lookup ServerLookup
	var err error
	if server != nil {
		lookup, err = server.LookupOnServer(ctx, q)
	}
	now := s.cfg.Clock()
	asked := server != nil && err == nil && lookup.Supported
	switch {
	case asked && lookup.Exists && lookup.Committed && lookup.Session != "":
		outcome = rules.Started(q, lookup.Session, now)
		outcome.Reason = "it had already started on server " + host + " before it was cancelled"
	case asked && lookup.Exists && lookup.Ended && !lookup.Committed:
		// Its start failed there: nothing runs.
		return q
	case asked && now.Sub(q.SentTo.At) >= rules.MinCancelAge &&
		rules.ProvenNotMade(q, lookup.Exists, lookup.InProgress, rules.ResendWindow(lookup.RetentionDays, true), now):
		return q
	default:
		outcome.Reason = "cancelled, but " + rules.MayBeRunning(host) + ": the server could not say whether it started"
	}
	if ok, uerr := s.cfg.Store.UpdateQueuedStart(ctx, outcome, q.Revision); uerr != nil || !ok {
		s.cfg.Logger.Warn("queued start: record what a cancelled start's server said", "id", q.ID, "err", uerr)
		return q
	}
	outcome.Revision = q.Revision + 1
	if outcome.State == domain.QueuedStartStarted {
		s.notify(ctx, Outcome{Start: outcome, Session: domain.SessionRecord{ID: lookup.Session}})
	}
	return outcome
}

// HostReset ends the starts sent to a server that was removed or paired
// again, and, when it was removed, the ones a person named it for: they never
// move to another server.
func (s *Service) HostReset(ctx context.Context, host string, removed bool) {
	active, err := s.cfg.Store.ListActiveQueuedStarts(ctx)
	if err != nil {
		s.cfg.Logger.Warn("queued start: list starts for a reset server", "host", host, "err", err)
		return
	}
	for _, q := range active {
		sent := q.SentTo != nil && q.SentTo.Host == host
		namedAndRemoved := removed && q.ServerNamed && q.Server == host
		if !sent && !namedAndRemoved {
			continue
		}
		if err := s.end(ctx, q, domain.QueuedStartFailed, rules.HostGoneReason(q, host, removed)); err != nil {
			s.cfg.Logger.Warn("queued start: end a start of a reset server", "id", q.ID, "host", host, "err", err)
		}
	}
}

// Dismiss hides a queued start that ended.
func (s *Service) Dismiss(ctx context.Context, id string) error {
	ok, err := s.cfg.Store.DismissQueuedStart(ctx, id)
	if err != nil {
		return err
	}
	if !ok {
		return apierr.Conflict("QUEUED_START_ACTIVE", "Only a queued start that ended can be dismissed.", nil)
	}
	return nil
}

// Idle reports that no queued start waits: the caller may sleep longer.
func (s *Service) Idle(ctx context.Context) bool {
	active, err := s.cfg.Store.ListActiveQueuedStarts(ctx)
	return err == nil && len(active) == 0
}

// errRowChanged is a write refused because the row changed since it was read
// (a cancel): the step is dropped and the next pass reads the new row.
var errRowChanged = errors.New("queued start: changed since it was read")

// Sweep settles starts a crash left half-made, ends the ones that waited too
// long, and starts the due ones that now have an account with room, oldest
// first. Sweeps never overlap, so a start this process is making is never
// mistaken for one a crash left.
func (s *Service) Sweep(ctx context.Context) error {
	s.mu.Lock()
	if s.sweeping {
		s.mu.Unlock()
		return nil
	}
	s.sweeping = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.sweeping = false
		s.mu.Unlock()
	}()
	starter := s.currentStarter()
	if starter == nil {
		return nil
	}
	active, err := s.cfg.Store.ListActiveQueuedStarts(ctx)
	if err != nil {
		return err
	}
	slices.SortFunc(active, func(a, b domain.QueuedStart) int {
		return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), cmp.Compare(a.ID, b.ID))
	})
	p := &pass{}
	var errs []error
	for _, q := range active {
		if ctx.Err() != nil {
			break
		}
		err := s.step(ctx, starter, q, p)
		if errors.Is(err, errRowChanged) {
			continue
		}
		if err != nil {
			errs = append(errs, errors.Errorf("queued start %s: %w", q.ID, err))
		}
	}
	return errors.Join(errs...)
}

type pass struct{ started int }

func (s *Service) step(ctx context.Context, starter Starter, q domain.QueuedStart, p *pass) error {
	if s.stepRunning(q.ID) {
		return nil
	}
	now := s.cfg.Clock()
	switch {
	case q.State == domain.QueuedStartStarting:
		return s.settle(ctx, starter, q)
	case rules.Expired(q, now):
		return s.end(ctx, q, domain.QueuedStartExpired, rules.ExpiredReason(q))
	case !rules.Due(q, now):
		return nil
	}
	facts, err := s.cfg.Checker.QueuedStartFacts(ctx, q)
	if err != nil {
		return err
	}
	if q.Files {
		facts.FilesKept = s.cfg.Files != nil && s.cfg.Files.HeldUploadsPresent(q.ID, q.Uploads)
	}
	q, verdict, reason := rules.Check(q, facts)
	switch verdict {
	case rules.Cancel:
		return s.end(ctx, q, domain.QueuedStartCancelled, reason)
	case rules.Fail:
		return s.end(ctx, q, domain.QueuedStartFailed, reason)
	}
	request, err := s.cfg.Store.GetQueuedStartRequest(ctx, q.ID)
	if err != nil {
		return err
	}
	if len(request) == 0 {
		return s.end(ctx, q, domain.QueuedStartFailed, "its request is no longer stored")
	}
	if q.Server != "" {
		return s.stepOnServer(ctx, starter, q, request, p, now)
	}
	if rec, ok := s.revivedAttempt(ctx, q); ok {
		// A person started an earlier attempt's failed session again: that
		// is the start, and no second worker is made beside it.
		return s.started(ctx, starter, q, request, rec)
	}
	decision, err := starter.Preview(ctx, q, request)
	if err != nil {
		s.cfg.Logger.Warn("queued start: could not ask Smart Routing; trying again", "id", q.ID, "failures", q.LookFailures+1, "err", err)
		return s.save(ctx, rules.LookFailed(q, errorText(err), now))
	}
	q = rules.Looked(q)
	if decision.Candidate == nil {
		if decision.AllUsedUp() {
			return s.save(ctx, rules.StillUsedUp(q, decision.EarliestResetAt, now))
		}
		return s.end(ctx, q, domain.QueuedStartFailed, "Smart Routing no longer picks a choice for it: "+decision.Detail)
	}
	account := decision.Candidate.AccountID
	if next := s.cfg.Pacer.NextFor(account, false, now); next.After(now) {
		return s.save(ctx, rules.Later(q, next, now))
	}
	if p.started >= rules.StartsPerPass || s.pressured(ctx) {
		return s.save(ctx, rules.Later(q, now.Add(rules.Stagger), now))
	}
	claimed := rules.Claim(q, now)
	if err := s.save(ctx, claimed); err != nil {
		return err
	}
	claimed.Revision++
	p.started++
	s.cfg.Pacer.Started(account, now)
	if claimed.Files {
		if err := s.cfg.Files.RestoreHeldUploads(ctx, claimed.ID, claimed.Uploads); err != nil {
			return s.end(ctx, claimed, domain.QueuedStartFailed, "the files it was given are no longer there")
		}
	}
	session, err := starter.Start(ctx, claimed, request)
	if err != nil {
		return s.startFailed(ctx, claimed, err)
	}
	rec, found, err := s.cfg.Store.GetSession(ctx, session)
	if err != nil {
		return err
	}
	return s.attempt(ctx, starter, claimed, request, rec, found)
}

// attempt acts on the session an attempt left: one that runs or is being
// set up started; one that failed or ended is tried again with a fresh
// request id, or fails with why; none means it waits again.
func (s *Service) attempt(ctx context.Context, starter Starter, q domain.QueuedStart, request []byte, rec domain.SessionRecord, found bool) error {
	switch rules.AttemptOf(rec, found) {
	case rules.Made:
		return s.started(ctx, starter, q, request, rec)
	case rules.Dead:
		reason := rules.DeadReason(rec)
		s.cfg.Logger.Warn("queued start: its worker did not start", "id", q.ID, "session", rec.ID, "reason", reason)
		return s.failedAttempt(ctx, q, reason, !rec.ClientRequestCommitted)
	}
	now := s.cfg.Clock()
	return s.save(ctx, rules.Requeue(q, now, now))
}

// settle resolves a start a crash left claimed: the request id says whether
// its session was made.
func (s *Service) settle(ctx context.Context, starter Starter, q domain.QueuedStart) error {
	if q.Server != "" {
		// A sent request is asked about on the next pass; one never sent
		// made nothing.
		now := s.cfg.Clock()
		s.cfg.Logger.Info("queued start: settling a server start a restart interrupted", "id", q.ID, "sent", q.SentTo != nil)
		return s.save(ctx, rules.Requeue(q, now, now))
	}
	rec, found, err := s.cfg.Store.GetSessionByClientRequestID(ctx, q.StartRequestID())
	if err != nil {
		return err
	}
	request, err := s.cfg.Store.GetQueuedStartRequest(ctx, q.ID)
	if err != nil {
		return err
	}
	s.cfg.Logger.Info("queued start: settling a start a restart interrupted", "id", q.ID, "session", rec.ID, "found", found)
	return s.attempt(ctx, starter, q, request, rec, found)
}

// started records the session q made, after the workflow it asked for: a
// start settled after a crash records it too, and one that could not be
// recorded is told, not hidden.
func (s *Service) started(ctx context.Context, starter Starter, q domain.QueuedStart, request []byte, rec domain.SessionRecord) error {
	pipelineErr := ""
	// A worker on a server runs no workflow, so none is recorded for it.
	if q.Server == "" {
		if err := starter.RecordPipeline(ctx, q, request, rec.ID); err != nil {
			pipelineErr = errorText(err)
			s.cfg.Logger.Error("queued start: record its workflow", "id", q.ID, "session", rec.ID, "err", err)
		}
	}
	done := rules.Started(q, rec.ID, s.cfg.Clock())
	if err := s.save(ctx, done); err != nil {
		return err
	}
	s.release(done)
	kept := s.endDeadAttempts(ctx, q, rec.ID)
	s.cfg.Logger.Info("queued start: started", "id", q.ID, "session", rec.ID, "parent_ended", done.ParentEnded, "kept_attempts", kept)
	s.notify(ctx, Outcome{Start: done, Session: rec, PipelineError: pipelineErr, KeptAttempts: kept})
	if done.ParentSessionID != "" && !done.ParentEnded && s.cfg.Tell != nil {
		text := "Queued start " + done.ID + " (" + cmp.Or(done.DisplayName, "a worker") + ") started as " + string(rec.ID) + " now that an account has room."
		if pipelineErr != "" {
			text += " Its workflow could not be recorded (" + pipelineErr + "), so it runs as an ordinary worker."
		}
		if len(kept) > 0 {
			text += " " + KeptAttemptsText(kept)
		}
		if err := s.cfg.Tell(ctx, done.ParentSessionID, "queued-start:"+done.ID+":started", text); err != nil {
			s.cfg.Logger.Warn("queued start: tell the session that asked", "id", q.ID, "err", err)
		}
	}
	return nil
}

// endDeadAttempts ends the sessions q's earlier attempts left behind, so
// none of them can be started again beside started. It returns those kept
// because their worktree has work in it.
func (s *Service) endDeadAttempts(ctx context.Context, q domain.QueuedStart, started domain.SessionID) []domain.SessionID {
	var kept []domain.SessionID
	for n := 1; n <= q.StartTries; n++ {
		prev, found, err := s.cfg.Store.GetSessionByClientRequestID(ctx, q.AttemptRequestID(n))
		if err != nil {
			s.cfg.Logger.Warn("queued start: read an earlier attempt", "id", q.ID, "attempt", n, "err", err)
			continue
		}
		if !found || prev.ID == started || prev.IsTerminated {
			continue
		}
		keep, err := s.cfg.Checker.EndDeadQueuedAttempt(ctx, prev.ID)
		if err != nil {
			s.cfg.Logger.Warn("queued start: end an earlier attempt", "id", q.ID, "session", prev.ID, "err", err)
			keep = true
		}
		if keep {
			kept = append(kept, prev.ID)
		}
	}
	return kept
}

// revivedAttempt is a session one of q's earlier attempts left as a failed
// start that runs again, because a person retried it.
func (s *Service) revivedAttempt(ctx context.Context, q domain.QueuedStart) (domain.SessionRecord, bool) {
	for n := 1; n <= q.StartTries; n++ {
		rec, found, err := s.cfg.Store.GetSessionByClientRequestID(ctx, q.AttemptRequestID(n))
		if err == nil && rules.AttemptOf(rec, found) == rules.Made {
			return rec, true
		}
	}
	return domain.SessionRecord{}, false
}

// KeptAttemptsText names the sessions earlier attempts left with work in
// their worktree.
func KeptAttemptsText(kept []domain.SessionID) string {
	ids := make([]string, len(kept))
	for i, id := range kept {
		ids[i] = string(id)
	}
	return "An earlier attempt (" + strings.Join(ids, ", ") + ") was kept because its worktree has work in it; end it once you no longer need it."
}

func (s *Service) startFailed(ctx context.Context, q domain.QueuedStart, err error) error {
	now := s.cfg.Clock()
	var api *apierr.Error
	if errors.As(err, &api) && api.Code == "ROUTING_MANUAL_CHOICE_REQUIRED" {
		// Routing refused again between the look and the start.
		decision, _ := api.Details["routingDecision"].(domain.RoutePreviewResult)
		if decision.AllUsedUp() {
			q = rules.StillUsedUp(q, decision.EarliestResetAt, now)
			q.State = domain.QueuedStartQueued
			return s.save(ctx, q)
		}
	}
	transient := !errors.As(err, &api) || api.Kind == apierr.KindInternal || api.Kind == apierr.KindUnavailable || api.Kind == apierr.KindTooManyRequests
	s.cfg.Logger.Warn("queued start: start failed", "id", q.ID, "transient", transient, "err", err)
	return s.failedAttempt(ctx, q, "the start failed: "+errorText(err), transient)
}

// failedAttempt tries a start that did not happen again, under its next
// request id, while it may; otherwise it fails with reason.
func (s *Service) failedAttempt(ctx context.Context, q domain.QueuedStart, reason string, transient bool) error {
	next := rules.StartFailed(q, reason, transient, s.cfg.Clock())
	if next.State.Active() {
		return s.save(ctx, next)
	}
	return s.end(ctx, q, domain.QueuedStartFailed, reason)
}

// end finishes q, drops what it kept and tells the people concerned.
func (s *Service) end(ctx context.Context, q domain.QueuedStart, state domain.QueuedStartState, reason string) error {
	done := rules.End(q, state, reason, s.cfg.Clock())
	if err := s.save(ctx, done); err != nil {
		return err
	}
	s.release(done)
	s.cfg.Logger.Info("queued start: ended", "id", q.ID, "state", state, "reason", reason)
	s.notify(ctx, Outcome{Start: done})
	if done.ParentSessionID != "" && s.cfg.Tell != nil {
		text := "Queued start " + done.ID + " (" + cmp.Or(done.DisplayName, "a worker") + ") did not start: " + done.Reason + "."
		if err := s.cfg.Tell(ctx, done.ParentSessionID, "queued-start:"+done.ID+":ended", text); err != nil {
			s.cfg.Logger.Info("queued start: tell the session that asked", "id", q.ID, "err", err)
		}
	}
	return nil
}

// save writes q at the revision it was read.
func (s *Service) save(ctx context.Context, q domain.QueuedStart) error {
	ok, err := s.cfg.Store.UpdateQueuedStart(ctx, q, q.Revision)
	if err != nil {
		return err
	}
	if !ok {
		return errRowChanged
	}
	return nil
}

func (s *Service) release(q domain.QueuedStart) {
	if !q.Files || s.cfg.Files == nil {
		return
	}
	if err := s.cfg.Files.ReleaseHold(q.ID); err != nil {
		s.cfg.Logger.Warn("queued start: release its files", "id", q.ID, "err", err)
	}
}

func (s *Service) notify(ctx context.Context, o Outcome) {
	if s.cfg.Notify != nil {
		s.cfg.Notify(ctx, o)
	}
}

func (s *Service) pressured(ctx context.Context) bool {
	if s.cfg.Pressured == nil {
		return false
	}
	pressured, err := s.cfg.Pressured(ctx)
	return err == nil && pressured
}

func errorText(err error) string {
	var api *apierr.Error
	if errors.As(err, &api) && api.Message != "" {
		return api.Message
	}
	return err.Error()
}

func newID() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "qs-" + hex.EncodeToString(b[:]), nil
}
