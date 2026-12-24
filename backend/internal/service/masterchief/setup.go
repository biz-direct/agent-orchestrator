package masterchief

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	sessionsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/session"
)

// Setup bounds.
const (
	MaxGoalRunes = 2000
	maxGroupName = 80
)

// Coverage reasons.
const (
	CoverageSessionsUnreadable = "sessions_unreadable"
	CoverageReportsUnreadable  = "reports_unreadable"
)

var quietTimePattern = regexp.MustCompile(`^([01][0-9]|2[0-3]):[0-5][0-9]$`)

// DiscoveredProject is one registered project as setup lists it.
type DiscoveredProject struct {
	ProjectID      domain.ProjectID
	Name           string
	RegisteredAt   time.Time
	ActiveSessions int
	Group          string
}

// GroupProposal is a suggested grouping the operator may accept or reject.
type GroupProposal struct {
	Key      string
	Name     string
	Projects []domain.ProjectID
}

// Coverage says what the active-organization read reached.
type Coverage struct {
	Scope      string
	Projects   int
	Covered    int
	Incomplete map[domain.ProjectID]string
	Complete   bool
	CheckedAt  time.Time
}

// SetupView is the saved choices with a fresh discovery.
type SetupView struct {
	Setup     domain.MasterChiefSetup
	Saved     bool
	Projects  []DiscoveredProject
	Proposals []GroupProposal
	Groups    []domain.MasterChiefGroup
	Coverage  Coverage
}

// SetupUpdate is a full replacement of the operator's setup choices.
type SetupUpdate struct {
	Step         domain.MasterChiefSetupStep
	Goals        string
	QuietStart   string
	QuietEnd     string
	Landing      domain.MasterChiefLanding
	HistoryScope string
	Skip         bool
	Complete     bool
}

func defaultSetup() domain.MasterChiefSetup {
	return domain.MasterChiefSetup{Step: domain.SetupStepDiscovery, Landing: domain.LandingUnchanged, HistoryScope: domain.HistoryScopeActive}
}

// Setup reads the saved choices and discovers the organization again. It only
// reads: no session, task, model turn or wake starts.
func (s *Service) Setup(ctx context.Context, caller Caller) (SetupView, error) {
	if _, err := s.Authorize(ctx, caller, domain.MasterChiefActionSetupRead); err != nil {
		return SetupView{}, err
	}
	setup, saved, err := s.d.Store.MasterChiefSetup(ctx)
	if err != nil {
		return SetupView{}, apierr.InternalCause("MASTERCHIEF_UNREADABLE", "MasterChief setup could not be read", err)
	}
	if !saved {
		setup = defaultSetup()
	}
	view := SetupView{Setup: setup, Saved: saved}
	if err := s.discover(ctx, &view); err != nil {
		return SetupView{}, err
	}
	return view, nil
}

func (s *Service) discover(ctx context.Context, view *SetupView) error {
	now := s.d.Clock()
	projects, err := s.d.Store.ListProjects(ctx)
	if err != nil {
		return apierr.InternalCause("MASTERCHIEF_UNREADABLE", "Projects could not be listed", err)
	}
	groups, err := s.d.Store.MasterChiefGroups(ctx)
	if err != nil {
		return apierr.InternalCause("MASTERCHIEF_UNREADABLE", "MasterChief groups could not be read", err)
	}
	view.Groups = groups
	view.Coverage = Coverage{Scope: view.Setup.HistoryScope, Projects: len(projects), Incomplete: map[domain.ProjectID]string{}, CheckedAt: now}
	active := true
	sessions, sessionsErr := s.d.Sessions.List(ctx, sessionsvc.ListFilter{Active: &active})
	counts := map[domain.ProjectID]int{}
	for _, sess := range sessions {
		counts[sess.ProjectID]++
	}
	_, reportsErr := s.d.Store.LiveWorkerLatestReports(ctx, 1)
	names := groupMembership(groups, projects)
	sort.Slice(projects, func(i, j int) bool { return projects[i].ID < projects[j].ID })
	for _, p := range projects {
		id := domain.ProjectID(p.ID)
		view.Projects = append(view.Projects, DiscoveredProject{
			ProjectID: id, Name: projectName(p), RegisteredAt: p.RegisteredAt.UTC(), ActiveSessions: counts[id], Group: names[id],
		})
		switch {
		case sessionsErr != nil:
			view.Coverage.Incomplete[id] = CoverageSessionsUnreadable
		case reportsErr != nil:
			view.Coverage.Incomplete[id] = CoverageReportsUnreadable
		default:
			view.Coverage.Covered++
		}
	}
	if sessionsErr != nil {
		s.d.Logger.Warn("masterchief: setup discovery sessions", "error", sessionsErr)
	}
	view.Coverage.Complete = view.Coverage.Covered == view.Coverage.Projects
	view.Proposals = proposeGroups(projects, groups)
	return nil
}

