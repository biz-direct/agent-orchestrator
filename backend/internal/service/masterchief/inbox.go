package masterchief

import (
	"context"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
)

const (
	maxInboxItems = 500
	maxSnooze     = 30 * 24 * time.Hour
)

// InboxAction is a person's handling of an inbox item. Acknowledging is never
// approval of the task behind it.
type InboxAction string

// Inbox actions a person can take.
const (
	InboxAcknowledge InboxAction = "acknowledge"
	InboxSnooze      InboxAction = "snooze"
	InboxResolve     InboxAction = "resolve"
	InboxReopen      InboxAction = "reopen"
)

// InboxEntry is an item with what the inbox shows beside it.
type InboxEntry struct {
	domain.InboxItem
	Effective   domain.InboxState
	ProjectName string
	SessionName string
	Owner       string
}

// InboxPage is the whole decision inbox, in the order it is worked.
type InboxPage struct {
	Items      []InboxEntry
	ObservedAt time.Time
	// Ingested is false while MasterChief is paused: the page shows what was
	// already taken in, without new evidence.
	Ingested bool
	// Partial is true when new evidence could not be read or more items exist than are shown.
	Partial bool
}

// Inbox takes in new worker reports while active, then lists every item. It
// writes only MasterChief's own items, never a report or its delivery.
func (s *Service) Inbox(ctx context.Context, caller Caller) (InboxPage, error) {
	chief, err := s.Authorize(ctx, caller, domain.MasterChiefActionInboxRead)
	if err != nil {
		return InboxPage{}, err
	}
	now := s.d.Clock()
	page := InboxPage{ObservedAt: now}
	workers, workersErr := s.d.Store.LiveWorkerLatestReports(ctx, maxBriefingWorkers)
	if workersErr != nil {
		s.d.Logger.Warn("masterchief: list worker reports", "error", workersErr)
		page.Partial = true
	}
	if chief.Active && workersErr == nil {
		page.Ingested = true
		for _, w := range workers {
			if w.ReportID == "" || w.ReportedAt == nil {
				continue
			}
			if err := s.ingest(ctx, w, now); err != nil {
				s.d.Logger.Warn("masterchief: ingest report", "session", w.SessionID, "error", err)
				page.Partial = true
			}
		}
	}
	items, err := s.d.Store.MasterChiefInboxItems(ctx, maxInboxItems+1)
	if err != nil {
		return InboxPage{}, errors.Errorf("list inbox: %w", err)
	}
	if len(items) > maxInboxItems {
		items, page.Partial = items[:maxInboxItems], true
	}
	names := s.projectNames(ctx)
	bySession := map[domain.SessionID]domain.WorkerLatestReport{}
	for _, w := range workers {
		bySession[w.SessionID] = w
	}
	for _, item := range items {
		entry := InboxEntry{InboxItem: item, Effective: item.EffectiveState(now), ProjectName: names[item.ProjectID], SessionName: string(item.SessionID)}
		if entry.ProjectName == "" {
			entry.ProjectName = string(item.ProjectID)
		}
		if w, ok := bySession[item.SessionID]; ok {
			if name := strings.TrimSpace(w.DisplayName); name != "" {
				entry.SessionName = name
			}
			entry.Owner = strings.TrimSpace(w.OwnerName)
		}
		page.Items = append(page.Items, entry)
	}
	sortInbox(page.Items)
	return page, nil
}

func (s *Service) ingest(ctx context.Context, w domain.WorkerLatestReport, now time.Time) error {
	category := domain.CategoryOfReport(w.ReportState)
	item, found, err := s.d.Store.MasterChiefInboxItemBySource(ctx, w.ProjectID, w.SessionID)
	if err != nil {
		return err
	}
	if !found {
		created, err := s.d.Store.CreateMasterChiefInboxItem(ctx, domain.InboxItem{
			ID: uuid.NewString(), ProjectID: w.ProjectID, SessionID: w.SessionID, Revision: w.ReportID,
			ReportState: w.ReportState, Category: category, SourceAt: *w.ReportedAt, FirstSeenAt: now, UpdatedAt: now,
		})
		if err != nil || created {
			return err
		}
		if item, found, err = s.d.Store.MasterChiefInboxItemBySource(ctx, w.ProjectID, w.SessionID); err != nil || !found {
			return err
		}
	}
	if !newerReport(w, item) {
		return nil
	}
	next := withEvidence(item, w, category, now)
	_, err = s.d.Store.UpdateMasterChiefInboxEvidence(ctx, next, item.Version)
	return err
}

// newerReport orders reports as the snapshot query does, so an older snapshot never replaces a newer item.
func newerReport(w domain.WorkerLatestReport, item domain.InboxItem) bool {
	if !w.ReportedAt.Equal(item.SourceAt) {
		return w.ReportedAt.After(item.SourceAt)
	}
	return w.ReportID > item.Revision
}

