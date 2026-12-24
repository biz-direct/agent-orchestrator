package masterchief

import (
	"context"
	"strings"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// CertifiedHarness is the only harness whose confined turn has been proven.
const CertifiedHarness = domain.HarnessClaudeCode

// DefaultChairModel is the model alias MasterChief answers with until the operator picks one.
const DefaultChairModel = "haiku"

const maxModelLength = 128

// ChairRunner runs confined turns that belong to no session.
type ChairRunner interface {
	RunConfinedTurn(ctx context.Context, req ports.ConfinedTurnRequest) (ports.ChatConfinedTurn, error)
	HarnessVersion(ctx context.Context, harness domain.AgentHarness) (string, error)
}

// Certification states.
const (
	CertificationPassed      = "passed"
	CertificationFailed      = "failed"
	CertificationNotRun      = "not_run"
	CertificationUnavailable = "unavailable"
)

// ChairView is the chair with the certification of the installed harness version.
type ChairView struct {
	Chair          domain.MasterChiefChair
	Saved          bool
	Supported      []domain.AgentHarness
	HarnessVersion string
	Certification  string
	Detail         string
	CheckedAt      *time.Time
}

// Consented reports whether the operator agreed to send evidence to the chair's provider.
func (v ChairView) Consented() bool {
	return v.Chair.ConsentAt != nil && v.Chair.ConsentProvider == string(v.Chair.Harness)
}

// ChairUpdate is the operator's chair choice.
type ChairUpdate struct {
	Harness domain.AgentHarness
	Model   string
	Consent bool
}

func defaultChair() domain.MasterChiefChair {
	return domain.MasterChiefChair{Harness: CertifiedHarness, Model: DefaultChairModel}
}

func (s *Service) chair(ctx context.Context) (domain.MasterChiefChair, bool, error) {
	chair, found, err := s.d.Store.MasterChiefChair(ctx)
	if err != nil {
		return domain.MasterChiefChair{}, false, apierr.InternalCause("MASTERCHIEF_UNREADABLE", "MasterChief chair could not be read", err)
	}
	if !found {
		return defaultChair(), false, nil
	}
	return chair, true, nil
}

// Chair reads the chair and the certification of the installed harness version.
func (s *Service) Chair(ctx context.Context, caller Caller) (ChairView, error) {
	if _, err := s.Authorize(ctx, caller, domain.MasterChiefActionChairRead); err != nil {
		return ChairView{}, err
	}
	chair, saved, err := s.chair(ctx)
	if err != nil {
		return ChairView{}, err
	}
	view := ChairView{Chair: chair, Saved: saved, Supported: []domain.AgentHarness{CertifiedHarness}}
	s.describeCertification(ctx, &view)
	return view, nil
}

func (s *Service) describeCertification(ctx context.Context, view *ChairView) {
	version, err := s.harnessVersion(ctx, view.Chair.Harness)
	if err != nil {
		view.Certification, view.Detail = CertificationUnavailable, "harness_version_unknown"
		return
	}
	view.HarnessVersion = version
	cert, found, err := s.d.Store.MasterChiefCertification(ctx, view.Chair.Harness, version, s.d.AOVersion)
	switch {
	case err != nil:
		view.Certification, view.Detail = CertificationUnavailable, "certification_unreadable"
	case !found:
		view.Certification = CertificationNotRun
	case cert.Passed:
		view.Certification, view.Detail, view.CheckedAt = CertificationPassed, cert.Detail, &cert.CheckedAt
	default:
		view.Certification, view.Detail, view.CheckedAt = CertificationFailed, cert.Detail, &cert.CheckedAt
	}
}

// SetChair saves the chair. Only the certified harness is accepted; consent
// names that harness's provider and is cleared when the harness changes.
func (s *Service) SetChair(ctx context.Context, caller Caller, update ChairUpdate, expectedVersion int64) (ChairView, error) {
	chief, err := s.Authorize(ctx, caller, domain.MasterChiefActionChairUpdate)
	if err != nil {
		return ChairView{}, err
	}
	if update.Harness == "" {
		update.Harness = CertifiedHarness
	}
	if update.Harness != CertifiedHarness {
		return ChairView{}, apierr.Invalid("UNSUPPORTED_HARNESS", "Only Claude Code can answer for MasterChief in this release", map[string]any{"supported": []string{string(CertifiedHarness)}})
	}
	model := strings.TrimSpace(update.Model)
	if model == "" {
		model = DefaultChairModel
	}
	if len(model) > maxModelLength || strings.ContainsAny(model, " \t\r\n") {
		return ChairView{}, apierr.Invalid("INVALID_MODEL", "The model must be one word of at most 128 characters", nil)
	}
	now := s.d.Clock()
	next := domain.MasterChiefChair{Harness: update.Harness, Model: model}
	if update.Consent {
		next.ConsentProvider, next.ConsentAt = string(update.Harness), &now
	}
	current, saved, err := s.chair(ctx)
	if err != nil {
		return ChairView{}, err
	}
	if update.Consent && current.ConsentAt != nil && current.ConsentProvider == string(update.Harness) {
		next.ConsentAt = current.ConsentAt
	}
	if !saved {
		current.Version = 0
	}
	ok, err := s.d.Store.SetMasterChiefChair(ctx, next, expectedVersion, now)
	if err != nil {
		return ChairView{}, err
	}
	if !ok {
		return ChairView{}, versionConflict(current.Version)
	}
	s.record(ctx, caller, domain.MasterChiefActionChairUpdate, domain.MasterChiefReasonAllowed, true, chief.Epoch, "", 0)
	return s.Chair(ctx, caller)
}

// Certify runs the self-test for the installed version of the chair's harness
// now, replacing an earlier result.
func (s *Service) Certify(ctx context.Context, caller Caller) (ChairView, error) {
	chief, err := s.Authorize(ctx, caller, domain.MasterChiefActionChairUpdate)
	if err != nil {
		return ChairView{}, err
	}
	chair, _, err := s.chair(ctx)
	if err != nil {
		return ChairView{}, err
	}
	if _, err := s.certify(ctx, chair.Harness, chair.Model, true); err != nil {
		return ChairView{}, err
	}
	s.record(ctx, caller, domain.MasterChiefActionChairUpdate, domain.MasterChiefReasonAllowed, true, chief.Epoch, "", 0)
	return s.Chair(ctx, caller)
}

func (s *Service) harnessVersion(ctx context.Context, harness domain.AgentHarness) (string, error) {
	if s.d.Chair == nil || harness != CertifiedHarness {
		return "", ports.ErrChatUnsupported
	}
	version, err := s.d.Chair.HarnessVersion(ctx, harness)
	if err != nil {
		return "", err
	}
	if version = strings.TrimSpace(version); version == "" {
		return "", ports.ErrChatUnsupported
	}
	return version, nil
}

// certify returns the certification of the installed harness version, running
// the self-test when none is stored or when again is set. One runs at a time.
func (s *Service) certify(ctx context.Context, harness domain.AgentHarness, model string, again bool) (domain.MasterChiefCertification, error) {
	version, err := s.harnessVersion(ctx, harness)
	if err != nil {
		return domain.MasterChiefCertification{}, apierr.Conflict("MASTERCHIEF_HARNESS_UNAVAILABLE", "The harness version could not be read, so it cannot be certified", nil)
	}
	s.certifyMu.Lock()
	defer s.certifyMu.Unlock()
	if !again {
		cert, found, err := s.d.Store.MasterChiefCertification(ctx, harness, version, s.d.AOVersion)
		if err != nil {
			return domain.MasterChiefCertification{}, err
		}
		if found {
			return cert, nil
		}
	}
	outcome := runSelfTest(ctx, s.d.Chair, harness, model, s.d.ScratchDir)
	cert := domain.MasterChiefCertification{
		Harness: harness, HarnessVersion: version, AOVersion: s.d.AOVersion,
		Passed: outcome.Passed, Detail: outcome.Detail, CheckedAt: s.d.Clock(),
	}
	if ctx.Err() != nil {
		return domain.MasterChiefCertification{}, ctx.Err()
	}
	if err := s.d.Store.RecordMasterChiefCertification(context.WithoutCancel(ctx), cert); err != nil {
		return domain.MasterChiefCertification{}, err
	}
	if !cert.Passed {
		s.d.Logger.Warn("masterchief: harness self-test failed", "harness", harness, "version", version, "detail", cert.Detail, "error", outcome.Err)
	}
	return cert, nil
}