// groupMembership names each project's accepted group. A member counts only
// while the project keeps the registration it was accepted with.
func groupMembership(groups []domain.MasterChiefGroup, projects []domain.ProjectRecord) map[domain.ProjectID]string {
	registered := map[domain.ProjectID]time.Time{}
	for _, p := range projects {
		registered[domain.ProjectID(p.ID)] = p.RegisteredAt.UTC()
	}
	out := map[domain.ProjectID]string{}
	for _, g := range groups {
		if g.State != domain.GroupAccepted {
			continue
		}
		for _, m := range g.Projects {
			if at, ok := registered[m.ProjectID]; ok && at.Equal(m.RegisteredAt.UTC()) {
				if _, taken := out[m.ProjectID]; !taken {
					out[m.ProjectID] = g.Name
				}
			}
		}
	}
	return out
}

func (s *Service) groupNames(ctx context.Context) map[domain.ProjectID]string {
	projects, err := s.d.Store.ListProjects(ctx)
	if err != nil {
		return nil
	}
	groups, err := s.d.Store.MasterChiefGroups(ctx)
	if err != nil {
		return nil
	}
	return groupMembership(groups, projects)
}

// proposeGroups suggests one group per repository owner that two or more
// ungrouped projects share. The key names the exact registrations, so a change
// in membership is a new proposal and a decided one is not offered again.
func proposeGroups(projects []domain.ProjectRecord, groups []domain.MasterChiefGroup) []GroupProposal {
	decided := map[string]bool{}
	for _, g := range groups {
		decided[g.ProposalKey] = true
	}
	grouped := groupMembership(groups, projects)
	byOwner := map[string][]domain.ProjectRecord{}
	for _, p := range projects {
		if _, ok := grouped[domain.ProjectID(p.ID)]; ok {
			continue
		}
		if owner := repoOwner(p.RepoOriginURL); owner != "" {
			byOwner[owner] = append(byOwner[owner], p)
		}
	}
	owners := make([]string, 0, len(byOwner))
	for owner := range byOwner {
		owners = append(owners, owner)
	}
	sort.Strings(owners)
	var out []GroupProposal
	for _, owner := range owners {
		members := byOwner[owner]
		if len(members) < 2 {
			continue
		}
		sort.Slice(members, func(i, j int) bool { return members[i].ID < members[j].ID })
		hash := sha256.New()
		hash.Write([]byte(owner))
		ids := make([]domain.ProjectID, 0, len(members))
		for _, m := range members {
			_, _ = fmt.Fprintf(hash, "\n%s@%d", m.ID, m.RegisteredAt.UTC().UnixNano())
			ids = append(ids, domain.ProjectID(m.ID))
		}
		key := "owner:" + hex.EncodeToString(hash.Sum(nil))[:24]
		if decided[key] {
			continue
		}
		name := owner[strings.LastIndex(owner, "/")+1:]
		out = append(out, GroupProposal{Key: key, Name: clip(name, maxGroupName), Projects: ids})
	}
	return out
}

// repoOwner is "host/owner" of a repository URL, empty when there is none.
func repoOwner(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if !strings.Contains(raw, "://") {
		if at := strings.Index(raw, "@"); at >= 0 {
			raw = raw[at+1:]
		}
		raw = "ssh://" + strings.Replace(raw, ":", "/", 1)
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		return ""
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) < 2 || parts[0] == "" {
		return ""
	}
	return strings.ToLower(u.Hostname() + "/" + parts[0])
}

// SetSetup saves the operator's setup choices. Skip keeps them and marks setup
// skipped; Complete marks it done. The landing page changes only when chosen.
func (s *Service) SetSetup(ctx context.Context, caller Caller, update SetupUpdate, expectedVersion int64) (SetupView, error) {
	chief, err := s.Authorize(ctx, caller, domain.MasterChiefActionSetupUpdate)
	if err != nil {
		return SetupView{}, err
	}
	current, saved, err := s.d.Store.MasterChiefSetup(ctx)
	if err != nil {
		return SetupView{}, apierr.InternalCause("MASTERCHIEF_UNREADABLE", "MasterChief setup could not be read", err)
	}
	if !saved {
		current = defaultSetup()
	}
	next, err := validSetup(update, current)
	if err != nil {
		return SetupView{}, err
	}
	now := s.d.Clock()
	if update.Skip {
		next.SkippedAt = &now
	}
	if update.Complete {
		next.Step, next.CompletedAt, next.SkippedAt = domain.SetupStepDone, &now, nil
	}
	ok, err := s.d.Store.SetMasterChiefSetup(ctx, next, expectedVersion, now)
	if err != nil {
		return SetupView{}, err
	}
	if !ok {
		return SetupView{}, versionConflict(current.Version)
	}
	s.record(ctx, caller, domain.MasterChiefActionSetupUpdate, domain.MasterChiefReasonAllowed, true, chief.Epoch, "", 0)
	return s.Setup(ctx, caller)
}

