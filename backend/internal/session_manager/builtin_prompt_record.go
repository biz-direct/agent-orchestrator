package sessionmanager

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/smartrouting"
)

// builtinPromptFile records, per session, the shape of the built-in prompt its
// agent was last launched fresh with. It holds no prompt text.
const builtinPromptFile = "builtin-prompt.json"

const builtinPromptRecordVersion = 1

// builtinPromptRecord is the shape of a launch's built-in prompt sections, with
// ids, names, paths and the time zone swapped for placeholders, and a digest of
// each section as that shape rendered then. Re-rendering the same shape with the
// current code tells whether the built-in text changed since, while a changed
// project, time zone or setting never does.
type builtinPromptRecord struct {
	Version  int                    `json:"version"`
	Shape    builtinPromptShape     `json:"shape"`
	Sections []builtinSectionDigest `json:"sections"`
}

type builtinPromptShape struct {
	Role                  sessionPromptRole       `json:"role"`
	Standalone            bool                    `json:"standalone,omitempty"`
	MasterChief           bool                    `json:"masterChief,omitempty"`
	Chat                  bool                    `json:"chat,omitempty"`
	HasParent             bool                    `json:"hasParent,omitempty"`
	Automation            bool                    `json:"automation,omitempty"`
	StartedByUser         bool                    `json:"startedByUser,omitempty"`
	V2                    bool                    `json:"v2,omitempty"`
	RemoteWorker          bool                    `json:"remoteWorker,omitempty"`
	CodexChat             bool                    `json:"codexChat,omitempty"`
	ProjectID             string                  `json:"projectId,omitempty"`
	ProjectName           string                  `json:"projectName,omitempty"`
	Repo                  string                  `json:"repo,omitempty"`
	DefaultBranch         string                  `json:"defaultBranch,omitempty"`
	Path                  string                  `json:"path,omitempty"`
	WorkersRequestReview  bool                    `json:"workersRequestReview,omitempty"`
	RoutingMode           domain.SmartRoutingMode `json:"routingMode,omitempty"`
	RoutingCategories     []smartrouting.Category `json:"routingCategories,omitempty"`
	OrchestratorSessionID string                  `json:"orchestratorSessionId,omitempty"`
	ParentSessionID       string                  `json:"parentSessionId,omitempty"`
	TimeZone              string                  `json:"timeZone,omitempty"`
}

type builtinSectionDigest struct {
	Key    string `json:"key"`
	SHA256 string `json:"sha256"`
}

func promptPlaceholder(value, placeholder string) string {
	if strings.TrimSpace(value) == "" {
		return ""
	}
	return placeholder
}

func builtinShapeOf(cfg systemPromptConfig) builtinPromptShape {
	return builtinPromptShape{
		Role:                  cfg.Role,
		Standalone:            cfg.Standalone,
		MasterChief:           cfg.MasterChief,
		Chat:                  cfg.Chat,
		HasParent:             cfg.HasParent,
		Automation:            cfg.Automation,
		StartedByUser:         cfg.StartedByUser,
		V2:                    cfg.V2,
		RemoteWorker:          cfg.RemoteWorker,
		CodexChat:             cfg.CodexChat,
		ProjectID:             promptPlaceholder(cfg.Project.ID, "<project-id>"),
		ProjectName:           promptPlaceholder(cfg.Project.Name, "<project-name>"),
		Repo:                  promptPlaceholder(cfg.Project.Repo, "<repository>"),
		DefaultBranch:         promptPlaceholder(cfg.Project.DefaultBranch, "<default-branch>"),
		Path:                  promptPlaceholder(cfg.Project.Path, "<project-path>"),
		WorkersRequestReview:  cfg.Project.WorkersRequestReview,
		RoutingMode:           cfg.Project.RoutingMode,
		RoutingCategories:     cfg.Project.RoutingCategories,
		OrchestratorSessionID: promptPlaceholder(cfg.OrchestratorSessionID, "<orchestrator-session-id>"),
		ParentSessionID:       promptPlaceholder(cfg.ParentSessionID, "<parent-session-id>"),
		TimeZone:              promptPlaceholder(cfg.TimeZone, "UTC"),
	}
}

func (s builtinPromptShape) config() systemPromptConfig {
	return systemPromptConfig{
		Role:          s.Role,
		Standalone:    s.Standalone,
		MasterChief:   s.MasterChief,
		Chat:          s.Chat,
		HasParent:     s.HasParent,
		Automation:    s.Automation,
		StartedByUser: s.StartedByUser,
		V2:            s.V2,
		RemoteWorker:  s.RemoteWorker,
		CodexChat:     s.CodexChat,
		Project: promptProject{
			ID: s.ProjectID, Name: s.ProjectName, Repo: s.Repo, DefaultBranch: s.DefaultBranch, Path: s.Path,
			WorkersRequestReview: s.WorkersRequestReview, RoutingMode: s.RoutingMode, RoutingCategories: s.RoutingCategories,
		},
		OrchestratorSessionID: s.OrchestratorSessionID,
		ParentSessionID:       s.ParentSessionID,
		TimeZone:              s.TimeZone,
	}
}

