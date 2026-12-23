package session

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// Only a link Windows refused for want of Developer Mode names that setting;
// any other unshared folder gets a message that holds on every platform.
func TestMapSessionErrorNamesDeveloperModeOnlyWhenWindowsNeedsIt(t *testing.T) {
	var apiErr *apierr.Error

	devMode := fmt.Errorf("%w: link projects: %w: %w", ports.ErrAgentAccountUnshared, ports.ErrAgentAccountNeedsDeveloperMode, errors.New("privilege not held"))
	if !errors.As(mapSessionError(devMode), &apiErr) {
		t.Fatalf("mapSessionError(developer mode) is not an API error")
	}
	if apiErr.Code != "AGENT_ACCOUNT_UNSHARED" || !strings.Contains(apiErr.Message, "Windows Developer Mode") || apiErr.Details["windowsDeveloperMode"] != true {
		t.Fatalf("developer mode error = %+v", apiErr)
	}

	other := fmt.Errorf("%w: link projects: permission denied", ports.ErrAgentAccountUnshared)
	if !errors.As(mapSessionError(other), &apiErr) {
		t.Fatalf("mapSessionError(unshared) is not an API error")
	}
	if apiErr.Code != "AGENT_ACCOUNT_UNSHARED" || strings.Contains(apiErr.Message, "Developer Mode") || apiErr.Details["windowsDeveloperMode"] != nil {
		t.Fatalf("unshared error = %+v", apiErr)
	}
}

// A spawn refused for a workflow step reaches the caller with the step, the
// agents and the mode to set, for the app to word.
func TestMapSessionErrorKeepsAStepRefusalsDetails(t *testing.T) {
	refusal := &ports.AttachedApprovalRefusal{Kind: "step", Name: "test", Agent: "Codex", OwnerAgent: "Claude Code",
		OwnerMode: ports.PermissionModeDefault, Needed: ports.PermissionModeAcceptEdits}
	var apiErr *apierr.Error
	if !errors.As(mapSessionError(fmt.Errorf("spawn: workflow %q: %w", "build-test", refusal)), &apiErr) {
		t.Fatal("not an API error")
	}
	if apiErr.Code != "PIPELINE_STAGE_APPROVAL_MODE" || apiErr.Message != refusal.Error() ||
		apiErr.Details["name"] != "test" || apiErr.Details["ownerMode"] != "default" || apiErr.Details["neededMode"] != "accept-edits" {
		t.Fatalf("mapped = %+v", apiErr)
	}
}

func TestMapSessionErrorSaysToTryAgainWhenAnAgentsModesCannotBeRead(t *testing.T) {
	err := mapSessionError(fmt.Errorf("spawn: workflow %q: %w", "build-test", &ports.ApprovalModesUnreadable{Agent: "Codex", Err: errors.New("driver busy")}))
	var api *apierr.Error
	if !errors.As(err, &api) || api.Code != "APPROVAL_MODES_UNREADABLE" || api.Kind != apierr.KindUnavailable ||
		api.Message != "Orchestrator could not check which approval modes Codex supports. Try again." {
		t.Fatalf("mapped = %#v", err)
	}
}