func validSetup(update SetupUpdate, current domain.MasterChiefSetup) (domain.MasterChiefSetup, error) {
	invalid := func(message string) error { return apierr.Invalid("INVALID_SETUP", message, nil) }
	next := current
	switch update.Step {
	case "":
	case domain.SetupStepDiscovery, domain.SetupStepGoals, domain.SetupStepQuietHours, domain.SetupStepLanding,
		domain.SetupStepHistory, domain.SetupStepGroups, domain.SetupStepDone:
		next.Step = update.Step
	default:
		return next, invalid("Unknown setup step")
	}
	goals := strings.TrimSpace(update.Goals)
	if utf8.RuneCountInString(goals) > MaxGoalRunes {
		return next, invalid(fmt.Sprintf("Goals must be at most %d characters", MaxGoalRunes))
	}
	next.Goals = goals
	if (update.QuietStart == "") != (update.QuietEnd == "") {
		return next, invalid("Quiet hours need both a start and an end")
	}
	if update.QuietStart != "" && (!quietTimePattern.MatchString(update.QuietStart) || !quietTimePattern.MatchString(update.QuietEnd) || update.QuietStart == update.QuietEnd) {
		return next, invalid("Quiet hours are two different times written HH:MM")
	}
	next.QuietStart, next.QuietEnd = update.QuietStart, update.QuietEnd
	switch update.Landing {
	case "":
	case domain.LandingUnchanged, domain.LandingMasterChief:
		next.Landing = update.Landing
	default:
		return next, invalid("Unknown landing page")
	}
	switch update.HistoryScope {
	case "", domain.HistoryScopeActive:
		next.HistoryScope = domain.HistoryScopeActive
	default:
		return next, apierr.Invalid("UNSUPPORTED_HISTORY_SCOPE", "Only the active organization can be read in this release; old and archived transcripts are not processed", nil)
	}
	return next, nil
}

// DecideGroup accepts or rejects a current proposal once. Accepting binds each
// member to the registration it has now; rejecting stores no association.
func (s *Service) DecideGroup(ctx context.Context, caller Caller, proposalKey string, accept bool) (SetupView, error) {
	chief, err := s.Authorize(ctx, caller, domain.MasterChiefActionSetupUpdate)
	if err != nil {
		return SetupView{}, err
	}
	projects, err := s.d.Store.ListProjects(ctx)
	if err != nil {
		return SetupView{}, apierr.InternalCause("MASTERCHIEF_UNREADABLE", "Projects could not be listed", err)
	}
	groups, err := s.d.Store.MasterChiefGroups(ctx)
	if err != nil {
		return SetupView{}, apierr.InternalCause("MASTERCHIEF_UNREADABLE", "MasterChief groups could not be read", err)
	}
	var proposal *GroupProposal
	for _, p := range proposeGroups(projects, groups) {
		if p.Key == proposalKey {
			proposal = &p
			break
		}
	}
	if proposal == nil {
		return SetupView{}, apierr.Conflict("MASTERCHIEF_PROPOSAL_STALE", "This proposal changed or was already decided; review the current one", nil)
	}
	registered := map[domain.ProjectID]time.Time{}
	for _, p := range projects {
		registered[domain.ProjectID(p.ID)] = p.RegisteredAt
	}
	group := domain.MasterChiefGroup{ID: uuid.NewString(), ProposalKey: proposal.Key, Name: proposal.Name, State: domain.GroupRejected, DecidedAt: s.d.Clock()}
	if accept {
		group.State = domain.GroupAccepted
		for _, id := range proposal.Projects {
			group.Projects = append(group.Projects, domain.MasterChiefGroupProject{ProjectID: id, RegisteredAt: registered[id]})
		}
	}
	if _, _, err := s.d.Store.DecideMasterChiefGroup(ctx, group); err != nil {
		return SetupView{}, err
	}
	s.record(ctx, caller, domain.MasterChiefActionSetupUpdate, domain.MasterChiefReasonAllowed, true, chief.Epoch, "", 0)
	return s.Setup(ctx, caller)
}
