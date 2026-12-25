package store

import (
	"context"
	"database/sql"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/gen"
)

// maxMasterChiefDecisions bounds the redacted decision record.
const maxMasterChiefDecisions = 1000

// MasterChief reads the identity; false when MasterChief was never activated.
func (s *Store) MasterChief(ctx context.Context) (domain.MasterChief, bool, error) {
	row, err := s.qr.GetMasterChief(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.MasterChief{}, false, nil
	}
	if err != nil {
		return domain.MasterChief{}, false, errors.Errorf("read masterchief: %w", err)
	}
	return masterChiefFromGen(row), true, nil
}

// CreateMasterChief inserts the identity active; false when one already exists.
func (s *Store) CreateMasterChief(ctx context.Context, chiefID, homeThreadID string, at time.Time) (bool, error) {
	if err := s.writeMu.LockContext(ctx); err != nil {
		return false, err
	}
	defer s.writeMu.Unlock()
	at = at.UTC()
	n, err := s.qw.CreateMasterChief(ctx, gen.CreateMasterChiefParams{
		ChiefID: chiefID, HomeThreadID: homeThreadID, ActivatedAt: nullTime(at), CreatedAt: at, UpdatedAt: at,
	})
	if err != nil {
		return false, errors.Errorf("create masterchief: %w", err)
	}
	return n == 1, nil
}

// SetMasterChiefActive pauses or resumes the identity at expectedVersion; false when
// the row was not at that version or already in that state.
func (s *Store) SetMasterChiefActive(ctx context.Context, active bool, expectedVersion int64, at time.Time) (bool, error) {
	if err := s.writeMu.LockContext(ctx); err != nil {
		return false, err
	}
	defer s.writeMu.Unlock()
	var n int64
	var err error
	if active {
		n, err = s.qw.ResumeMasterChief(ctx, gen.ResumeMasterChiefParams{At: nullTime(at.UTC()), ExpectedVersion: expectedVersion})
	} else {
		n, err = s.qw.PauseMasterChief(ctx, gen.PauseMasterChiefParams{At: nullTime(at.UTC()), ExpectedVersion: expectedVersion})
	}
	if err != nil {
		return false, errors.Errorf("set masterchief active=%t: %w", active, err)
	}
	return n == 1, nil
}

// RecordMasterChiefDecision appends one redacted decision and drops the oldest past the bound.
func (s *Store) RecordMasterChiefDecision(ctx context.Context, d domain.MasterChiefDecision) error {
	if err := s.writeMu.LockContext(ctx); err != nil {
		return err
	}
	defer s.writeMu.Unlock()
	allowed := int64(0)
	if d.Allowed {
		allowed = 1
	}
	if err := s.qw.InsertMasterChiefDecision(ctx, gen.InsertMasterChiefDecisionParams{
		ID: d.ID, RequestID: d.RequestID, Action: string(d.Action), Allowed: allowed, Reason: string(d.Reason),
		CallerKind: string(d.CallerKind), Epoch: d.Epoch, EgressProvider: d.EgressProvider,
		EgressEvidenceCount: int64(d.EgressEvidenceCount), CreatedAt: d.CreatedAt.UTC(),
	}); err != nil {
		return errors.Errorf("record masterchief decision: %w", err)
	}
	if err := s.qw.PruneMasterChiefDecisions(ctx, maxMasterChiefDecisions); err != nil {
		return errors.Errorf("prune masterchief decisions: %w", err)
	}
	return nil
}

// MasterChiefDecisions lists the newest decisions first.
func (s *Store) MasterChiefDecisions(ctx context.Context, limit int) ([]domain.MasterChiefDecision, error) {
	rows, err := s.qr.ListMasterChiefDecisions(ctx, int64(limit))
	if err != nil {
		return nil, errors.Errorf("list masterchief decisions: %w", err)
	}
	out := make([]domain.MasterChiefDecision, len(rows))
	for i, r := range rows {
		out[i] = domain.MasterChiefDecision{
			ID: r.ID, RequestID: r.RequestID, Action: domain.MasterChiefAction(r.Action), Allowed: r.Allowed == 1,
			Reason: domain.MasterChiefReason(r.Reason), CallerKind: domain.MasterChiefCallerKind(r.CallerKind),
			Epoch: r.Epoch, EgressProvider: r.EgressProvider, EgressEvidenceCount: int(r.EgressEvidenceCount), CreatedAt: r.CreatedAt,
		}
	}
	return out, nil
}

// LatestFinishedProviderTurn is the newest turn session completed on the conversation's
// active lineage with a provider turn id; false when it has none.
func (s *Store) LatestFinishedProviderTurn(ctx context.Context, conversationID string, session domain.SessionID) (providerTurnID string, completedAt *time.Time, found bool, err error) {
	row, err := s.qr.SelectLatestFinishedProviderTurn(ctx, gen.SelectLatestFinishedProviderTurnParams{ConversationID: conversationID, SessionID: session})
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil, false, nil
	}
	if err != nil {
		return "", nil, false, errors.Errorf("latest finished provider turn of %s: %w", conversationID, err)
	}
	return row.ProviderTurnID, nullTimeToTimePtr(row.CompletedAt), true, nil
}

