package domain

import "time"

// RoutingLogRecord is a local snapshot of one routed launch or remote placement.
type RoutingLogRecord struct {
	ID                    int64                 `json:"id"`
	At                    time.Time             `json:"at"`
	ProjectID             ProjectID             `json:"projectId"`
	Source                string                `json:"source" enum:"cli,orchestrator,ui,reviewer"`
	OrchestratorSessionID SessionID             `json:"orchestratorSessionId,omitempty"`
	SessionID             SessionID             `json:"sessionId,omitempty"`
	ReviewRunID           string                `json:"reviewRunId,omitempty"`
	WorkerHost            string                `json:"workerHost,omitempty"`
	TaskName              string                `json:"taskName,omitempty"`
	IssueID               IssueID               `json:"issueId,omitempty"`
	Mode                  SmartRoutingMode      `json:"mode" enum:"off,preview,on"`
	Category              string                `json:"category,omitempty"`
	CategorySource        string                `json:"categorySource,omitempty" enum:"explicit,classified,default"`
	Selection             string                `json:"selection,omitempty" enum:"balanced,ordered"`
	Chosen                *RoutingLogChoice     `json:"chosen,omitempty"`
	Launch                *RoutingLogChoice     `json:"launch,omitempty"`
	Pins                  []string              `json:"pins,omitempty"`
	Candidates            []RoutingLogCandidate `json:"candidates,omitempty"`
	Reason                string                `json:"reason"`
	Detail                string                `json:"detail"`
	Prompt                *string               `json:"prompt,omitempty"`
}

// RoutingLogChoice identifies the harness, model, effort, and account.
type RoutingLogChoice struct {
	RoutePreviewCandidate
	Effort string `json:"effort,omitempty"`
}

// RoutingLogCandidate captures an evaluated choice and why it was skipped.
type RoutingLogCandidate struct {
	RoutingLogChoice
	Windows     []RoutingLogWindow `json:"windows,omitempty"`
	FetchedAt   *time.Time         `json:"fetchedAt,omitempty"`
	Freshness   string             `json:"freshness" enum:"fresh,stale,unknown"`
	LiveWorkers *int               `json:"liveWorkers,omitempty"`
	Weight      *float64           `json:"weight,omitempty"`
	Skipped     string             `json:"skipped,omitempty"`
}

// RoutingLogWindow captures a subscription meter at decision time.
type RoutingLogWindow struct {
	ID              string     `json:"id"`
	Label           string     `json:"label"`
	Scope           string     `json:"scope,omitempty"`
	DurationMinutes int        `json:"durationMinutes,omitempty"`
	UsedPercent     *float64   `json:"usedPercent,omitempty"`
	ResetsAt        *time.Time `json:"resetsAt,omitempty"`
	Freshness       string     `json:"freshness" enum:"fresh,stale,unknown"`
}

// RoutingLogSink hands a routing decision off for best-effort storage.
type RoutingLogSink func(RoutingLogRecord)
