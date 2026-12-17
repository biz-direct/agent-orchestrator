package issuechain

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
)

const maxOrderedIssues = 100

// StartInput opts a worker into either an ordered or GitHub-linked chain.
type StartInput struct {
	Next        []int `json:"next,omitempty"`
	FreshWorker bool  `json:"freshWorker,omitempty"`
}

// ControlInput sets whether a chain may dispatch its next ticket.
type ControlInput struct {
	Paused bool `json:"paused"`
}

// Status describes the current issue and any pending handoff.
type Status struct {
	ID           domain.SessionID `json:"id"`
	WorkerID     domain.SessionID `json:"workerId"`
	Issue        int              `json:"issue"`
	PendingIssue int              `json:"pendingIssue,omitempty"`
	Remaining    []int            `json:"remaining,omitempty"`
	Paused       bool             `json:"paused"`
	Finished     bool             `json:"finished"`
	Reason       string           `json:"reason"`
}

// Store provides the durable chain, worker, and PR facts.
type Store interface {
	InsertIssueChain(context.Context, domain.IssueChain) (bool, error)
	GetIssueChain(context.Context, domain.SessionID) (domain.IssueChain, bool, error)
	UpdateIssueChain(context.Context, domain.IssueChain) error
	AdvanceIssueChain(context.Context, domain.IssueChain) error
	IssueChainReservation(context.Context, domain.IssueChain) (domain.SessionID, error)
	ListPendingIssueChains(context.Context) ([]domain.IssueChain, error)
	GetSession(context.Context, domain.SessionID) (domain.SessionRecord, bool, error)
	GetProject(context.Context, string) (domain.ProjectRecord, bool, error)
	ListSessions(context.Context, domain.ProjectID) ([]domain.SessionRecord, error)
	ListPRsBySession(context.Context, domain.SessionID) ([]domain.PullRequest, error)
}

// Tracker supplies authoritative issue closure and dependencies.
type Tracker interface {
	IssueChainTicket(context.Context, string, int) (domain.ChainIssue, error)
}

// Workers provides confirmed delivery and idempotent worker starts.
type Workers interface {
	Validate(context.Context, domain.SessionRecord, bool) error
	Ready(context.Context, domain.SessionRecord) error
	ContextWarning(context.Context, domain.SessionRecord) (string, error)
	Send(context.Context, domain.SessionID, string, string) (safeToRetry bool, err error)
	Accepted(context.Context, domain.SessionID, string, string) (bool, error)
	Spawn(context.Context, domain.SessionRecord, int, string) (domain.SessionID, error)
}

// Service reconciles serial ticket chains after verified merges.
type Service struct {
	store   Store
	tracker Tracker
	workers Workers
	report  func(context.Context, domain.IssueChain) error
	gate    sync.Mutex
}

// New constructs a reconciler without starting its loop.
func New(store Store, tracker Tracker, workers Workers, report func(context.Context, domain.IssueChain) error) *Service {
	return &Service{store: store, tracker: tracker, workers: workers, report: report}
}

