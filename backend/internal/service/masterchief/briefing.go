package masterchief

import (
	"context"
	"sort"
	"strings"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

const (
	maxBriefingWorkers  = 2000
	maxSourceReports    = 20
	briefingSummaryRune = 200
)

// Reports status of a briefing project: unreadable is missing data, none means
// no live worker has reported, clear means no report asks for the person.
const (
	ReportsUnreadable = "unreadable"
	ReportsNone       = "none"
	ReportsClear      = "clear"
	ReportsAttention  = "attention"
)

// BriefingWorker is one live worker's newest report, as the briefing lists it.
type BriefingWorker struct {
	SessionID   domain.SessionID
	SessionName string
	ProjectID   domain.ProjectID
	ProjectName string
	Owner       string
	Category    domain.MasterChiefCategory
	ReportID    string
	ReportState domain.ReportState
	Summary     string
	ReportedAt  *time.Time
}

// BriefingCounts counts a project's live workers by the category of their newest report.
type BriefingCounts struct {
	Urgent        int
	Decision      int
	Informational int
	Background    int
	NoReport      int
}

// BriefingProject is one project of the snapshot.
type BriefingProject struct {
	domain.ProjectAvailability
	Reports        string
	Counts         BriefingCounts
	Workers        int
	LatestReportAt *time.Time
}

// BriefingPage is one page of the cross-project snapshot.
type BriefingPage struct {
	Projects   []BriefingProject
	NeedsYou   []BriefingWorker
	NextCursor string
	ObservedAt time.Time
	Total      int
	// Partial is true when any project on the page could not be read in full.
	Partial bool
}

// Briefing reads a page of projects with their workers' newest reports. It
// reads report rows as they are and never changes their delivery.
func (s *Service) Briefing(ctx context.Context, caller Caller, cursor string, limit int) (BriefingPage, error) {
	if _, err := s.Authorize(ctx, caller, domain.MasterChiefActionBriefing); err != nil {
		return BriefingPage{}, err
	}
	scope, err := s.Scope(ctx)
	if err != nil {
		return BriefingPage{}, err
	}
	var only []domain.ProjectID
	if len(scope.Projects) > 0 {
		only = scope.Projects
	}
	inspect, err := s.inspectProjects(ctx, cursor, limit, only)
	if err != nil {
		return BriefingPage{}, err
	}
	page := BriefingPage{NextCursor: inspect.NextCursor, ObservedAt: inspect.ObservedAt, Total: inspect.Total}
	workers, workersErr := s.d.Store.LiveWorkerLatestReports(ctx, maxBriefingWorkers)
	if workersErr != nil {
		s.d.Logger.Warn("masterchief: list worker reports", "error", workersErr)
	}
	byProject := map[domain.ProjectID][]domain.WorkerLatestReport{}
	for _, w := range workers {
		byProject[w.ProjectID] = append(byProject[w.ProjectID], w)
	}
	for _, availability := range inspect.Projects {
		project := BriefingProject{ProjectAvailability: availability}
		if availability.Availability == domain.OrchestratorUncertain && availability.Reason == "sessions_unreadable" {
			page.Partial = true
		}
		if workersErr != nil {
			project.Reports = ReportsUnreadable
			page.Partial = true
			page.Projects = append(page.Projects, project)
			continue
		}
		for _, w := range byProject[availability.ProjectID] {
			project.Workers++
			if w.ReportID == "" {
				project.Counts.NoReport++
				continue
			}
			category := domain.CategoryOfReport(w.ReportState)
			countCategory(&project.Counts, category)
			if w.ReportedAt != nil && (project.LatestReportAt == nil || w.ReportedAt.After(*project.LatestReportAt)) {
				project.LatestReportAt = w.ReportedAt
			}
			if category.NeedsYou() {
				page.NeedsYou = append(page.NeedsYou, briefingWorker(w, availability.ProjectName, category))
			}
		}
		project.Reports = reportsStatus(project)
		page.Projects = append(page.Projects, project)
	}
	sortNeedsYou(page.NeedsYou)
	return page, nil
}

// Source lists a session's newest state reports for the source drawer.
func (s *Service) Source(ctx context.Context, caller Caller, session domain.SessionID) ([]domain.SourceReport, error) {
	if _, err := s.Authorize(ctx, caller, domain.MasterChiefActionBriefing); err != nil {
		return nil, err
	}
	return s.d.Store.SessionStateReports(ctx, session, maxSourceReports)
}

func countCategory(c *BriefingCounts, category domain.MasterChiefCategory) {
	switch category {
	case domain.MasterChiefCategoryUrgent:
		c.Urgent++
	case domain.MasterChiefCategoryDecision:
		c.Decision++
	case domain.MasterChiefCategoryInformational:
		c.Informational++
	default:
		c.Background++
	}
}

func reportsStatus(p BriefingProject) string {
	switch {
	case p.Counts.Urgent+p.Counts.Decision > 0:
		return ReportsAttention
	case p.Workers == p.Counts.NoReport:
		return ReportsNone
	default:
		return ReportsClear
	}
}

func briefingWorker(w domain.WorkerLatestReport, projectName string, category domain.MasterChiefCategory) BriefingWorker {
	name := strings.TrimSpace(w.DisplayName)
	if name == "" {
		name = string(w.SessionID)
	}
	return BriefingWorker{
		SessionID: w.SessionID, SessionName: name, ProjectID: w.ProjectID, ProjectName: projectName,
		Owner: strings.TrimSpace(w.OwnerName), Category: category, ReportID: w.ReportID, ReportState: w.ReportState,
		Summary: summarize(w.ReportNote), ReportedAt: w.ReportedAt,
	}
}

func summarize(note string) string {
	line := strings.Join(strings.Fields(note), " ")
	runes := []rune(line)
	if len(runes) <= briefingSummaryRune {
		return line
	}
	return string(runes[:briefingSummaryRune-1]) + "…"
}

func sortNeedsYou(items []BriefingWorker) {
	sort.SliceStable(items, func(i, j int) bool {
		a, b := items[i], items[j]
		if a.Category.Rank() != b.Category.Rank() {
			return a.Category.Rank() < b.Category.Rank()
		}
		at, bt := timeOrZero(a.ReportedAt), timeOrZero(b.ReportedAt)
		if !at.Equal(bt) {
			return at.After(bt)
		}
		return a.SessionID < b.SessionID
	})
}

func timeOrZero(t *time.Time) time.Time {
	if t == nil {
		return time.Time{}
	}
	return *t
}
