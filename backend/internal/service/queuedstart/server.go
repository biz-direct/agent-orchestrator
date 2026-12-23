package queuedstart

import (
	"context"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	rules "github.com/aoagents/agent-orchestrator/backend/internal/queuedstart"
)

// stepOnServer makes or checks a due start that waits for a server. A request
// that may have reached its server is only ever asked about there; a fresh
// one is placed again (unless a person named the server) and sent.
func (s *Service) stepOnServer(ctx context.Context, starter Starter, q domain.QueuedStart, request []byte, p *pass, now time.Time) error {
	server, ok := starter.(ServerStarter)
	if !ok {
		return s.end(ctx, q, domain.QueuedStartFailed, "this build cannot start a worker on a server")
	}
	if q.SentTo != nil {
		return s.resolveSent(ctx, starter, server, q, request, p, now)
	}
	key := "server:" + q.Server
	if next := s.cfg.Pacer.NextFor(key, false, now); next.After(now) {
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
	s.cfg.Pacer.Started(key, now)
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

// resolveSent settles a request that may have reached its server. A server
// that can be asked says whether it made the worker: made is adopted, not made
// is sent fresh. One that cannot be asked gets the same body again, while the
// server must still remember the request id.
func (s *Service) resolveSent(ctx context.Context, starter Starter, server ServerStarter, q domain.QueuedStart, request []byte, p *pass, now time.Time) error {
	host := q.SentTo.Host
	lookup, err := server.LookupOnServer(ctx, q)
	if err != nil {
		return s.serverAttempt(ctx, starter, q, request, "", err)
	}
	if lookup.Supported {
		switch {
		case lookup.Exists && lookup.Session != "" && lookup.Committed:
			return s.started(ctx, starter, q, request, domain.SessionRecord{ID: lookup.Session})
		case lookup.Exists:
			return s.save(ctx, rules.Held(q, "server "+host+" holds a start under this request that did not finish or is not this computer's; "+rules.MayBeRunning(host), now))
		case rules.ResendClosed(q, rules.ResendWindow(lookup.RetentionDays, true), now):
			return s.end(ctx, q, domain.QueuedStartFailed, "server "+host+" no longer remembers this start's request; "+rules.MayBeRunning(host))
		}
		// The server made nothing under it: start afresh, still uncounted.
		return s.save(ctx, rules.Requeue(rules.Unsent(q, now), now, now))
	}
	if rules.ResendClosed(q, rules.ResendWindow(0, false), now) {
		return s.end(ctx, q, domain.QueuedStartFailed, "server "+host+" gave no answer while it could still be asked safely; "+rules.MayBeRunning(host))
	}
	if p.started >= rules.StartsPerPass {
		return s.save(ctx, rules.Later(q, now.Add(rules.Stagger), now))
	}
	claimed := rules.Claim(q, now)
	if err := s.save(ctx, claimed); err != nil {
		return err
	}
	claimed.Revision++
	p.started++
	session, err := server.ResendOnServer(ctx, claimed, request)
	return s.serverAttempt(ctx, starter, claimed, request, session, err)
}

// serverAttempt acts on what a start on a server came to. Only a real refusal
// counts as a try; a request that may have reached the server stays there.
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