// Start enables a chain on an existing issue worker.
func (s *Service) Start(ctx context.Context, id domain.SessionID, in StartInput) (Status, error) {
	s.gate.Lock()
	defer s.gate.Unlock()
	worker, found, err := s.store.GetSession(ctx, id)
	if err != nil {
		return Status{}, err
	}
	if !found || worker.IsTerminated || worker.IsTaskPreparation || worker.ProvisionState.WithDefault() != domain.SessionProvisionReady || worker.Kind != domain.KindWorker || worker.ProjectID == "" {
		return Status{}, apierr.Invalid("ISSUE_CHAIN_WORKER_REQUIRED", "Select a live project worker assigned to a GitHub issue", nil)
	}
	project, found, err := s.store.GetProject(ctx, string(worker.ProjectID))
	if err != nil {
		return Status{}, err
	}
	key := domain.RepositoryKey(project.RepoOriginURL)
	repo, github := strings.CutPrefix(key, "github.com/")
	issue := issueNumber(repo, worker.IssueID)
	if !found || !project.ArchivedAt.IsZero() || !github || issue == 0 || project.Kind.WithDefault() != domain.ProjectKindSingleRepo {
		return Status{}, apierr.Invalid("ISSUE_CHAIN_GITHUB_REQUIRED", "Issue chains require a worker assigned to an issue in a registered GitHub repository", nil)
	}
	seen := map[int]bool{issue: true}
	if len(in.Next) > maxOrderedIssues {
		return Status{}, apierr.Invalid("ISSUE_CHAIN_LIMIT", "An ordered chain can have at most 100 next issues", nil)
	}
	for _, n := range in.Next {
		if n <= 0 || seen[n] {
			return Status{}, apierr.Invalid("ISSUE_CHAIN_INVALID_ORDER", "Next issues must be positive, distinct issue numbers, not including the current issue", nil)
		}
		seen[n] = true
	}
	if err := s.workers.Validate(ctx, worker, in.FreshWorker); err != nil {
		return Status{}, err
	}
	c := domain.IssueChain{
		ID: id, ProjectID: worker.ProjectID, WorkerID: id, Repository: repo, Issue: issue,
		Ordered: len(in.Next) > 0, Fresh: in.FreshWorker, Remaining: in.Next, Reason: "waiting for the current issue's PR to merge",
	}
	inserted, err := s.store.InsertIssueChain(ctx, c)
	if err != nil {
		return Status{}, err
	}
	if !inserted {
		return Status{}, apierr.Conflict("ISSUE_CHAIN_EXISTS", "This worker already has a chain", nil)
	}
	return status(c), nil
}

// Get returns chain status by starting session ID.
func (s *Service) Get(ctx context.Context, id domain.SessionID) (Status, error) {
	c, err := s.lookup(ctx, id)
	return status(c), err
}

// Control pauses or resumes handoffs without changing the current ticket.
func (s *Service) Control(ctx context.Context, id domain.SessionID, in ControlInput) (Status, error) {
	s.gate.Lock()
	defer s.gate.Unlock()
	c, err := s.lookup(ctx, id)
	if err != nil {
		return Status{}, err
	}
	if c.Finished {
		return Status{}, apierr.Conflict("ISSUE_CHAIN_FINISHED", "The chain has ended", nil)
	}
	c.Paused = in.Paused
	return status(c), s.store.UpdateIssueChain(ctx, c)
}

func (s *Service) lookup(ctx context.Context, id domain.SessionID) (domain.IssueChain, error) {
	c, found, err := s.store.GetIssueChain(ctx, id)
	if err == nil && !found {
		err = apierr.NotFound("ISSUE_CHAIN_NOT_FOUND", "No issue chain is registered for this session")
	}
	return c, err
}

func status(c domain.IssueChain) Status {
	out := Status{ID: c.ID, WorkerID: c.WorkerID, Issue: c.Issue, Remaining: c.Remaining, Paused: c.Paused, Finished: c.Finished, Reason: c.Reason}
	if c.Handoff != nil {
		out.PendingIssue = c.Handoff.Issue
	}
	return out
}

