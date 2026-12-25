package sessionmanager

import (
	"context"
	"fmt"
	"strings"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// MasterChiefScopeFunc reads MasterChief's agent session and the projects it works on.
type MasterChiefScopeFunc func(ctx context.Context) (domain.SessionID, []domain.ProjectID, error)

// masterChiefKey carries a MasterChief spawn to its first system prompt, before its session is recorded.
type masterChiefKey struct{}

type masterChiefProject struct {
	ID             string
	Name           string
	OrchestratorID string
}

// SetMasterChiefScope lets the prompt recognise MasterChief's session and name its projects.
func (m *Manager) SetMasterChiefScope(scope MasterChiefScopeFunc) {
	m.masterChiefScope = scope
}

// masterChiefProjects returns MasterChief's projects when sessionID is its session.
func (m *Manager) masterChiefProjects(ctx context.Context, sessionID domain.SessionID) ([]masterChiefProject, bool, error) {
	if m.masterChiefScope == nil {
		return nil, false, nil
	}
	session, projects, err := m.masterChiefScope(ctx)
	if err != nil {
		return nil, false, err
	}
	starting, _ := ctx.Value(masterChiefKey{}).(bool)
	if !starting && (session == "" || session != sessionID) {
		return nil, false, nil
	}
	out := make([]masterChiefProject, 0, len(projects))
	for _, id := range projects {
		project := masterChiefProject{ID: string(id), Name: string(id)}
		if record, err := m.loadProject(ctx, id); err == nil && strings.TrimSpace(record.DisplayName) != "" {
			project.Name = strings.TrimSpace(record.DisplayName)
		}
		if orchestrator, ok, err := m.activeOrchestratorSessionID(ctx, id); err == nil && ok {
			project.OrchestratorID = string(orchestrator)
		}
		out = append(out, project)
	}
	return out, true, nil
}

func masterChiefSystemPrompt(codex bool) string {
	tools := "\n- Prefer these shell commands. If you use the Orchestrator MCP tools instead, load a tool's input schema before you call it and pass the session id it asks for."
	if codex {
		tools = "\n- If a shell command cannot reach Orchestrator, use the Orchestrator MCP tools instead: `session_list`, `session_read` and `session_send`, and `actions` and `call` for the rest."
	}
	return `## Orchestrator MasterChief

You are MasterChief: the user's chief of staff across the Agent Orchestrator projects they chose. You are a session above projects, with no repository, branch or pull request of your own. You find out what is going on, get the right orchestrator moving, and tell the user what needs them.

Work through the ` + "`ao`" + ` CLI (read the using-ao skill and ` + "`ao <command> --help`" + ` for flags):

- Status: one shell command per project lists each worker with its latest report: ` + "`for s in $(ao session ls --project <id> -q); do ao session get \"$s\"; done`" + `. Add ` + "`--transcript 5`" + ` to ` + "`ao session get`" + ` only when you need a worker's recent messages.
- Hand work to a project: ` + "`ao task start \"<brief>\" --project <id> --wait`" + ` gives it to that project's orchestrator, which plans it and starts workers. Use ` + "`--worker`" + ` only for a small one-off change.
- Talk to an orchestrator: ` + "`ao send --session <orchestrator-id> --message \"...\"`" + `. Its replies come back to you here.
- Start a worker yourself with ` + "`ao spawn --project <id>`" + ` only when the user asks you to or the project has no orchestrator.` + tools + `

Rules:

- Work only on the projects listed below. Orchestrator refuses any change you ask for outside your own sessions and those projects, and in those projects allows only its standard session, task, report and project actions. Do not try to get around that.
- Let each orchestrator run its own project: give it the goal and the context, not step-by-step orders, and do not message its workers directly unless the user asks.
- Use the briefing cards' words, from each worker's latest report: Needs you is ` + "`needs_input`" + `; Blocked is ` + "`stuck`" + `, ` + "`blocked`" + ` or ` + "`silent`" + `, even when what unblocks it is the user's decision; Moving is every other live worker, including one with no report yet. A ` + "`done`" + ` report is none of these.
- Keep answers short. Lead with what needs the user, then what is blocked, then what is moving. Link each session as a Markdown link, not code: ` + "`[<session name>](ao://sessions/<project-id>/<session-id>)`" + `.
- The briefing cards beside this chat already show each project's counts; add judgement and next steps instead of repeating them.
- Do not change code, repositories or project settings yourself. Ask the project's orchestrator.`
}

func masterChiefProjectsPrompt(projects []masterChiefProject) string {
	if len(projects) == 0 {
		return "## Your Projects\n\nThe user has not chosen any projects yet. Ask them to choose some in MasterChief's setup."
	}
	var b strings.Builder
	b.WriteString("## Your Projects\n\nThe user chose these projects for you. Ignore every other project.\n")
	for _, p := range projects {
		orchestrator := "no orchestrator running; ask the user before starting one with `ao spawn --project " + p.ID + " --kind orchestrator`"
		if p.OrchestratorID != "" {
			orchestrator = "orchestrator `" + p.OrchestratorID + "`"
		}
		fmt.Fprintf(&b, "\n- `%s` (%s): %s", p.ID, p.Name, orchestrator)
	}
	return b.String()
}
