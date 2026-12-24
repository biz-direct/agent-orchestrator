package store

import (
	"context"
	"database/sql"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/gen"
)

// MasterChiefSetup reads the saved setup choices; false when none were saved.
func (s *Store) MasterChiefSetup(ctx context.Context) (domain.MasterChiefSetup, bool, error) {
	row, err := s.qr.GetMasterChiefSetup(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.MasterChiefSetup{}, false, nil
	}
	if err != nil {
		return domain.MasterChiefSetup{}, false, errors.Errorf("read masterchief setup: %w", err)
	}
	updated := row.UpdatedAt
	return domain.MasterChiefSetup{
		Step: domain.MasterChiefSetupStep(row.Step), Goals: row.Goals, QuietStart: row.QuietStart.String, QuietEnd: row.QuietEnd.String,
		Landing: domain.MasterChiefLanding(row.Landing), HistoryScope: row.HistoryScope,
		SkippedAt: nullTimeToTimePtr(row.SkippedAt), CompletedAt: nullTimeToTimePtr(row.CompletedAt),
		Version: row.Version, UpdatedAt: &updated,
	}, true, nil
}

// SetMasterChiefSetup saves setup when expectedVersion is current (0 when none
// was saved); false when it changed since it was read.
func (s *Store) SetMasterChiefSetup(ctx context.Context, setup domain.MasterChiefSetup, expectedVersion int64, at time.Time) (bool, error) {
	if err := s.writeMu.LockContext(ctx); err != nil {
		return false, err
	}
	defer s.writeMu.Unlock()
	var rows int64
	var err error
	if expectedVersion == 0 {
		rows, err = s.qw.InsertMasterChiefSetup(ctx, gen.InsertMasterChiefSetupParams{
			Step: string(setup.Step), Goals: setup.Goals, QuietStart: nullString(setup.QuietStart), QuietEnd: nullString(setup.QuietEnd),
			Landing: string(setup.Landing), HistoryScope: setup.HistoryScope,
			SkippedAt: timePtrToNullTime(setup.SkippedAt), CompletedAt: timePtrToNullTime(setup.CompletedAt), UpdatedAt: at.UTC(),
		})
	} else {
		rows, err = s.qw.UpdateMasterChiefSetup(ctx, gen.UpdateMasterChiefSetupParams{
			Step: string(setup.Step), Goals: setup.Goals, QuietStart: nullString(setup.QuietStart), QuietEnd: nullString(setup.QuietEnd),
			Landing: string(setup.Landing), HistoryScope: setup.HistoryScope,
			SkippedAt: timePtrToNullTime(setup.SkippedAt), CompletedAt: timePtrToNullTime(setup.CompletedAt),
			UpdatedAt: at.UTC(), ExpectedVersion: expectedVersion,
		})
	}
	if err != nil {
		return false, errors.Errorf("save masterchief setup: %w", err)
	}
	return rows == 1, nil
}

// MasterChiefGroups lists every group decision with its accepted members.
func (s *Store) MasterChiefGroups(ctx context.Context) ([]domain.MasterChiefGroup, error) {
	rows, err := s.qr.ListMasterChiefGroups(ctx)
	if err != nil {
		return nil, errors.Errorf("list masterchief groups: %w", err)
	}
	members, err := s.qr.ListMasterChiefGroupProjects(ctx)
	if err != nil {
		return nil, errors.Errorf("list masterchief group projects: %w", err)
	}
	byGroup := map[string][]domain.MasterChiefGroupProject{}
	for _, m := range members {
		byGroup[m.GroupID] = append(byGroup[m.GroupID], domain.MasterChiefGroupProject{ProjectID: domain.ProjectID(m.ProjectID), RegisteredAt: m.RegisteredAt})
	}
	out := make([]domain.MasterChiefGroup, 0, len(rows))
	for _, r := range rows {
		out = append(out, domain.MasterChiefGroup{ID: r.ID, ProposalKey: r.ProposalKey, Name: r.Name, State: r.State, DecidedAt: r.DecidedAt, Projects: byGroup[r.ID]})
	}
	return out, nil
}

