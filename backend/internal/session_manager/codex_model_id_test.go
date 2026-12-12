package sessionmanager

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	codexagent "github.com/aoagents/agent-orchestrator/backend/internal/adapters/agent/codex"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

type failingCatalog struct{}

func (failingCatalog) Models(context.Context, string, string, bool) (ports.AgentModelCatalog, error) {
	return ports.AgentModelCatalog{}, errors.New("catalog unavailable")
}

// A Codex model named by its display name, or by its id in another case,
// launches on the id the catalog lists: Codex takes only ids (#178). The
// display name arrives as the request's model or from the project config a
// controller synced to this worker host, with no --model.
func TestResolveAgentConfigLaunchesCodexOnTheCatalogIDForADisplayName(t *testing.T) {
	codexagent.ConfigureUnavailableModels("")
	t.Cleanup(func() { codexagent.ConfigureUnavailableModels("") })
	t.Setenv("CODEX_HOME", filepath.Join(t.TempDir(), "codex"))
	catalog := &refreshCountingCatalog{catalog: ports.AgentModelCatalog{Models: []ports.AgentModelInfo{
		{ID: "gpt-6.2-sol", Label: "GPT-6.2-Sol", IsDefault: true},
		{ID: "gpt-6.1-sol", Label: "GPT-6.1 Sol"},
	}}}
	m := &Manager{backgroundContext: context.Background(), modelCatalog: catalog}

	for _, tc := range []struct {
		name, requested string
		project         domain.ProjectConfig
		want            string
	}{
		{name: "requested display name", requested: "GPT-6.2-Sol", want: "gpt-6.2-sol"},
		{name: "requested label with spaces", requested: "GPT-6.1 Sol", want: "gpt-6.1-sol"},
		{name: "requested id in another case", requested: "GPT-6.1-SOL", want: "gpt-6.1-sol"},
		{name: "requested id", requested: "gpt-6.1-sol", want: "gpt-6.1-sol"},
		{name: "unlisted model is left to Codex", requested: "gpt-custom", want: "gpt-custom"},
		{name: "synced project default", project: domain.ProjectConfig{AgentConfig: domain.AgentConfig{Model: "GPT-6.2-Sol"}}, want: "gpt-6.2-sol"},
		{name: "synced worker default", project: domain.ProjectConfig{Worker: domain.RoleOverride{AgentConfig: domain.AgentConfig{Model: "GPT-6.2-Sol"}}}, want: "gpt-6.2-sol"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resolved, err := codexSpawn(m, "", tc.requested, tc.project)
			if err != nil {
				t.Fatal(err)
			}
			if resolved.Model != tc.want {
				t.Fatalf("model = %q, want %q", resolved.Model, tc.want)
			}
		})
	}

	// A catalog that cannot be read leaves the model as it was.
	m = &Manager{backgroundContext: context.Background(), modelCatalog: failingCatalog{}}
	if got := m.codexCatalogModelID(context.Background(), "p", "GPT-6.2-Sol"); got != "GPT-6.2-Sol" {
		t.Fatalf("model = %q, want it unchanged", got)
	}
}