func masterChiefFromGen(r gen.MasterchiefIdentity) domain.MasterChief {
	return domain.MasterChief{
		ChiefID: r.ChiefID, HomeThreadID: r.HomeThreadID, Active: r.Active == 1, Epoch: r.Epoch, Version: r.Version,
		ActivatedAt: nullTimeToTimePtr(r.ActivatedAt), PausedAt: nullTimeToTimePtr(r.PausedAt),
		CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt, SessionID: domain.SessionID(r.SessionID.String),
	}
}

// SetMasterChiefSession records the agent session MasterChief runs in; empty clears it.
func (s *Store) SetMasterChiefSession(ctx context.Context, session domain.SessionID, at time.Time) (bool, error) {
	if err := s.writeMu.LockContext(ctx); err != nil {
		return false, err
	}
	defer s.writeMu.Unlock()
	n, err := s.qw.SetMasterChiefSession(ctx, gen.SetMasterChiefSessionParams{SessionID: nullString(string(session)), At: at.UTC()})
	if err != nil {
		return false, errors.Errorf("set masterchief session: %w", err)
	}
	return n == 1, nil
}

// MasterChiefProjects lists the projects MasterChief works on.
func (s *Store) MasterChiefProjects(ctx context.Context) ([]domain.ProjectID, error) {
	rows, err := s.qr.ListMasterChiefProjects(ctx)
	if err != nil {
		return nil, errors.Errorf("list masterchief projects: %w", err)
	}
	out := make([]domain.ProjectID, len(rows))
	for i, id := range rows {
		out[i] = domain.ProjectID(id)
	}
	return out, nil
}

// SetMasterChiefProjects replaces the projects MasterChief works on.
func (s *Store) SetMasterChiefProjects(ctx context.Context, projects []domain.ProjectID, at time.Time) error {
	if err := s.writeMu.LockContext(ctx); err != nil {
		return err
	}
	defer s.writeMu.Unlock()
	return s.inTx(ctx, "set masterchief projects", func(q *gen.Queries) error {
		if err := q.ClearMasterChiefProjects(ctx); err != nil {
			return err
		}
		for _, id := range projects {
			if err := q.InsertMasterChiefProject(ctx, gen.InsertMasterChiefProjectParams{ProjectID: string(id), AddedAt: at.UTC()}); err != nil {
				return err
			}
		}
		return nil
	})
}

// LiveWorkerLatestReports lists live workers, each with its newest state report.
func (s *Store) LiveWorkerLatestReports(ctx context.Context, limit int) ([]domain.WorkerLatestReport, error) {
	rows, err := s.qr.ListLiveWorkerLatestReports(ctx, int64(limit))
	if err != nil {
		return nil, errors.Errorf("list live worker reports: %w", err)
	}
	out := make([]domain.WorkerLatestReport, 0, len(rows))
	for _, r := range rows {
		if r.ProjectID == nil {
			continue
		}
		w := domain.WorkerLatestReport{
			SessionID: r.SessionID, ProjectID: *r.ProjectID, DisplayName: r.DisplayName, OwnerName: r.OwnerName, Num: r.Num,
		}
		if r.ReportID.Valid {
			w.ReportID = r.ReportID.String
			w.ReportState = domain.ReportState(r.ReportState.String)
			w.ReportNote = r.ReportNote.String
			w.ReportedAt = nullTimeToTimePtr(r.ReportedAt)
		}
		out = append(out, w)
	}
	return out, nil
}

// SessionStateReports lists a session's newest state reports first.
func (s *Store) SessionStateReports(ctx context.Context, session domain.SessionID, limit int) ([]domain.SourceReport, error) {
	rows, err := s.qr.ListSessionStateReports(ctx, gen.ListSessionStateReportsParams{SessionID: string(session), RowLimit: int64(limit)})
	if err != nil {
		return nil, errors.Errorf("list reports of %s: %w", session, err)
	}
	out := make([]domain.SourceReport, len(rows))
	for i, r := range rows {
		out[i] = domain.SourceReport{ID: r.ID, State: domain.ReportState(r.State), Note: r.Note, CreatedAt: r.CreatedAt, RepeatCount: r.RepeatCount}
	}
	return out, nil
}

// MasterChiefInboxItemBySource reads the item of one source; false when none.
func (s *Store) MasterChiefInboxItemBySource(ctx context.Context, project domain.ProjectID, session domain.SessionID) (domain.InboxItem, bool, error) {
	row, err := s.qr.GetMasterChiefInboxItemBySource(ctx, gen.GetMasterChiefInboxItemBySourceParams{ProjectID: string(project), SessionID: string(session)})
	if errors.Is(err, sql.ErrNoRows) {
		return domain.InboxItem{}, false, nil
	}
	if err != nil {
		return domain.InboxItem{}, false, errors.Errorf("read inbox item of %s: %w", session, err)
	}
	return inboxItemFromGen(row), true, nil
}

