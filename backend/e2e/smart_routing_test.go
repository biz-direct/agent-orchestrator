//go:build !windows

package e2e

import (
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/sqlitetest"
)

func TestSmartRoutingLocalWorkerLaunch(t *testing.T) {
	installUsageLimitProviderStubs(t)
	dataDir := t.TempDir()
	now := time.Now()
	db, err := sqlitetest.Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.UpsertAgentModelCatalog(t.Context(), ports.CachedAgentModelCatalog{
		AgentID: "claude-code", CatalogJSON: `{"agentId":"claude-code","models":[{"id":"fixture-model"}]}`,
		FetchedAt: now, LastSuccessAt: now, RefreshState: "idle",
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	d := startDaemon(t, dataDir)
	projectID := seedProject(t, d, "smart-routing")
	projectPath := "/projects/" + projectID
	var project struct {
		Project struct{ Path string }
	}
	d.mustCall("GET", projectPath, http.StatusOK, nil, &project)
	policyDir := filepath.Join(project.Project.Path, ".ao")
	if err := os.MkdirAll(policyDir, 0o700); err != nil {
		t.Fatal(err)
	}
	const policy = `version: 1
categories:
  - id: general
    choices:
      - {harness: claude-code, model: fixture-model}
`
	policyPath := filepath.Join(policyDir, "routing.yaml")
	if err := os.WriteFile(policyPath, []byte(policy), 0o600); err != nil {
		t.Fatal(err)
	}
	setMode := func(mode, pipeline string) {
		settings := map[string]any{
			"worker":      map[string]any{"agent": "codex"},
			"agentConfig": map[string]any{"permissions": "default"},
		}
		if mode != "" {
			settings["smartRouting"] = map[string]string{"mode": mode}
		}
		if pipeline != "" {
			settings["defaultPipeline"] = map[string]string{"mode": "workflow", "workflowId": pipeline}
		}
		d.mustCall("PUT", projectPath+"/config", http.StatusOK, map[string]any{"config": settings}, nil)
	}
	setMode("", "")
	var preview domain.RoutePreviewResult
	d.mustCall("GET", projectPath+"/routing/preview", http.StatusOK, nil, &preview)
	if preview.Candidate == nil || preview.Candidate.Harness != domain.HarnessClaudeCode || preview.Candidate.Model != "fixture-model" {
		t.Fatalf("route preview = %+v", preview)
	}

	type task struct {
		ID              string
		Harness         domain.AgentHarness
		Model           string
		RoutingDecision *domain.RoutePreviewResult
	}
	assertTask := func(id string, want domain.AgentHarness, decision *domain.RoutePreviewResult) {
		t.Helper()
		d.awaitConversation(id, 30*time.Second, "routing fixture decided controller", func(s snapshot) bool {
			return s.Controller == "ready"
		})
		var persisted struct{ Session task }
		d.mustCall("GET", "/sessions/"+id, http.StatusOK, nil, &persisted)
		got := persisted.Session
		if got.Harness != want || !reflect.DeepEqual(got.RoutingDecision, decision) {
			t.Fatalf("session %s: harness %q and decision %+v; want %q and %+v", id, got.Harness, got.RoutingDecision, want, decision)
		}
		if want == domain.HarnessClaudeCode && got.Model != "fixture-model" {
			t.Fatalf("routed session %s: model %q, want fixture-model", id, got.Model)
		}
	}

	var out struct{ Session task }
	d.mustCall("POST", "/sessions", http.StatusCreated, map[string]any{"projectId": projectID, "mode": "chat"}, &out)
	assertTask(out.Session.ID, domain.HarnessCodex, nil)

	setMode("preview", "")
	var prep struct{ TaskPreparation string }
	d.mustCall("POST", projectPath+"/tasks/prepare", http.StatusAccepted, nil, &prep)
	if prep.TaskPreparation == "" {
		t.Fatal("task preparation was not reserved")
	}
	var delegated struct {
		WorkerID        string
		RoutingDecision *domain.RoutePreviewResult
	}
	d.mustCall("POST", "/orchestrators/delegate", http.StatusAccepted, map[string]any{
		"projectId": projectID, "mode": "chat", "taskPreparation": prep.TaskPreparation,
	}, &delegated)
	if !reflect.DeepEqual(delegated.RoutingDecision, &preview) {
		t.Fatalf("delegate response = %+v, want preview %+v", delegated.RoutingDecision, preview)
	}
	assertTask(delegated.WorkerID, domain.HarnessCodex, &preview)

	setMode("on", "")
	var orchestrator struct{ Session task }
	d.mustCall("POST", "/sessions", http.StatusCreated, map[string]any{
		"projectId": projectID, "kind": "orchestrator", "harness": "codex", "mode": "chat",
	}, &orchestrator)
	d.mustCall("POST", "/sessions", http.StatusCreated, map[string]any{
		"projectId": projectID, "parentSessionId": orchestrator.Session.ID, "suggestedCategory": "ambiguous", "mode": "chat",
	}, &out)
	fallback := preview
	fallback.CategoryReason = "unknown_suggestion"
	fallback.Applied = true
	assertTask(out.Session.ID, domain.HarnessClaudeCode, &fallback)
	db, err = sqlite.OpenPreMigrated(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	loads, err := db.CountLiveRoutedWorkersByAccount(t.Context(), domain.HarnessClaudeCode)
	closeErr := db.Close()
	if err != nil || closeErr != nil || loads["device-claude"] != 1 {
		t.Fatalf("routed worker account load = %v, read error = %v, close error = %v", loads, err, closeErr)
	}

	status, refusal := d.callExpectingError("POST", "/sessions", map[string]any{
		"projectId": projectID, "category": "fast", "mode": "chat",
	})
	if status != http.StatusConflict || refusal.Code != "ROUTING_MANUAL_CHOICE_REQUIRED" {
		t.Fatalf("explicit unconfigured Fast was not refused: %d %+v", status, refusal)
	}
	out.Session.RoutingDecision = nil
	d.mustCall("POST", "/sessions", http.StatusCreated, map[string]any{
		"projectId": projectID, "category": "fast", "harness": "codex", "mode": "chat",
	}, &out)
	if out.Session.RoutingDecision == nil || out.Session.RoutingDecision.Reason != "manual_override" || out.Session.RoutingDecision.Candidate != nil {
		t.Fatalf("manual task = %+v", out.Session)
	}
	assertTask(out.Session.ID, domain.HarnessCodex, out.Session.RoutingDecision)

	delegated.RoutingDecision = nil
	d.mustCall("POST", "/orchestrators/delegate", http.StatusAccepted, map[string]any{
		"projectId": projectID, "category": "fast", "mode": "chat", "effort": "",
	}, &delegated)
	if delegated.RoutingDecision == nil || delegated.RoutingDecision.Reason != "manual_override" {
		t.Fatalf("an explicit provider-default effort did not bypass the route: %+v", delegated)
	}
	assertTask(delegated.WorkerID, domain.HarnessCodex, delegated.RoutingDecision)

	setMode("on", "pipeline-fixture")
	d.mustCall("POST", "/sessions", http.StatusCreated, map[string]any{"projectId": projectID, "mode": "chat"}, &out)
	assertTask(out.Session.ID, domain.HarnessCodex, nil)

	if content, err := os.ReadFile(policyPath); err != nil || string(content) != policy {
		t.Fatalf("route evaluation or mode update changed policy: %q (%v)", content, err)
	}
}