// DecideMasterChiefGroup records a decision on a proposal once. A proposal
// already decided returns that decision with false.
func (s *Store) DecideMasterChiefGroup(ctx context.Context, g domain.MasterChiefGroup) (domain.MasterChiefGroup, bool, error) {
	if err := s.writeMu.LockContext(ctx); err != nil {
		return domain.MasterChiefGroup{}, false, err
	}
	defer s.writeMu.Unlock()
	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return domain.MasterChiefGroup{}, false, errors.Errorf("decide masterchief group: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	q := s.txQueries(tx)
	existing, err := q.GetMasterChiefGroupByProposal(ctx, g.ProposalKey)
	if err == nil {
		return domain.MasterChiefGroup{ID: existing.ID, ProposalKey: existing.ProposalKey, Name: existing.Name, State: existing.State, DecidedAt: existing.DecidedAt}, false, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return domain.MasterChiefGroup{}, false, errors.Errorf("read masterchief group: %w", err)
	}
	g.DecidedAt = g.DecidedAt.UTC()
	if err := q.InsertMasterChiefGroup(ctx, gen.InsertMasterChiefGroupParams{ID: g.ID, ProposalKey: g.ProposalKey, Name: g.Name, State: g.State, DecidedAt: g.DecidedAt}); err != nil {
		return domain.MasterChiefGroup{}, false, errors.Errorf("insert masterchief group: %w", err)
	}
	if g.State == domain.GroupAccepted {
		for _, p := range g.Projects {
			if err := q.InsertMasterChiefGroupProject(ctx, gen.InsertMasterChiefGroupProjectParams{GroupID: g.ID, ProjectID: string(p.ProjectID), RegisteredAt: p.RegisteredAt.UTC()}); err != nil {
				return domain.MasterChiefGroup{}, false, errors.Errorf("insert masterchief group project: %w", err)
			}
		}
	} else {
		g.Projects = nil
	}
	if err := tx.Commit(); err != nil {
		return domain.MasterChiefGroup{}, false, errors.Errorf("commit masterchief group: %w", err)
	}
	return g, true, nil
}

// MasterChiefChair reads the saved chair; false when none was saved.
func (s *Store) MasterChiefChair(ctx context.Context) (domain.MasterChiefChair, bool, error) {
	row, err := s.qr.GetMasterChiefChair(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.MasterChiefChair{}, false, nil
	}
	if err != nil {
		return domain.MasterChiefChair{}, false, errors.Errorf("read masterchief chair: %w", err)
	}
	updated := row.UpdatedAt
	return domain.MasterChiefChair{
		Harness: domain.AgentHarness(row.Harness), Model: row.Model, ConsentProvider: row.ConsentProvider.String,
		ConsentAt: nullTimeToTimePtr(row.ConsentAt), Version: row.Version, UpdatedAt: &updated,
	}, true, nil
}

// SetMasterChiefChair saves the chair when expectedVersion is current.
func (s *Store) SetMasterChiefChair(ctx context.Context, c domain.MasterChiefChair, expectedVersion int64, at time.Time) (bool, error) {
	if err := s.writeMu.LockContext(ctx); err != nil {
		return false, err
	}
	defer s.writeMu.Unlock()
	var rows int64
	var err error
	if expectedVersion == 0 {
		rows, err = s.qw.InsertMasterChiefChair(ctx, gen.InsertMasterChiefChairParams{
			Harness: string(c.Harness), Model: c.Model, ConsentProvider: nullString(c.ConsentProvider), ConsentAt: timePtrToNullTime(c.ConsentAt),
			UpdatedAt: at.UTC(),
		})
	} else {
		rows, err = s.qw.UpdateMasterChiefChair(ctx, gen.UpdateMasterChiefChairParams{
			Harness: string(c.Harness), Model: c.Model, ConsentProvider: nullString(c.ConsentProvider), ConsentAt: timePtrToNullTime(c.ConsentAt),
			UpdatedAt: at.UTC(), ExpectedVersion: expectedVersion,
		})
	}
	if err != nil {
		return false, errors.Errorf("save masterchief chair: %w", err)
	}
	return rows == 1, nil
}

// MasterChiefCertification reads a self-test result; false when none ran.
func (s *Store) MasterChiefCertification(ctx context.Context, harness domain.AgentHarness, harnessVersion, aoVersion string) (domain.MasterChiefCertification, bool, error) {
	row, err := s.qr.GetMasterChiefCertification(ctx, gen.GetMasterChiefCertificationParams{Harness: string(harness), HarnessVersion: harnessVersion, AoVersion: aoVersion})
	if errors.Is(err, sql.ErrNoRows) {
		return domain.MasterChiefCertification{}, false, nil
	}
	if err != nil {
		return domain.MasterChiefCertification{}, false, errors.Errorf("read masterchief certification: %w", err)
	}
	return domain.MasterChiefCertification{
		Harness: domain.AgentHarness(row.Harness), HarnessVersion: row.HarnessVersion, AOVersion: row.AoVersion,
		Passed: row.Passed == 1, Detail: row.Detail, CheckedAt: row.CheckedAt,
	}, true, nil
}

// RecordMasterChiefCertification stores a self-test result, replacing an earlier one.
func (s *Store) RecordMasterChiefCertification(ctx context.Context, c domain.MasterChiefCertification) error {
	if err := s.writeMu.LockContext(ctx); err != nil {
		return err
	}
	defer s.writeMu.Unlock()
	passed := int64(0)
	if c.Passed {
		passed = 1
	}
	if err := s.qw.UpsertMasterChiefCertification(ctx, gen.UpsertMasterChiefCertificationParams{
		Harness: string(c.Harness), HarnessVersion: c.HarnessVersion, AoVersion: c.AOVersion, Passed: passed, Detail: c.Detail, CheckedAt: c.CheckedAt.UTC(),
	}); err != nil {
		return errors.Errorf("record masterchief certification: %w", err)
	}
	return nil
}

// CreateMasterChiefRequest stores a queued request once per client key. A key
// already used returns that request with false.
func (s *Store) CreateMasterChiefRequest(ctx context.Context, r domain.MasterChiefRequest) (domain.MasterChiefRequest, bool, error) {
	if err := s.writeMu.LockContext(ctx); err != nil {
		return domain.MasterChiefRequest{}, false, err
	}
	defer s.writeMu.Unlock()
	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return domain.MasterChiefRequest{}, false, errors.Errorf("create masterchief request: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	q := s.txQueries(tx)
	existing, err := q.GetMasterChiefRequestByClientKey(ctx, r.ClientKey)
	if err == nil {
		return masterChiefRequestFromGen(existing), false, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return domain.MasterChiefRequest{}, false, errors.Errorf("read masterchief request key: %w", err)
	}
	at := r.CreatedAt.UTC()
	if err := q.InsertMasterChiefRequest(ctx, gen.InsertMasterChiefRequestParams{
		ID: r.ID, ClientKey: r.ClientKey, QuestionMessageID: r.QuestionMessageID, Harness: string(r.Harness), Model: r.Model, CreatedAt: at, UpdatedAt: at,
	}); err != nil {
		return domain.MasterChiefRequest{}, false, errors.Errorf("insert masterchief request: %w", err)
	}
	row, err := q.GetMasterChiefRequest(ctx, r.ID)
	if err != nil {
		return domain.MasterChiefRequest{}, false, errors.Errorf("read masterchief request: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return domain.MasterChiefRequest{}, false, errors.Errorf("commit masterchief request: %w", err)
	}
	return masterChiefRequestFromGen(row), true, nil
}

// MasterChiefRequest reads one request; false when none.
func (s *Store) MasterChiefRequest(ctx context.Context, id string) (domain.MasterChiefRequest, bool, error) {
	row, err := s.qr.GetMasterChiefRequest(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.MasterChiefRequest{}, false, nil
	}
	if err != nil {
		return domain.MasterChiefRequest{}, false, errors.Errorf("read masterchief request: %w", err)
	}
	return masterChiefRequestFromGen(row), true, nil
}

// StartMasterChiefRequest moves a queued request to running; false when it is no longer queued.
func (s *Store) StartMasterChiefRequest(ctx context.Context, id, reservationID, harnessVersion string, evidenceCount int, at time.Time) (bool, error) {
	if err := s.writeMu.LockContext(ctx); err != nil {
		return false, err
	}
	defer s.writeMu.Unlock()
	rows, err := s.qw.StartMasterChiefRequest(ctx, gen.StartMasterChiefRequestParams{
		ReservationID: nullString(reservationID), HarnessVersion: harnessVersion, EvidenceCount: int64(evidenceCount), At: at.UTC(), ID: id,
	})
	if err != nil {
		return false, errors.Errorf("start masterchief request: %w", err)
	}
	return rows == 1, nil
}

// FinishMasterChiefRequest moves an open request to a terminal state once; false when it already ended.
func (s *Store) FinishMasterChiefRequest(ctx context.Context, id string, state domain.MasterChiefRequestState, reason, answerMessageID string, at time.Time) (bool, error) {
	if err := s.writeMu.LockContext(ctx); err != nil {
		return false, err
	}
	defer s.writeMu.Unlock()
	rows, err := s.qw.FinishMasterChiefRequest(ctx, gen.FinishMasterChiefRequestParams{
		State: string(state), Reason: reason, AnswerMessageID: nullString(answerMessageID), At: at.UTC(), FinishedAt: nullTime(at.UTC()), ID: id,
	})
	if err != nil {
		return false, errors.Errorf("finish masterchief request: %w", err)
	}
	return rows == 1, nil
}

// InterruptMasterChiefRequests ends every open request after a restart.
func (s *Store) InterruptMasterChiefRequests(ctx context.Context, reason string, at time.Time) (int64, error) {
	if err := s.writeMu.LockContext(ctx); err != nil {
		return 0, err
	}
	defer s.writeMu.Unlock()
	rows, err := s.qw.InterruptOpenMasterChiefRequests(ctx, gen.InterruptOpenMasterChiefRequestsParams{Reason: reason, At: at.UTC(), FinishedAt: nullTime(at.UTC())})
	if err != nil {
		return 0, errors.Errorf("interrupt masterchief requests: %w", err)
	}
	return rows, nil
}

// MasterChiefRequests lists the newest requests first.
func (s *Store) MasterChiefRequests(ctx context.Context, limit int) ([]domain.MasterChiefRequest, error) {
	rows, err := s.qr.ListMasterChiefRequests(ctx, int64(limit))
	if err != nil {
		return nil, errors.Errorf("list masterchief requests: %w", err)
	}
	out := make([]domain.MasterChiefRequest, 0, len(rows))
	for _, r := range rows {
		out = append(out, masterChiefRequestFromGen(r))
	}
	return out, nil
}

func masterChiefRequestFromGen(r gen.MasterchiefRequest) domain.MasterChiefRequest {
	return domain.MasterChiefRequest{
		ID: r.ID, ClientKey: r.ClientKey, QuestionMessageID: r.QuestionMessageID, State: domain.MasterChiefRequestState(r.State),
		Reason: r.Reason, ReservationID: r.ReservationID.String, AnswerMessageID: r.AnswerMessageID.String,
		Harness: domain.AgentHarness(r.Harness), Model: r.Model, HarnessVersion: r.HarnessVersion, EvidenceCount: int(r.EvidenceCount),
		CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt, FinishedAt: nullTimeToTimePtr(r.FinishedAt),
	}
}