// Run reconciles persisted chains until the daemon stops.
func (s *Service) Run(ctx context.Context, log *slog.Logger) {
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()
	for ctx.Err() == nil {
		chains, err := s.store.ListPendingIssueChains(ctx)
		if err != nil && ctx.Err() == nil {
			log.Warn("read pending issue chains", "err", err)
		}
		for _, c := range chains {
			step, cancel := context.WithTimeout(ctx, 45*time.Second)
			err := s.Reconcile(step, c.ID)
			cancel()
			if err != nil && ctx.Err() == nil {
				log.Warn("reconcile issue chain", "chain", c.ID, "err", err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// Reconcile checks one chain for a handoff and recovers any unfinished attempt.
func (s *Service) Reconcile(ctx context.Context, id domain.SessionID) error {
	s.gate.Lock()
	defer s.gate.Unlock()
	c, err := s.lookup(ctx, id)
	if err != nil {
		return err
	}
	if err := s.flushNotice(ctx, &c); err != nil || c.Paused || c.Finished {
		return err
	}
	project, found, err := s.store.GetProject(ctx, string(c.ProjectID))
	if err != nil {
		return err
	}
	if !found || !project.ArchivedAt.IsZero() || domain.RepositoryKey(project.RepoOriginURL) != "github.com/"+c.Repository {
		return s.finish(ctx, &c, "stopped: the registered GitHub project changed or is archived")
	}
	if !slices.Contains(c.Completed, c.Issue) {
		ok, err := s.observeMerge(ctx, &c)
		if err != nil || !ok {
			return err
		}
	}
	if c.Handoff == nil {
		n, err := s.nextIssue(ctx, &c)
		if err != nil || n == 0 {
			return err
		}
		c.Handoff = &domain.IssueChainHandoff{Issue: n}
		if err := s.store.UpdateIssueChain(ctx, c); err != nil {
			return err
		}
	}
	return s.handoff(ctx, &c)
}

func (s *Service) observeMerge(ctx context.Context, c *domain.IssueChain) (bool, error) {
	prs, err := s.store.ListPRsBySession(ctx, c.WorkerID)
	if err != nil {
		return false, err
	}
	ticket, err := s.tracker.IssueChainTicket(ctx, c.Repository, c.Issue)
	if err != nil {
		return false, s.reportError(ctx, c, fmt.Sprintf("waiting: cannot verify GitHub state for #%d", c.Issue), err)
	}
	var matched, open, closedUnmerged bool
	for _, pr := range prs {
		if !strings.EqualFold(pr.Repo, c.Repository) || pr.Host != "github.com" || slices.Contains(c.PriorPRs, pr.URL) {
			continue
		}
		switch {
		case pr.Merged:
			matched = matched || (ticket.ClosingPR != "" && (ticket.ClosingPR == pr.URL || ticket.ClosingPR == pr.HTMLURL)) ||
				(ticket.ClosingSHA != "" && ticket.ClosingSHA == pr.MergeCommitSHA)
		case pr.Closed:
			closedUnmerged = true
		default:
			open = true
		}
	}
	if !matched {
		if _, found, err := s.store.GetSession(ctx, c.WorkerID); err != nil {
			return false, err
		} else if !found {
			return false, s.note(ctx, c, fmt.Sprintf("waiting: worker %s is gone before a merge for #%d could be confirmed", c.WorkerID, c.Issue))
		}
	}
	if !ticket.Closed {
		if closedUnmerged && !open {
			return false, s.finish(ctx, c, fmt.Sprintf("stopped: the tracked PR for #%d closed without merging", c.Issue))
		}
		return false, nil
	}
	if ticket.Cancelled || ticket.ClosingPR == "" && ticket.ClosingSHA == "" {
		return false, s.finish(ctx, c, fmt.Sprintf("stopped: #%d closed without a verified PR merge", c.Issue))
	}
	if !matched {
		return false, s.note(ctx, c, fmt.Sprintf("waiting: the close event for #%d has no matching tracked merged PR", c.Issue))
	}
	c.Completed = append(c.Completed, c.Issue)
	if !c.Ordered {
		for _, dependent := range ticket.Dependents {
			if !strings.EqualFold(dependent.Repository, c.Repository) {
				return false, s.finish(ctx, c, "stopped: cross-repository dependents require a manual handoff")
			}
			if !slices.Contains(c.Completed, dependent.Number) && !slices.Contains(c.Remaining, dependent.Number) {
				c.Remaining = append(c.Remaining, dependent.Number)
			}
		}
		slices.Sort(c.Remaining)
	}
	c.PriorPRs = c.PriorPRs[:0]
	for _, pr := range prs {
		c.PriorPRs = append(c.PriorPRs, pr.URL)
	}
	return true, s.store.UpdateIssueChain(ctx, *c)
}

func (s *Service) nextIssue(ctx context.Context, c *domain.IssueChain) (int, error) {
	if len(c.Remaining) == 0 {
		return 0, s.finish(ctx, c, fmt.Sprintf("finished after #%d", c.Issue))
	}
	candidates := c.Remaining
	if c.Ordered {
		candidates = candidates[:1]
	}
	for _, n := range candidates {
		ready, err := s.eligible(ctx, c, n)
		if err != nil || c.Finished {
			return 0, err
		}
		if ready {
			return n, nil
		}
	}
	return 0, s.note(ctx, c, "waiting for the remaining issues' blockers to close")
}

func (s *Service) eligible(ctx context.Context, c *domain.IssueChain, n int) (bool, error) {
	ticket, err := s.tracker.IssueChainTicket(ctx, c.Repository, n)
	if err != nil {
		return false, s.reportError(ctx, c, fmt.Sprintf("waiting: cannot verify GitHub dependencies for #%d", n), err)
	}
	if ticket.Closed {
		return false, s.finish(ctx, c, fmt.Sprintf("stopped: next issue #%d was closed before handoff", n))
	}
	for _, blocker := range ticket.BlockedBy {
		if !blocker.Closed {
			return false, nil
		}
	}
	return true, nil
}

func (s *Service) handoff(ctx context.Context, c *domain.IssueChain) error {
	h := c.Handoff
	key := fmt.Sprintf("issue-chain:%s:%d", c.ID, h.Issue)
	if h.Attempted && !c.Fresh && h.Mode == domain.SessionModeTUI {
		yes, err := s.workers.Accepted(ctx, c.WorkerID, h.LaunchID, key)
		if err != nil {
			return err
		}
		if yes {
			return s.advanced(ctx, c, c.WorkerID)
		}
		return s.note(ctx, c, fmt.Sprintf("paused at handoff to #%d: terminal delivery is unconfirmed; AO will check for a receipt but will not resend", h.Issue))
	}
	worker, found, err := s.store.GetSession(ctx, c.WorkerID)
	if err != nil {
		return err
	}
	if !found || !c.Fresh && worker.IsTerminated {
		return s.note(ctx, c, fmt.Sprintf("waiting to start #%d: worker %s is gone", h.Issue, c.WorkerID))
	}
	if h.Attempted && !c.Fresh && domain.NormalizeSessionMode(worker.Mode) != h.Mode {
		return s.note(ctx, c, fmt.Sprintf("waiting to start #%d: the worker changed interface before delivery could be confirmed", h.Issue))
	}
	if !h.Attempted {
		eligible, err := s.eligible(ctx, c, h.Issue)
		if err != nil || c.Finished {
			return err
		}
		if !eligible {
			return s.note(ctx, c, fmt.Sprintf("waiting to start #%d: it is blocked", h.Issue))
		}
	}
	if owner, err := s.store.IssueChainReservation(ctx, *c); err != nil {
		return err
	} else if owner != "" {
		return s.note(ctx, c, fmt.Sprintf("waiting to start #%d: another chain has reserved it for %s", h.Issue, owner))
	}
	sessions, err := s.store.ListSessions(ctx, c.ProjectID)
	if err != nil {
		return err
	}
	for _, other := range sessions {
		if other.ID != c.WorkerID && other.Kind == domain.KindWorker && !other.IsTerminated &&
			issueNumber(c.Repository, other.IssueID) == h.Issue && other.ClientRequestID != key {
			return s.note(ctx, c, fmt.Sprintf("waiting to start #%d: already owned by %s", h.Issue, other.ID))
		}
	}
	if c.Fresh {
		h.Attempted = true
		if err := s.store.UpdateIssueChain(ctx, *c); err != nil {
			return err
		}
		id, err := s.workers.Spawn(ctx, worker, h.Issue, key)
		if err != nil {
			return s.waitError(ctx, c, "fresh worker did not start", err)
		}
		c.PriorPRs = nil
		return s.advanced(ctx, c, id)
	}
	if !h.Attempted {
		if err := s.workers.Ready(ctx, worker); err != nil {
			return s.waitError(ctx, c, "worker could not be woken or is not ready", err)
		}
		worker, found, err = s.store.GetSession(ctx, c.WorkerID)
		if err != nil || !found {
			return err
		}
		h.Context, err = s.workers.ContextWarning(ctx, worker)
		if err != nil {
			return s.waitError(ctx, c, "could not check worker context", err)
		}
		h.Attempted = true
		h.LaunchID = worker.Metadata.RuntimeLaunchID
		h.Mode = domain.NormalizeSessionMode(worker.Mode)
		if err := s.store.UpdateIssueChain(ctx, *c); err != nil {
			return err
		}
	}
	message := fmt.Sprintf("Orchestrator issue chain: #%d is complete. Start issue https://github.com/%s/issues/%d. Read the issue and its linked context, fetch and rebase your work on the repository's current default branch, and open a new PR that closes #%d. Do not reuse the previous PR or merge anything. The new issue URL supersedes any previous issue in your environment or conversation.", c.Issue, c.Repository, h.Issue, h.Issue)
	retry, err := s.workers.Send(ctx, c.WorkerID, message, key)
	if err != nil {
		if retry {
			h.Attempted = false
		} else if h.Mode == domain.SessionModeTUI && ctx.Err() == nil {
			yes, readErr := s.workers.Accepted(ctx, c.WorkerID, h.LaunchID, key)
			if readErr == nil && yes {
				return s.advanced(ctx, c, c.WorkerID)
			}
		}
		return s.waitError(ctx, c, "delivery did not confirm", err)
	}
	return s.advanced(ctx, c, c.WorkerID)
}

func (s *Service) advanced(ctx context.Context, c *domain.IssueChain, worker domain.SessionID) error {
	h := c.Handoff
	from := c.Issue
	c.Issue, c.WorkerID, c.Handoff = h.Issue, worker, nil
	c.Remaining = slices.DeleteFunc(c.Remaining, func(n int) bool { return n == c.Issue })
	c.Reason = fmt.Sprintf("advanced #%d → #%d with worker %s%s", from, c.Issue, worker, h.Context)
	c.Sequence++
	c.Notice = &domain.IssueChainNotice{WorkerID: worker, Note: c.Reason}
	if err := s.store.AdvanceIssueChain(ctx, *c); err != nil {
		return err
	}
	return s.flushNotice(ctx, c)
}

func (s *Service) waitError(ctx context.Context, c *domain.IssueChain, description string, cause error) error {
	return s.reportError(ctx, c, fmt.Sprintf("waiting to start #%d: %s", c.Handoff.Issue, description), cause)
}

func (s *Service) reportError(ctx context.Context, c *domain.IssueChain, reason string, cause error) error {
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	if err := s.note(writeCtx, c, reason); err != nil {
		return err
	}
	return cause
}

func (s *Service) finish(ctx context.Context, c *domain.IssueChain, reason string) error {
	c.Finished = true
	return s.note(ctx, c, reason)
}

func (s *Service) note(ctx context.Context, c *domain.IssueChain, reason string) error {
	if c.Reason != reason {
		c.Reason = reason
		c.Sequence++
		c.Notice = &domain.IssueChainNotice{WorkerID: c.WorkerID, Note: reason}
	}
	if err := s.store.UpdateIssueChain(ctx, *c); err != nil {
		return err
	}
	return s.flushNotice(ctx, c)
}

func (s *Service) flushNotice(ctx context.Context, c *domain.IssueChain) error {
	if c.Notice == nil {
		return nil
	}
	if err := s.report(ctx, *c); err != nil {
		return err
	}
	c.Notice = nil
	return s.store.UpdateIssueChain(ctx, *c)
}

func issueNumber(repo string, issue domain.IssueID) int {
	value := string(issue)
	if ref, n, ok := strings.Cut(value, "#"); ok {
		if !strings.EqualFold(ref, repo) {
			return 0
		}
		value = n
	}
	n, err := strconv.Atoi(value)
	if err != nil || n <= 0 {
		return 0
	}
	return n
}
