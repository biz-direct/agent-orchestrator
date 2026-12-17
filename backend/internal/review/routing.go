package review

import (
	"context"
	"slices"
	"strings"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/smartrouting"
)

type routedReviewPlan struct {
	decision   domain.RoutePreviewResult
	reviews    []PRReviewState
	due        map[string]domain.RoutePreviewResult
	projectEnv map[string]string
	busy       domain.ReviewerHarness
	release    func()
}

func (e *Engine) planRoutedReview(ctx context.Context, worker domain.SessionRecord, opts TriggerOptions, source domain.ReviewTriggerSource, prs []domain.PullRequest, runs *[]domain.ReviewRun) (*routedReviewPlan, error) {
	if opts.Harness != "" || !opts.Config.IsZero() || opts.InterfaceMode != "" || worker.ReviewerHarness != "" || !worker.ReviewerConfig.IsZero() || worker.ProjectID == "" || e.projects == nil {
		return nil, nil
	}
	project, found, err := e.projects.GetProject(ctx, string(worker.ProjectID))
	if err != nil || !found || len(project.Config.ReviewerRouting) == 0 {
		return nil, err
	}
	if err := project.Config.ValidateReviewerRouting(); err != nil {
		return nil, errors.Errorf("%w: %v", ErrReviewerRoutingUnavailable, err)
	}
	settled, err := e.evaluateSessionLocked(ctx, worker.ID)
	if err != nil {
		return nil, err
	}
	if settled {
		*runs, err = e.store.ListReviewRunsBySession(ctx, worker.ID)
		if err != nil {
			return nil, err
		}
	}
	reviews := Plan(prs, *runs)
	if source == domain.ReviewTriggerAuto {
		reviews = PlanAuto(prs, *runs)
	}
	plan := &routedReviewPlan{reviews: reviews, due: make(map[string]domain.RoutePreviewResult), projectEnv: project.Config.Env, release: func() {}}
	active := slices.ContainsFunc(*runs, func(run domain.ReviewRun) bool { return run.Status.IsActive() })
	if source == domain.ReviewTriggerAuto && active {
		return plan, nil
	}
	rows, err := e.store.ListReviewsBySession(ctx, worker.ID)
	if err != nil {
		return nil, err
	}
	launchModes := make(map[domain.ReviewerHarness]domain.ReviewerInterfaceMode, len(rows))
	activeTerminal := false
	for _, row := range rows {
		launchModes[row.Harness] = e.reviewerLaunchMode(row.Harness, row, "")
		activeTerminal = activeTerminal || (row.InterfaceMode != domain.ReviewerInterfaceChat && HasRunningRun(*runs, row.Harness))
	}
	preflightResults := make(map[domain.ReviewerHarness]string)
	preflight := func(harness domain.ReviewerHarness) string {
		if why, checked := preflightResults[harness]; checked {
			return why
		}
		mode, known := launchModes[harness]
		if !known {
			mode = e.launcher.InterfaceMode(harness)
			launchModes[harness] = mode
		}
		why := e.routedReviewerPreflight(ctx, worker, harness, mode)
		preflightResults[harness] = why
		return why
	}
	var releaseCodex func()
	defer func() {
		if releaseCodex != nil {
			releaseCodex()
		}
	}()
	codexChecked := opts.CodexAdmitted || e.codexOperationGate == nil
	codexAvailable := codexChecked
	quota := func(ctx context.Context, harness domain.AgentHarness) (*domain.AgentAccountLimits, string) {
		if harness == domain.HarnessCodex && !codexChecked {
			codexChecked = true
			release, err := e.codexOperationGate.AcquireShared(ctx)
			if err == nil {
				releaseCodex, codexAvailable = release, true
			}
		}
		if harness == domain.HarnessCodex && !codexAvailable {
			return nil, "the Codex account is being changed"
		}
		if e.routingQuota == nil {
			return nil, "subscription accounting is unavailable"
		}
		return e.routingQuota(ctx, harness, project.Config.Env)
	}
	pair := project.Config.ReviewerRouting
	var defaultDecision domain.RoutePreviewResult
	for _, state := range reviews {
		if !routedHeadDue(state, *runs, opts, source) {
			continue
		}
		var original *domain.ReviewRun
		var position int
		if source == domain.ReviewTriggerAuto && state.LatestRun != nil {
			original, position = routedRetryRun(pair, state, *runs)
		}
		decision := defaultDecision
		switch {
		case original != nil && position < 0:
			decision = domain.RoutePreviewResult{Reason: "no_eligible_choice", Detail: "The original reviewer for this PR head is no longer in the approved pair. Request a rerun to choose a new reviewer."}
		case original != nil:
			choice := pair[position]
			if original.RoutingDecision != nil && original.RoutingDecision.Reason == "subscription_headroom" {
				position = max(position, 1)
			}
			decision = smartrouting.SelectReviewer(ctx, []domain.ReviewerRoutingChoice{choice}, position, e.routingCatalog, quota, e.clock(), preflight)
			if decision.Candidate != nil {
				decision.Detail = "Retrying this PR head with its original reviewer. " + decision.Detail
			}
		case decision.Reason == "":
			decision = smartrouting.SelectReviewer(ctx, pair, 0, e.routingCatalog, quota, e.clock(), preflight)
			defaultDecision = decision
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if decision.Candidate == nil {
			if plan.decision.Candidate == nil {
				plan.decision = decision
			}
			continue
		}
		harness := domain.ReviewerHarness(decision.Candidate.Harness)
		if HasRunningRun(*runs, harness) || (activeTerminal && launchModes[harness] == domain.ReviewerInterfaceTUI) {
			plan.busy = harness
			continue
		}
		if plan.decision.Candidate == nil {
			plan.decision = decision
		}
		if *plan.decision.Candidate == *decision.Candidate && plan.decision.EffectiveEffort == decision.EffectiveEffort {
			plan.due[state.PRURL] = decision
		}
	}
	if plan.decision.Candidate != nil && plan.decision.Candidate.Harness == domain.HarnessCodex && releaseCodex != nil {
		plan.release = releaseCodex
		releaseCodex = nil
	}
	return plan, nil
}

func routedHeadDue(state PRReviewState, runs []domain.ReviewRun, opts TriggerOptions, source domain.ReviewTriggerSource) bool {
	if state.Status == ReviewStateIneligible {
		return false
	}
	if opts.Rerun {
		return true
	}
	if opts.RejectReviewedHead {
		return !headHasReview(runs, state.PRURL, state.TargetSHA)
	}
	if source == domain.ReviewTriggerAuto {
		return state.Status == ReviewStateNeedsReview && !autoReviewHeadBlocked(runs, state.PRURL, state.TargetSHA, "")
	}
	return state.Status == ReviewStateNeedsReview || state.Status == ReviewStateChangesRequested
}

func routedRetryRun(choices []domain.ReviewerRoutingChoice, state PRReviewState, runs []domain.ReviewRun) (*domain.ReviewRun, int) {
	var original *domain.ReviewRun
	position := -1
	for i := range runs {
		run := &runs[i]
		if run.PRURL != state.PRURL || run.TargetSHA != state.TargetSHA || (original != nil && !run.CreatedAt.Before(original.CreatedAt)) {
			continue
		}
		index := slices.IndexFunc(choices, func(choice domain.ReviewerRoutingChoice) bool {
			return choice.Harness == run.Harness && choice.Model == run.ReviewerModel
		})
		if index >= 0 || run.RoutingDecision != nil {
			original, position = run, index
		}
	}
	return original, position
}

func (e *Engine) routedReviewerPreflight(ctx context.Context, worker domain.SessionRecord, harness domain.ReviewerHarness, mode domain.ReviewerInterfaceMode) string {
	release, err := e.beginHarnessUse(harness)
	if err != nil {
		return err.Error()
	}
	defer release()
	if err := e.launcher.Preflight(ctx, harness, worker.Metadata.WorkspacePath, mode); err != nil {
		return "reviewer preflight failed: " + strings.TrimSpace(err.Error())
	}
	return ""
}

func (e *Engine) reviewerLaunchMode(harness domain.ReviewerHarness, row domain.Review, override domain.ReviewerInterfaceMode) domain.ReviewerInterfaceMode {
	if override != "" {
		return override
	}
	if row.InterfaceMode == domain.ReviewerInterfaceTUI {
		return domain.ReviewerInterfaceTUI
	}
	return e.launcher.InterfaceMode(harness)
}

func (e *Engine) logReviewerRouting(worker domain.SessionRecord, run domain.ReviewRun, spec LaunchSpec) {
	decision := run.RoutingDecision
	if decision.Candidate == nil {
		return
	}
	chosen := domain.RoutingLogChoice{RoutePreviewCandidate: *decision.Candidate, Effort: decision.EffectiveEffort}
	chosen.AccountID = decision.LogAccountID
	prompt, _ := reviewTexts(spec)
	e.routingLog(domain.RoutingLogRecord{
		At: run.CreatedAt.UTC(), ProjectID: worker.ProjectID, Source: "reviewer",
		SessionID: worker.ID, ReviewRunID: run.ID, TaskName: worker.DisplayName, IssueID: worker.IssueID,
		Mode: domain.SmartRoutingOn, Selection: decision.LogSelection, Chosen: &chosen, Launch: &chosen,
		Candidates: decision.LogCandidates, Reason: decision.Reason, Detail: decision.Detail, Prompt: &prompt,
	})
}
