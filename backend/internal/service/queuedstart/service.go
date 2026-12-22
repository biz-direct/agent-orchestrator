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
	InsertQueuedStart(ctx context.Context, q domain.QueuedStart, request []byte) error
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
}

// Checker reads what a start checks just before it is made.
type Checker interface {
	QueuedStartFacts(ctx context.Context, q domain.QueuedStart) (rules.Facts, error)
}

// Files keeps the uploads of a queued start until it ends.
type Files interface {
	HoldUploads(ctx context.Context, hold string, uploads []string) error
	RestoreHeldUploads(ctx context.Context, hold string, uploads []string) error
	HeldUploadsPresent(hold string, uploads []string) bool
	ReleaseHold(hold string) error
}

// Outcome is a queued start that ended, for the notification and the session
// that asked for it.
type Outcome struct {
	Start domain.QueuedStart
	// Session is the session it made, when it started.
	Session domain.SessionRecord
}

// Config wires the service.
type Config struct {
	Store   Store
	Checker Checker
	Files   Files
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
	return &Service{cfg: cfg, wake: make(chan struct{}, 1)}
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
	// parent, issue, name, category and the uploads it names.
	Start domain.QueuedStart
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
	if !in.Decision.AllUsedUp() {
		return domain.QueuedStart{}, apierr.Conflict("QUEUED_START_NOT_USED_UP", "Only a start refused because every eligible account is used up can wait for one to have room.", nil)
	}
	if existing, found, err := s.cfg.Store.GetQueuedStartByClientRequest(ctx, in.Start.ClientRequestID); err != nil {
		return domain.QueuedStart{}, err
	} else if found {
		return existing, nil
	}
	count, err := s.cfg.Store.CountActiveQueuedStarts(ctx, in.Start.ProjectID)
	if err != nil {
		return domain.QueuedStart{}, err
	}
	if count >= rules.MaxPerProject {
		return domain.QueuedStart{}, apierr.Conflict("QUEUED_STARTS_FULL",
			"This project already has 20 starts waiting for an account with room. Cancel one, or start this task with a harness, model or account of your choice.", nil)
	}
	id, err := newID()
	if err != nil {
		return domain.QueuedStart{}, err
	}
	q := in.Start
	q.ID, q.Files = id, len(q.Uploads) > 0
	q = rules.New(q, in.Decision.EarliestResetAt, s.cfg.Clock())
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
	if err := s.cfg.Store.InsertQueuedStart(ctx, q, in.Request); err != nil {
		if q.Files {
			_ = s.cfg.Files.ReleaseHold(q.ID)
		}
		return domain.QueuedStart{}, err
	}
	stored, _, err := s.cfg.Store.GetQueuedStart(ctx, q.ID)
	if err != nil {
		return domain.QueuedStart{}, err
	}
	s.cfg.Logger.Info("queued start: waiting for an account with room", "id", q.ID, "project", q.ProjectID, "resets_at", q.ResetsAt)
	s.signal()
	return stored, nil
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
			return ended, nil
		}
	}
	return domain.QueuedStart{}, apierr.Conflict("QUEUED_START_BUSY", "This queued start changed while it was cancelled; try again.", nil)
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
	now := s.cfg.Clock()
	switch {
	case q.State == domain.QueuedStartStarting:
		return s.settle(ctx, q)
	case rules.Expired(q, now):
		return s.end(ctx, q, domain.QueuedStartExpired, "no eligible account had room within 8 days")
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
	decision, err := starter.Preview(ctx, q, request)
	if err != nil {
		return s.save(ctx, rules.Later(q, now.Add(rules.StartRetry), now))
	}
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
	return s.started(ctx, claimed, session)
}

// settle resolves a start a crash left claimed: the request id says whether
// its session was made.
func (s *Service) settle(ctx context.Context, q domain.QueuedStart) error {
	rec, found, err := s.cfg.Store.GetSessionByClientRequestID(ctx, q.StartRequestID())
	if err != nil {
		return err
	}
	if found {
		s.cfg.Logger.Info("queued start: made before a restart", "id", q.ID, "session", rec.ID)
		return s.started(ctx, q, rec.ID)
	}
	now := s.cfg.Clock()
	s.cfg.Logger.Info("queued start: not made before a restart; waiting again", "id", q.ID)
	return s.save(ctx, rules.Requeue(q, now, now))
}

func (s *Service) started(ctx context.Context, q domain.QueuedStart, session domain.SessionID) error {
	done := rules.Started(q, session, s.cfg.Clock())
	if err := s.save(ctx, done); err != nil {
		return err
	}
	s.release(done)
	rec, _, err := s.cfg.Store.GetSession(ctx, session)
	if err != nil {
		s.cfg.Logger.Warn("queued start: read the started session", "id", q.ID, "err", err)
	}
	s.cfg.Logger.Info("queued start: started", "id", q.ID, "session", session, "parent_ended", done.ParentEnded)
	s.notify(ctx, Outcome{Start: done, Session: rec})
	if done.ParentSessionID != "" && !done.ParentEnded && s.cfg.Tell != nil {
		text := "Queued start " + done.ID + " (" + cmp.Or(done.DisplayName, "a worker") + ") started as " + string(session) + " now that an account has room."
		if err := s.cfg.Tell(ctx, done.ParentSessionID, "queued-start:"+done.ID+":started", text); err != nil {
			s.cfg.Logger.Warn("queued start: tell the session that asked", "id", q.ID, "err", err)
		}
	}
	return nil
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
	next := rules.StartFailed(q, errorText(err), transient, now)
	if next.State.Active() {
		s.cfg.Logger.Warn("queued start: start failed; trying again", "id", q.ID, "err", err)
		return s.save(ctx, next)
	}
	return s.end(ctx, q, domain.QueuedStartFailed, "the start failed: "+errorText(err))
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
