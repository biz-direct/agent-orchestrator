package queuedstart

import (
	"context"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	rules "github.com/aoagents/agent-orchestrator/backend/internal/queuedstart"
)

// stepOnServer makes or checks a due start that waits for a server. A request
// that may have reached its server is only ever asked about, or sent again,
// there; a fresh one is placed again (unless a person named the server) and
// sent. The server call runs outside the pass, so a slow or stuck server
// holds up no other start.
func (s *Service) stepOnServer(ctx context.Context, starter Starter, q domain.QueuedStart, request []byte, p *pass, now time.Time) error {
	server, ok := starter.(ServerStarter)
	if !ok {
		return s.end(ctx, q, domain.QueuedStartFailed, "this build cannot start a worker on a server")
	}
	key := "server:" + q.Server
	fresh := q.SentTo == nil
	if fresh {
		if next := s.cfg.Pacer.NextFor(key, false, now); next.After(now) {
			return s.save(ctx, rules.Later(q, next, now))
		}
	}
	if p.started >= rules.StartsPerPass || (fresh && s.pressured(ctx)) {
		return s.save(ctx, rules.Later(q, now.Add(rules.Stagger), now))
	}
	p.started++
	if fresh {
		s.cfg.Pacer.Started(key, now)
	}
	s.runServerStep(ctx, q.ID, func(ctx context.Context) error {
		if fresh {
			return s.sendFresh(ctx, starter, server, q, request)
		}
		return s.resolveSent(ctx, starter, server, q, request)
	})
	return nil
}

// runServerStep runs one start's server step in the background, at most one
// per start; the pass skips a start whose step still runs.
func (s *Service) runServerStep(ctx context.Context, id string, fn func(context.Context) error) {
	s.mu.Lock()
	if s.onServer[id] {
		s.mu.Unlock()
		return
	}
	s.onServer[id] = true
	s.serverSteps.Add(1)
	s.mu.Unlock()
	go func() {
		defer func() {
			s.mu.Lock()
			delete(s.onServer, id)
			s.mu.Unlock()
			s.serverSteps.Done()
		}()
		if err := fn(ctx); err != nil && !errors.Is(err, errRowChanged) && ctx.Err() == nil {
			s.cfg.Logger.Warn("queued start: server step failed", "id", id, "err", err)
		}
	}()
}

func (s *Service) stepRunning(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.onServer[id]
}

// sendFresh claims q and sends its request, recording it before it goes.
func (s *Service) sendFresh(ctx context.Context, starter Starter, server ServerStarter, q domain.QueuedStart, request []byte) error {
	claimed := rules.Claim(q, s.cfg.Clock())
	if err := s.save(ctx, claimed); err != nil {
		return err
	}
	claimed.Revision++
	record := func(host, hostID string, body []byte) error {
		next := rules.Sent(claimed, host, hostID, body, s.cfg.Clock())
		if err := s.save(ctx, next); err != nil {
			return err
		}
		next.Revision++
		claimed = next
		return nil
	}
	unsent := func() error {
		if claimed.SentTo == nil {
			return nil
		}
		next := rules.Unsent(claimed, s.cfg.Clock())
		if err := s.save(ctx, next); err != nil {
			return err
		}
		next.Revision++
		claimed = next
		return nil
	}
	session, err := server.StartOnServer(ctx, claimed, request, record, unsent)
	return s.serverAttempt(ctx, starter, claimed, request, session, err)
}

