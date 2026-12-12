package session

import (
	"context"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
)

type terminatedDelegatedLister interface {
	ListTerminatedDelegatedSessions(ctx context.Context) ([]domain.ArchivedSession, error)
}

type sessionAndBranchDeleter interface {
	DeleteSessionAndBranch(ctx context.Context, id domain.SessionID, cleanup bool) (keptBranch string, err error)
}

// ExpiredDelegatedSession is a remote worker past its retention period.
// Reason says why it could not be deleted now, or why its deleted session's
// branch was kept.
type ExpiredDelegatedSession struct {
	ID           domain.SessionID
	TerminatedAt time.Time
	Deleted      bool
	Reason       string
}

// ExpireDelegated permanently deletes, with their local branch, the sessions
// a controller placed here that were terminated at least retention ago. A
// delete refused now, such as for a worktree with uncommitted changes, is
// reported and left for a later pass. Branches are deleted when their commits
// are on a remote or their tip matches a PR whose merge commit is on the remote.
func (s *Service) ExpireDelegated(ctx context.Context, retention time.Duration) ([]ExpiredDelegatedSession, error) {
	lister, ok := s.store.(terminatedDelegatedLister)
	deleter, canDelete := s.manager.(sessionAndBranchDeleter)
	if !ok || !canDelete {
		return nil, apierr.NotImplemented("SESSION_EXPIRY_UNSUPPORTED", "This daemon cannot expire remote workers")
	}
	if retention <= 0 {
		return nil, apierr.Invalid("SESSION_EXPIRY_INVALID", "retentionDays must be at least 1", nil)
	}
	sessions, err := lister.ListTerminatedDelegatedSessions(ctx)
	if err != nil {
		return nil, err
	}
	cutoff := s.now().Add(-retention)
	out := []ExpiredDelegatedSession{}
	for _, sess := range sessions {
		if ctx.Err() != nil {
			return out, ctx.Err()
		}
		if sess.ArchivedAt.After(cutoff) {
			continue
		}
		expired := ExpiredDelegatedSession{ID: sess.ID, TerminatedAt: sess.ArchivedAt}
		keptBranch, err := deleter.DeleteSessionAndBranch(ctx, sess.ID, true)
		if err != nil {
			err = toAPIError(err)
		}
		var apiErr *apierr.Error
		switch {
		case err == nil:
			expired.Deleted, expired.Reason = true, keptBranch
			s.cancelTitleRefinement(sess.ID)
			s.deleteArtifactDir(ctx, sess.ID)
			s.forgetKeptArtifacts(ctx, sess.ID)
		case errors.As(err, &apiErr) && apiErr.Kind == apierr.KindNotFound:
			continue
		case errors.As(err, &apiErr):
			expired.Reason = apiErr.Message
		default:
			expired.Reason = err.Error()
		}
		out = append(out, expired)
	}
	return out, nil
}
