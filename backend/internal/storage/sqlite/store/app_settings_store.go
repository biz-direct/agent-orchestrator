package store

import (
	"context"
	"encoding/json"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/gen"
)

// Daemon-owned user preferences.
//
// The row is seeded by migration, so a read is a plain SELECT and no caller has
// to handle "settings do not exist yet".

// AppSettings is the durable preference set. Field-compatible with
// service/settings.Snapshot, which the daemon wiring adapts.
type AppSettings struct {
	HarnessDefaults map[string]domain.HarnessDefault
	// DefaultSessionMode is the interface a new session gets when the spawn does
	// not name one. Never applied to an existing session: only an explicit
	// interface transition changes a live session's committed mode, so
	// changing this only affects sessions created afterwards.
	DefaultSessionMode domain.SessionMode
	// GlobalOrchestratorRules are standing instructions added to every
	// project orchestrator prompt on this daemon. Empty means none.
	GlobalOrchestratorRules string
	// GlobalWorkerRules are standing instructions added to every worker prompt
	// on this daemon. Empty means none.
	GlobalWorkerRules string
	// VersionRefresh moves idle open sessions to a harness release installed
	// while they ran.
	VersionRefresh bool
	// ComputerUse gives new chat sessions tools to drive desktop apps through
	// Cua Driver.
	ComputerUse bool
	// CommitAttribution is the Orchestrator attribution beta: new sessions
	// credit Orchestrator on their commits and PRs.
	CommitAttribution bool
	// SkillSharing gives every agent the user's skills it does not load itself.
	SkillSharing bool
	// SuggestNextMessage is the fork switch for next-message suggestions; off by default.
	SuggestNextMessage bool
	// Canvas is the design canvas (Developer mode): new chat sessions get the
	// canvas tools.
	Canvas bool
	// BotsExperience shows the bot UI in the app. Off by default.
	BotsExperience bool
	// SessionRetentionDays is how long an archived session is kept before the
	// daemon deletes it; 0 keeps it.
	SessionRetentionDays int
	AccountHandoff       bool
	// AutoPark parks idle and finished workers; AutoParkIdleMinutes is how
	// long a worker stays idle before it is parked.
	AutoPark            bool
	AutoParkIdleMinutes int
	// AutoParkPressure parks idle workers, longest-idle first, while memory
	// pressure is critical.
	AutoParkPressure bool
	UpdatedAt        time.Time
}

// GetAppSettings reads the preference row.
func (s *Store) GetAppSettings(ctx context.Context) (AppSettings, error) {
	row, err := s.qr.GetAppSettings(ctx)
	if err != nil {
		return AppSettings{}, errors.Errorf("read app settings: %w", err)
	}
	defaults := make(map[string]domain.HarnessDefault)
	if err := json.Unmarshal([]byte(row.HarnessDefaults), &defaults); err != nil {
		return AppSettings{}, errors.Errorf("read harness defaults: %w", err)
	}
	return AppSettings{
		HarnessDefaults: defaults,
		// Normalized on read: a value written by a build that knows a mode this
		// one does not must still resolve to something dispatchable.
		DefaultSessionMode:      domain.NormalizeSessionMode(row.DefaultSessionMode),
		GlobalOrchestratorRules: row.GlobalOrchestratorRules,
		GlobalWorkerRules:       row.GlobalWorkerRules,
		VersionRefresh:          row.VersionRefresh,
		ComputerUse:             row.ComputerUse,
		CommitAttribution:       row.CommitAttribution,
		SkillSharing:            row.SkillSharing,
		SuggestNextMessage:      row.SuggestNextMessage,
		Canvas:                  row.Canvas,
		BotsExperience:          row.BotsExperience,
		SessionRetentionDays:    int(row.SessionRetentionDays),
		AccountHandoff:          row.AccountHandoff,
		AutoPark:                row.AutoPark,
		AutoParkIdleMinutes:     int(row.AutoParkIdleMinutes),
		AutoParkPressure:        row.AutoParkPressure,
		UpdatedAt:               row.UpdatedAt,
	}, nil
}

// SetDefaultSessionMode persists the default interface for new sessions.
func (s *Store) SetDefaultSessionMode(ctx context.Context, mode domain.SessionMode, now time.Time) error {
	if !mode.Valid() {
		return errors.Errorf("invalid session mode %q", mode)
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if err := s.qw.SetDefaultSessionMode(ctx, gen.SetDefaultSessionModeParams{
		DefaultSessionMode: mode,
		UpdatedAt:          now,
	}); err != nil {
		return errors.Errorf("set session mode: %w", err)
	}
	return nil
}

// SetGlobalOrchestratorRules persists the daemon-wide orchestrator rules.
func (s *Store) SetGlobalOrchestratorRules(ctx context.Context, rules string, now time.Time) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if err := s.qw.SetGlobalOrchestratorRules(ctx, gen.SetGlobalOrchestratorRulesParams{
		GlobalOrchestratorRules: rules,
		UpdatedAt:               now,
	}); err != nil {
		return errors.Errorf("set global orchestrator rules: %w", err)
	}
	return nil
}

// SetGlobalWorkerRules persists the daemon-wide worker rules.
func (s *Store) SetGlobalWorkerRules(ctx context.Context, rules string, now time.Time) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if err := s.qw.SetGlobalWorkerRules(ctx, gen.SetGlobalWorkerRulesParams{
		GlobalWorkerRules: rules,
		UpdatedAt:         now,
	}); err != nil {
		return errors.Errorf("set global worker rules: %w", err)
	}
	return nil
}

