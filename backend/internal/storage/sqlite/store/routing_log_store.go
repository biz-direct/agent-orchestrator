package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"strconv"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/gen"
)

// InsertRoutingLog saves a decision and applies project retention.
func (s *Store) InsertRoutingLog(ctx context.Context, record domain.RoutingLogRecord) error {
	prompt := ""
	if record.Prompt != nil {
		prompt = *record.Prompt
		record.Prompt = nil
	}
	raw, err := json.Marshal(record)
	if err != nil {
		return errors.Errorf("encode routing decision: %w", err)
	}
	return s.qw.InsertRoutingLog(ctx, gen.InsertRoutingLogParams{
		ProjectID: string(record.ProjectID), DecisionNs: record.At.UnixNano(), DecisionJson: string(raw), Prompt: prompt,
		RemoteSessionID: sql.NullString{String: string(record.SessionID), Valid: record.WorkerHost != ""},
	})
}

// ListRoutingLog reads a project’s most recent decisions.
func (s *Store) ListRoutingLog(ctx context.Context, project domain.ProjectID, limit int, includePrompt bool) ([]domain.RoutingLogRecord, error) {
	flag := 0
	if includePrompt {
		flag = 1
	}
	rows, err := s.qr.ListRoutingLog(ctx, gen.ListRoutingLogParams{
		ProjectID: string(project), MaxRows: int64(limit), IncludePrompt: strconv.Itoa(flag),
	})
	if err != nil {
		return nil, err
	}
	result := make([]domain.RoutingLogRecord, 0, len(rows))
	for _, row := range rows {
		record, err := decodeRoutingLog(row.ID, row.DecisionJson)
		if err != nil {
			return nil, err
		}
		if includePrompt {
			record.Prompt = &row.Prompt
		}
		result = append(result, record)
	}
	return result, nil
}

// GetRoutingLog reads a single decision with its prompt.
func (s *Store) GetRoutingLog(ctx context.Context, project domain.ProjectID, id int64) (domain.RoutingLogRecord, bool, error) {
	row, err := s.qr.GetRoutingLog(ctx, gen.GetRoutingLogParams{ProjectID: string(project), ID: id})
	if errors.Is(err, sql.ErrNoRows) {
		return domain.RoutingLogRecord{}, false, nil
	}
	if err != nil {
		return domain.RoutingLogRecord{}, false, err
	}
	record, err := decodeRoutingLog(row.ID, row.DecisionJson)
	record.Prompt = &row.Prompt
	return record, err == nil, err
}

func decodeRoutingLog(id int64, raw string) (domain.RoutingLogRecord, error) {
	var record domain.RoutingLogRecord
	if err := json.Unmarshal([]byte(raw), &record); err != nil {
		return domain.RoutingLogRecord{}, errors.Errorf("decode routing decision %d: %w", id, err)
	}
	record.ID = id
	return record, nil
}