func builtinSectionDigests(sections []PromptSection) []builtinSectionDigest {
	out := []builtinSectionDigest{}
	seen := map[string]int{}
	for i, section := range sections {
		if section.Layer != PromptLayerBuiltin {
			continue
		}
		key := section.Title
		if key == "" {
			key = fmt.Sprintf("section %d", i+1)
		}
		seen[key]++
		if n := seen[key]; n > 1 {
			key = fmt.Sprintf("%s #%d", key, n)
		}
		sum := sha256.Sum256([]byte(section.Text))
		out = append(out, builtinSectionDigest{Key: key, SHA256: hex.EncodeToString(sum[:])})
	}
	return out
}

func newBuiltinPromptRecord(cfg systemPromptConfig) builtinPromptRecord {
	shape := builtinShapeOf(cfg)
	return builtinPromptRecord{
		Version:  builtinPromptRecordVersion,
		Shape:    shape,
		Sections: builtinSectionDigests(buildSystemPromptSections(shape.config())),
	}
}

// outdated reports whether the current code renders the recorded shape into
// built-in sections other than the ones recorded: one changed, added or removed.
func (r builtinPromptRecord) outdated() bool {
	current := builtinSectionDigests(buildSystemPromptSections(r.Shape.config()))
	if len(current) != len(r.Sections) {
		return true
	}
	recorded := make(map[string]string, len(r.Sections))
	for _, section := range r.Sections {
		recorded[section.Key] = section.SHA256
	}
	for _, section := range current {
		if digest, ok := recorded[section.Key]; !ok || digest != section.SHA256 {
			return true
		}
	}
	return false
}

func (m *Manager) stageBuiltinPrompt(id domain.SessionID, cfg systemPromptConfig) {
	if cfg.V2 && cfg.Role == sessionPromptRoleOrchestrator {
		m.pendingBuiltin.Delete(id)
		return
	}
	data, err := json.Marshal(newBuiltinPromptRecord(cfg))
	if err != nil {
		return
	}
	m.pendingBuiltin.Store(id, data)
}

// stageForkBuiltinPrompt runs after a fork's prompt build. A native fork
// continues a copy of its original's conversation, which keeps the prompt the
// original began with, so it inherits the original's record, or none.
func (m *Manager) stageForkBuiltinPrompt(id domain.SessionID, fork *ports.SpawnFork) {
	if fork == nil || (fork.PrepareChat == nil && fork.PrepareTerminal == nil) {
		return
	}
	data, ok := m.readBuiltinPrompt(fork.SourceSessionID)
	if !ok {
		m.pendingBuiltin.Delete(id)
		return
	}
	m.pendingBuiltin.Store(id, data)
}

func (m *Manager) dropStagedBuiltinPrompt(id domain.SessionID) {
	m.pendingBuiltin.Delete(id)
}

// commitBuiltinPrompt writes the record staged for a fresh launch that
// succeeded. Best effort: a failed write leaves the session unknown.
func (m *Manager) commitBuiltinPrompt(id domain.SessionID) {
	staged, ok := m.pendingBuiltin.LoadAndDelete(id)
	if !ok {
		return
	}
	data, _ := staged.([]byte)
	dir := m.systemPromptDir(id)
	if dir == "" || id == "" || len(data) == 0 {
		return
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return
	}
	_ = os.WriteFile(filepath.Join(dir, builtinPromptFile), data, 0o600)
}

func (m *Manager) readBuiltinPrompt(id domain.SessionID) ([]byte, bool) {
	dir := m.systemPromptDir(id)
	if dir == "" || id == "" {
		return nil, false
	}
	data, err := os.ReadFile(filepath.Join(dir, builtinPromptFile))
	if err != nil || len(data) == 0 {
		return nil, false
	}
	return data, true
}

// builtinPromptOutOfDate reports whether the session's agent runs built-in
// instructions older than the current ones. A session with no readable record,
// such as one launched before records existed, is unknown and reports false.
func (m *Manager) builtinPromptOutOfDate(id domain.SessionID) bool {
	data, ok := m.readBuiltinPrompt(id)
	if !ok {
		return false
	}
	var record builtinPromptRecord
	if err := json.Unmarshal(data, &record); err != nil || record.Version != builtinPromptRecordVersion || len(record.Sections) == 0 {
		return false
	}
	return record.outdated()
}