// SetVersionRefresh persists whether open sessions move to new harness releases.
func (s *Store) SetVersionRefresh(ctx context.Context, enabled bool, now time.Time) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if err := s.qw.SetVersionRefresh(ctx, gen.SetVersionRefreshParams{
		VersionRefresh: enabled,
		UpdatedAt:      now,
	}); err != nil {
		return errors.Errorf("set version refresh: %w", err)
	}
	return nil
}

// SetComputerUse persists whether new chat sessions get the computer-use tools.
func (s *Store) SetComputerUse(ctx context.Context, enabled bool, now time.Time) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if err := s.qw.SetComputerUse(ctx, gen.SetComputerUseParams{
		ComputerUse: enabled,
		UpdatedAt:   now,
	}); err != nil {
		return errors.Errorf("set computer use: %w", err)
	}
	return nil
}

// SetCommitAttribution persists the Orchestrator attribution beta switch.
func (s *Store) SetCommitAttribution(ctx context.Context, enabled bool, now time.Time) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if err := s.qw.SetCommitAttribution(ctx, gen.SetCommitAttributionParams{
		CommitAttribution: enabled,
		UpdatedAt:         now,
	}); err != nil {
		return errors.Errorf("set commit attribution: %w", err)
	}
	return nil
}

// SetSkillSharing persists whether agents get the user's skills they miss.
func (s *Store) SetSkillSharing(ctx context.Context, enabled bool, now time.Time) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if err := s.qw.SetSkillSharing(ctx, gen.SetSkillSharingParams{
		SkillSharing: enabled,
		UpdatedAt:    now,
	}); err != nil {
		return errors.Errorf("set skill sharing: %w", err)
	}
	return nil
}

// SetSuggestNextMessage persists whether next-message suggestions are generated.
func (s *Store) SetSuggestNextMessage(ctx context.Context, enabled bool, now time.Time) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if err := s.qw.SetSuggestNextMessage(ctx, gen.SetSuggestNextMessageParams{
		SuggestNextMessage: enabled,
		UpdatedAt:          now,
	}); err != nil {
		return errors.Errorf("set suggest next message: %w", err)
	}
	return nil
}

// SetCanvas persists whether new chat sessions get the design canvas.
func (s *Store) SetCanvas(ctx context.Context, enabled bool, now time.Time) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if err := s.qw.SetCanvas(ctx, gen.SetCanvasParams{Canvas: enabled, UpdatedAt: now}); err != nil {
		return errors.Errorf("set canvas: %w", err)
	}
	return nil
}

// SetBotsExperience persists whether the app shows the bot UI.
func (s *Store) SetBotsExperience(ctx context.Context, enabled bool, now time.Time) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if err := s.qw.SetBotsExperience(ctx, gen.SetBotsExperienceParams{
		BotsExperience: enabled,
		UpdatedAt:      now,
	}); err != nil {
		return errors.Errorf("set bots experience: %w", err)
	}
	return nil
}

// SetSessionRetentionDays persists how long archived sessions are kept.
func (s *Store) SetSessionRetentionDays(ctx context.Context, days int, now time.Time) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if err := s.qw.SetSessionRetentionDays(ctx, gen.SetSessionRetentionDaysParams{
		SessionRetentionDays: int64(days),
		UpdatedAt:            now,
	}); err != nil {
		return errors.Errorf("set session retention: %w", err)
	}
	return nil
}

// SetAccountHandoff stores the usage-limit account handoff setting.
func (s *Store) SetAccountHandoff(ctx context.Context, enabled bool, now time.Time) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if err := s.qw.SetAccountHandoff(ctx, gen.SetAccountHandoffParams{
		AccountHandoff: enabled,
		UpdatedAt:      now,
	}); err != nil {
		return errors.Errorf("set account handoff: %w", err)
	}
	return nil
}

// SetAutoPark persists automatic parking and its idle period.
func (s *Store) SetAutoPark(ctx context.Context, enabled bool, idleMinutes int, now time.Time) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if err := s.qw.SetAutoPark(ctx, gen.SetAutoParkParams{
		AutoPark:            enabled,
		AutoParkIdleMinutes: int64(idleMinutes),
		UpdatedAt:           now,
	}); err != nil {
		return errors.Errorf("set auto park: %w", err)
	}
	return nil
}

// SetAutoParkPressure persists parking for memory pressure.
func (s *Store) SetAutoParkPressure(ctx context.Context, enabled bool, now time.Time) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if err := s.qw.SetAutoParkPressure(ctx, gen.SetAutoParkPressureParams{
		AutoParkPressure: enabled,
		UpdatedAt:        now,
	}); err != nil {
		return errors.Errorf("set auto park pressure: %w", err)
	}
	return nil
}

// SetHarnessDefault updates one entry atomically so concurrent saves for other
// harnesses cannot overwrite each other. Empty values remove the override.
func (s *Store) SetHarnessDefault(ctx context.Context, agent domain.AgentHarness, value domain.HarnessDefault, now time.Time) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	path := `$."` + string(agent) + `"`
	if value.IsZero() {
		return s.qw.ResetHarnessDefault(ctx, gen.ResetHarnessDefaultParams{HarnessPath: path, UpdatedAt: now})
	}
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return s.qw.SetHarnessDefault(ctx, gen.SetHarnessDefaultParams{HarnessPath: path, Config: string(data), UpdatedAt: now})
}