// resolveSent settles a request that may have reached its server, there and
// only there. A server that can be asked says whether it made the worker:
// made is adopted, a start that failed there is tried again under a new id,
// one still being handled waits. Not made, or a server that cannot be asked,
// gets the same request again, which the server answers with the worker it
// already made under that id; only while it surely remembers the id. Only a
// refusal that proves no worker lets the start go to another server.
func (s *Service) resolveSent(ctx context.Context, starter Starter, server ServerStarter, q domain.QueuedStart, request []byte) error {
	host := q.SentTo.Host
	lookup, err := server.LookupOnServer(ctx, q)
	if err != nil {
		return s.serverAttempt(ctx, starter, q, request, "", err)
	}
	now := s.cfg.Clock()
	window := rules.ResendWindow(lookup.RetentionDays, lookup.Supported)
	if lookup.Supported {
		switch {
		case lookup.Exists && lookup.Committed && lookup.Session != "":
			return s.started(ctx, starter, q, request, domain.SessionRecord{ID: lookup.Session})
		case lookup.Exists && lookup.Ended && !lookup.Committed:
			return s.failedAttempt(ctx, rules.Unsent(q, now), "server "+host+" could not finish starting it", true)
		case lookup.Exists:
			return s.save(ctx, rules.Held(q, "server "+host+" holds a start under this request that did not finish or is not this computer's; "+rules.MayBeRunning(host), now))
		case lookup.InProgress:
			return s.save(ctx, rules.ServerWaits(q, "server "+host+" is still handling this start; it is asked again there, and only there", now))
		}
	}
	if rules.ResendClosed(q, window, now) {
		return s.end(ctx, q, domain.QueuedStartFailed, "server "+host+" no longer surely remembers this start's request; "+rules.MayBeRunning(host))
	}
	claimed := rules.Claim(q, now)
	if err := s.save(ctx, claimed); err != nil {
		return err
	}
	claimed.Revision++
	session, err := server.ResendOnServer(ctx, claimed, request)
	return s.serverAttempt(ctx, starter, claimed, request, session, err)
}

// serverAttempt acts on what a start on a server came to. Only a real refusal
// counts as a try; a request that may have reached the server stays there,
// and one the server proved holds no worker is forgotten.
func (s *Service) serverAttempt(ctx context.Context, starter Starter, q domain.QueuedStart, request []byte, session domain.SessionID, err error) error {
	now := s.cfg.Clock()
	if err == nil {
		return s.started(ctx, starter, q, request, domain.SessionRecord{ID: session})
	}
	if errors.Is(err, errRowChanged) {
		return err
	}
	var attempt *rules.ServerAttemptError
	typed := errors.As(err, &attempt)
	if !typed {
		attempt = &rules.ServerAttemptError{Outcome: rules.ServerRefused, Server: q.Server, Reason: "the start failed: " + errorText(err), Err: err}
		if q.SentTo != nil {
			attempt.Outcome = rules.ServerUnknown
		}
	}
	if attempt.NoWorker && attempt.Outcome != rules.ServerUnknown && attempt.Outcome != rules.ServerUncertain {
		q = rules.Unsent(q, now)
	}
	s.cfg.Logger.Warn("queued start: server start did not report a worker", "id", q.ID, "server", attempt.Server, "outcome", attempt.Outcome, "err", err)
	switch attempt.Outcome {
	case rules.ServerUnknown:
		if q.SentTo == nil {
			return s.save(ctx, rules.ServerWaits(q, attempt.Reason, now))
		}
		return s.save(ctx, rules.ServerWaits(q, rules.NoAnswer(q.SentTo.Host), now))
	case rules.ServerUncertain:
		return s.save(ctx, rules.Held(q, attempt.Reason, now))
	case rules.ServerWait:
		return s.save(ctx, rules.ServerWaits(q, attempt.Reason, now))
	case rules.ServerUsedUp:
		next := rules.StillUsedUp(rules.Unsent(q, now), attempt.ResetsAt, now)
		next.State = domain.QueuedStartQueued
		return s.save(ctx, next)
	case rules.ServerGone:
		return s.end(ctx, q, domain.QueuedStartFailed, attempt.Reason)
	}
	// An error this computer could not place is tried once more.
	return s.failedAttempt(ctx, rules.Unsent(q, now), attempt.Reason, !typed)
}