// withEvidence applies a newer report: a new blocker reopens an item the person
// set aside, and progress on a blocker is explained without changing its state.
func withEvidence(item domain.InboxItem, w domain.WorkerLatestReport, category domain.MasterChiefCategory, now time.Time) domain.InboxItem {
	next := item
	next.Revision, next.ReportState, next.Category, next.SourceAt, next.UpdatedAt = w.ReportID, w.ReportState, category, *w.ReportedAt, now
	switch {
	case category.NeedsYou() && item.EffectiveState(now) != domain.InboxOpen:
		next.State, next.SnoozeUntil, next.ResolvedAt, next.Explanation = domain.InboxOpen, nil, nil, domain.InboxExplainNewReport
	case !category.NeedsYou() && item.Category.NeedsYou():
		next.Explanation = domain.InboxExplainProgress
	}
	return next
}

// UpdateInbox applies a person's handling at expectedVersion.
func (s *Service) UpdateInbox(ctx context.Context, caller Caller, id string, action InboxAction, expectedVersion int64, snoozeUntil *time.Time) (InboxEntry, error) {
	chief, err := s.Authorize(ctx, caller, domain.MasterChiefActionInboxUpdate)
	if err != nil {
		return InboxEntry{}, err
	}
	item, found, err := s.d.Store.MasterChiefInboxItem(ctx, id)
	if err != nil {
		return InboxEntry{}, err
	}
	if !found {
		return InboxEntry{}, apierr.NotFound("MASTERCHIEF_INBOX_ITEM_NOT_FOUND", "This inbox item does not exist")
	}
	if item.Version != expectedVersion {
		return InboxEntry{}, versionConflict(item.Version)
	}
	now := s.d.Clock()
	next, err := handled(item, action, snoozeUntil, now)
	if err != nil {
		return InboxEntry{}, err
	}
	ok, err := s.d.Store.SetMasterChiefInboxState(ctx, next, expectedVersion)
	if err != nil {
		return InboxEntry{}, err
	}
	current, _, err := s.d.Store.MasterChiefInboxItem(ctx, id)
	if err != nil {
		return InboxEntry{}, err
	}
	if !ok {
		return InboxEntry{}, versionConflict(current.Version)
	}
	s.record(ctx, caller, domain.MasterChiefActionInboxUpdate, domain.MasterChiefReasonAllowed, true, chief.Epoch, "", 0)
	return InboxEntry{InboxItem: current, Effective: current.EffectiveState(now), ProjectName: string(current.ProjectID), SessionName: string(current.SessionID)}, nil
}

func handled(item domain.InboxItem, action InboxAction, snoozeUntil *time.Time, now time.Time) (domain.InboxItem, error) {
	next := item
	next.Explanation, next.UpdatedAt, next.SnoozeUntil = domain.InboxExplainNone, now, nil
	effective := item.EffectiveState(now)
	switch action {
	case InboxAcknowledge:
		if effective == domain.InboxResolved {
			return item, invalidTransition(action, effective)
		}
		next.State = domain.InboxAcknowledged
	case InboxSnooze:
		if effective == domain.InboxResolved {
			return item, invalidTransition(action, effective)
		}
		if snoozeUntil == nil || !snoozeUntil.After(now) || snoozeUntil.Sub(now) > maxSnooze {
			return item, apierr.Invalid("INVALID_SNOOZE", "Snooze until a time in the next 30 days", nil)
		}
		until := snoozeUntil.UTC()
		next.State, next.SnoozeUntil = domain.InboxSnoozed, &until
	case InboxResolve:
		resolvedAt := now.UTC()
		next.State, next.ResolvedAt = domain.InboxResolved, &resolvedAt
	case InboxReopen:
		if effective == domain.InboxOpen {
			return item, invalidTransition(action, effective)
		}
		next.State, next.ResolvedAt = domain.InboxOpen, nil
	default:
		return item, apierr.Invalid("INVALID_INBOX_ACTION", "Unknown inbox action", map[string]any{"action": string(action)})
	}
	return next, nil
}

func invalidTransition(action InboxAction, state domain.InboxState) error {
	return apierr.Conflict("INVALID_INBOX_TRANSITION", "This item cannot take that action in its current state",
		map[string]any{"action": string(action), "state": string(state)})
}

func (s *Service) projectNames(ctx context.Context) map[domain.ProjectID]string {
	projects, err := s.d.Store.ListProjects(ctx)
	if err != nil {
		s.d.Logger.Warn("masterchief: list projects", "error", err)
		return nil
	}
	names := make(map[domain.ProjectID]string, len(projects))
	for _, p := range projects {
		names[domain.ProjectID(p.ID)] = projectName(p)
	}
	return names
}

// sortInbox orders work first, then by category, then newest evidence, then id.
func sortInbox(items []InboxEntry) {
	stateRank := map[domain.InboxState]int{domain.InboxOpen: 0, domain.InboxAcknowledged: 1, domain.InboxSnoozed: 2, domain.InboxResolved: 3}
	sort.SliceStable(items, func(i, j int) bool {
		a, b := items[i], items[j]
		if stateRank[a.Effective] != stateRank[b.Effective] {
			return stateRank[a.Effective] < stateRank[b.Effective]
		}
		if a.Category.Rank() != b.Category.Rank() {
			return a.Category.Rank() < b.Category.Rank()
		}
		if !a.SourceAt.Equal(b.SourceAt) {
			return a.SourceAt.After(b.SourceAt)
		}
		return a.ID < b.ID
	})
}