// MasterChiefInboxItem reads one item; false when none.
func (s *Store) MasterChiefInboxItem(ctx context.Context, id string) (domain.InboxItem, bool, error) {
	row, err := s.qr.GetMasterChiefInboxItem(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.InboxItem{}, false, nil
	}
	if err != nil {
		return domain.InboxItem{}, false, errors.Errorf("read inbox item %s: %w", id, err)
	}
	return inboxItemFromGen(row), true, nil
}

// CreateMasterChiefInboxItem inserts an open item; false when its source already has one.
func (s *Store) CreateMasterChiefInboxItem(ctx context.Context, item domain.InboxItem) (bool, error) {
	if err := s.writeMu.LockContext(ctx); err != nil {
		return false, err
	}
	defer s.writeMu.Unlock()
	n, err := s.qw.InsertMasterChiefInboxItem(ctx, gen.InsertMasterChiefInboxItemParams{
		ID: item.ID, ProjectID: string(item.ProjectID), SessionID: string(item.SessionID), Revision: item.Revision,
		ReportState: string(item.ReportState), Category: string(item.Category),
		SourceAt: item.SourceAt.UTC(), FirstSeenAt: item.FirstSeenAt.UTC(), UpdatedAt: item.UpdatedAt.UTC(),
	})
	if err != nil {
		return false, errors.Errorf("create inbox item: %w", err)
	}
	return n == 1, nil
}

// UpdateMasterChiefInboxEvidence stores a new revision and the state it leads to;
// false when the item is no longer at expectedVersion.
func (s *Store) UpdateMasterChiefInboxEvidence(ctx context.Context, item domain.InboxItem, expectedVersion int64) (bool, error) {
	if err := s.writeMu.LockContext(ctx); err != nil {
		return false, err
	}
	defer s.writeMu.Unlock()
	n, err := s.qw.UpdateMasterChiefInboxEvidence(ctx, gen.UpdateMasterChiefInboxEvidenceParams{
		Revision: item.Revision, ReportState: string(item.ReportState), Category: string(item.Category),
		State: string(item.State), SnoozeUntil: timePtrToNullTime(item.SnoozeUntil), Explanation: string(item.Explanation),
		ResolvedAt: timePtrToNullTime(item.ResolvedAt), SourceAt: item.SourceAt.UTC(), UpdatedAt: item.UpdatedAt.UTC(),
		ID: item.ID, ExpectedVersion: expectedVersion,
	})
	if err != nil {
		return false, errors.Errorf("update inbox item %s: %w", item.ID, err)
	}
	return n == 1, nil
}

// SetMasterChiefInboxState stores a handling change; false when the item is no
// longer at expectedVersion.
func (s *Store) SetMasterChiefInboxState(ctx context.Context, item domain.InboxItem, expectedVersion int64) (bool, error) {
	if err := s.writeMu.LockContext(ctx); err != nil {
		return false, err
	}
	defer s.writeMu.Unlock()
	n, err := s.qw.SetMasterChiefInboxState(ctx, gen.SetMasterChiefInboxStateParams{
		State: string(item.State), SnoozeUntil: timePtrToNullTime(item.SnoozeUntil), ResolvedAt: timePtrToNullTime(item.ResolvedAt),
		Explanation: string(item.Explanation), UpdatedAt: item.UpdatedAt.UTC(), ID: item.ID, ExpectedVersion: expectedVersion,
	})
	if err != nil {
		return false, errors.Errorf("set inbox item %s: %w", item.ID, err)
	}
	return n == 1, nil
}

// MasterChiefInboxItems lists items, newest evidence first.
func (s *Store) MasterChiefInboxItems(ctx context.Context, limit int) ([]domain.InboxItem, error) {
	rows, err := s.qr.ListMasterChiefInboxItems(ctx, int64(limit))
	if err != nil {
		return nil, errors.Errorf("list inbox items: %w", err)
	}
	out := make([]domain.InboxItem, len(rows))
	for i, r := range rows {
		out[i] = inboxItemFromGen(r)
	}
	return out, nil
}

func inboxItemFromGen(r gen.MasterchiefInboxItem) domain.InboxItem {
	return domain.InboxItem{
		ID: r.ID, ProjectID: domain.ProjectID(r.ProjectID), SessionID: domain.SessionID(r.SessionID), Revision: r.Revision,
		ReportState: domain.ReportState(r.ReportState), Category: domain.MasterChiefCategory(r.Category), State: domain.InboxState(r.State),
		SnoozeUntil: nullTimeToTimePtr(r.SnoozeUntil), Explanation: domain.InboxExplanation(r.Explanation), Version: r.Version,
		SourceAt: r.SourceAt, FirstSeenAt: r.FirstSeenAt, UpdatedAt: r.UpdatedAt, ResolvedAt: nullTimeToTimePtr(r.ResolvedAt),
	}
}
