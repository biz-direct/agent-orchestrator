package daemon

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/service/pipelineruns"
	sessionsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/session"
	sessionmanager "github.com/aoagents/agent-orchestrator/backend/internal/session_manager"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
	sqlstore "github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/store"
)

type issueChainRuntime interface {
	SendSemantic(context.Context, domain.SessionID, string, string) error
	IsParked(context.Context, domain.SessionID) (bool, error)
	Wake(context.Context, domain.SessionID) (domain.SessionRecord, error)
}

type issueChainWorkers struct {
	store     *sqlite.Store
	runtime   issueChainRuntime
	sessions  *sessionsvc.Service
	pipelines *pipelineruns.Service
}

func (w issueChainWorkers) Validate(ctx context.Context, rec domain.SessionRecord, fresh bool) error {
	_, mirror, err := w.store.GetMirroredRemoteWorker(ctx, string(rec.ID))
	if err != nil {
		return err
	}
	if mirror {
		return apierr.Invalid("ISSUE_CHAIN_REMOTE_MIRROR", "Enable the chain on the daemon that owns the worker, not its remote mirror", nil)
	}
	if fresh {
		delegated, err := w.store.IsSessionDelegated(ctx, rec.ID)
		if err != nil {
			return err
		}
		if delegated {
			return apierr.Invalid("ISSUE_CHAIN_REMOTE_SPAWN", "Use same-worker handoff for a worker delegated to this host", nil)
		}
	}
	return nil
}

func (w issueChainWorkers) Ready(ctx context.Context, rec domain.SessionRecord) error {
	if busy, err := w.store.HasUnfinishedPipelineRun(ctx, rec.ID); err != nil {
		return err
	} else if busy {
		return errors.New("the current pipeline has not finished")
	}
	parked, err := w.runtime.IsParked(ctx, rec.ID)
	if err != nil {
		return err
	}
	if parked {
		_, err := w.runtime.Wake(ctx, rec.ID)
		if !errors.Is(err, sessionmanager.ErrNotParked) {
			return err
		}
	}
	if rec.HibernatedAt != nil {
		return nil
	}
	if rec.Activity.State != domain.ActivityIdle && rec.Activity.State != domain.ActivityWaitingInput {
		return errors.New("worker is not idle")
	}
	return nil
}

func (w issueChainWorkers) ContextWarning(ctx context.Context, rec domain.SessionRecord) (string, error) {
	conversation, err := w.store.ConversationForSession(ctx, rec.ID)
	if errors.Is(err, sqlstore.ErrConversationNotFound) {
		return "; context usage is not available", nil
	}
	if err != nil {
		return "", err
	}
	var flags []string
	if conversation.CompactedAt != nil {
		flags = append(flags, "context has been compacted")
	}
	if usage := conversation.Usage; usage != nil && usage.ContextWindow > 0 && float64(usage.ContextUsed)/float64(usage.ContextWindow) >= 0.85 {
		flags = append(flags, "context is near its limit")
	}
	if len(flags) == 0 {
		return "", nil
	}
	return "; " + strings.Join(flags, "; "), nil
}

func (w issueChainWorkers) Send(ctx context.Context, id domain.SessionID, message, key string) (bool, error) {
	err := w.runtime.SendSemantic(ctx, id, message, key)
	return errors.Is(err, sessionmanager.ErrComposerBusy) ||
		errors.Is(err, sessionmanager.ErrSemanticAcceptanceUnsupported) && !errors.Is(err, sessionmanager.ErrPromptSubmissionUnobserved), err
}

func (w issueChainWorkers) Accepted(ctx context.Context, id domain.SessionID, launch, key string) (bool, error) {
	return w.store.SemanticDeliveryAccepted(ctx, id, launch, key)
}

func (w issueChainWorkers) Spawn(ctx context.Context, rec domain.SessionRecord, issue int, key string) (domain.SessionID, error) {
	if busy, err := w.store.HasUnfinishedPipelineRun(ctx, rec.ID); err != nil {
		return "", err
	} else if busy {
		return "", errors.New("the current pipeline has not finished")
	}
	selection := &domain.PipelineSelection{Mode: domain.PipelineModeNormalWorker}
	if run, found, err := w.store.GetLatestPipelineRunBySession(ctx, rec.ID); err != nil {
		return "", err
	} else if found {
		selection.Mode, selection.WorkflowID = domain.PipelineModeWorkflow, run.WorkflowID
	} else if intent, found, err := w.store.GetPipelineIntent(ctx, rec.ID); err != nil {
		return "", err
	} else if found && intent.WorkflowID != "" {
		selection.Mode, selection.WorkflowID = domain.PipelineModeWorkflow, intent.WorkflowID
	}
	if err := w.pipelines.ValidateSelection(ctx, rec.ProjectID, selection); err != nil {
		return "", err
	}
	var account string
	if provider, ok := domain.AgentAccountProviderFor(rec.Harness); ok {
		var err error
		account, _, err = w.store.GetSessionAgentAccount(ctx, rec.ID, provider)
		if err != nil {
			return "", err
		}
	}
	next, _, _, err := w.sessions.Spawn(ctx, ports.SpawnConfig{
		ProjectID: rec.ProjectID, IssueID: domain.IssueID(strconv.Itoa(issue)), Kind: domain.KindWorker,
		ParentSessionID: rec.ParentSessionID, Harness: rec.Harness, RequestedMode: domain.NormalizeSessionMode(rec.Mode),
		AgentConfig:         ports.AgentConfig{Model: rec.Metadata.Model, Effort: rec.Metadata.Effort, Permissions: rec.Metadata.Permissions},
		AgentConfigResolved: true, EffortOverride: true, AgentAccountID: account,
		TerminateOnPRMerge: &rec.TerminateOnPRMerge, ClientRequestID: key, ClientRequestHash: key,
		RequireNewBranch: true, CreatedBy: domain.SessionCreatedByAutomation,
	})
	if err != nil {
		return "", err
	}
	if next.IsTerminated {
		return "", errors.New("the previously started worker has been terminated")
	}
	_, err = w.pipelines.RecordIntent(ctx, pipelineruns.IntentInput{SessionID: next.ID, ProjectID: rec.ProjectID, Explicit: selection})
	return next.ID, err
}

func issueChainReporter(store *sqlite.Store, wake func()) func(context.Context, domain.IssueChain) error {
	return func(ctx context.Context, c domain.IssueChain) error {
		id := fmt.Sprintf("chain:%s:%d", c.ID, c.Sequence)
		if _, found, err := store.GetReport(ctx, id); found || err != nil {
			return err
		}
		source := c.Notice.WorkerID
		if _, found, err := store.GetSession(ctx, source); err != nil {
			return err
		} else if !found {
			sessions, err := store.ListSessions(ctx, c.ProjectID)
			if err != nil {
				return err
			}
			source = ""
			for _, rec := range sessions {
				if rec.Kind == domain.KindOrchestrator && !rec.IsTerminated {
					source = rec.ID
					break
				}
			}
			if source == "" {
				return errors.New("no session available to anchor the issue chain report")
			}
		}
		now := time.Now().UTC()
		_, err := store.CreateReport(ctx, domain.ReportRecord{
			ID: id, SessionID: source, ProjectID: c.ProjectID, State: domain.ReportCheckpoint,
			Note: fmt.Sprintf("Issue chain %s: %s", c.ID, c.Notice.Note), CreatedAt: now, AvailableAt: now, DeliveryState: domain.ReportPending, RepeatCount: 1,
		})
		if err == nil {
			wake()
		}
		return err
	}
}
