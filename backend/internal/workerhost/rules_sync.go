package workerhost

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
)

// WorkerRules reads this computer's global worker rules.
type WorkerRules interface {
	GlobalWorkerRules(ctx context.Context) (string, error)
}

// syncedProjectFields are the project config keys that decide how a worker
// behaves. They are copied from this computer to the host before each remote
// spawn or revival. Everything else in the host's config (env, scripts,
// symlinks, pipelines, tracker intake, reviewers, the session prefix) stays
// the host's own: it can hold secrets or run commands on the host.
var syncedProjectFields = []string{
	"agentConfig",
	"worker",
	"agentRules",
	"agentRulesFile",
	"skipGlobalWorkerRules",
	"workersRequestReview",
	"terminateOnPrMerge",
	"autoInjectCI",
	"autoInjectReview",
	"attribution",
}

// syncWorkerRules brings the host's global worker rules and the host
// project's worker settings in line with this computer's, so the next worker
// there follows this computer's rules. Values set on the host are
// overwritten. Any failure refuses the start: no worker runs on stale rules.
func (s *Service) syncWorkerRules(ctx context.Context, c *client, hostName, localProjectID, remoteProjectID string) error {
	local, err := s.projects.WorkerHostProject(ctx, localProjectID)
	if err != nil {
		return err
	}
	rules := ""
	if s.workerRules != nil {
		if rules, err = s.workerRules.GlobalWorkerRules(ctx); err != nil {
			return err
		}
	}
	if err := c.do(ctx, http.MethodPatch, "/api/v1/settings/global-worker-rules", nil, map[string]string{"globalWorkerRules": rules}, nil); err != nil {
		return rulesSyncFailure(hostName, "its global worker rules", err)
	}
	if err := s.syncProjectConfig(ctx, c, remoteProjectID, local.Config); err != nil {
		if settingsTooNew(err) {
			return settingsNeedUpdateError(hostName, s.version)
		}
		return rulesSyncFailure(hostName, "the project's settings", err)
	}
	return nil
}

// settingsTooNew reports a host that refused the synced settings as a body it
// cannot decode: it reads project config strictly, so a setting this computer
// knows and the host's release does not is refused as INVALID_JSON.
func settingsTooNew(err error) bool {
	var remote *RemoteError
	return errors.As(err, &remote) && remote.Status == http.StatusBadRequest && remote.Code == "INVALID_JSON"
}

// settingsNeedUpdateError refuses a worker on a host whose release does not
// know every worker setting this computer sends; updating the host fixes it.
func settingsNeedUpdateError(hostName, controllerVersion string) error {
	command := UpdateCommand(controllerVersion)
	return apierr.Conflict("WORKER_HOST_NEEDS_UPDATE",
		fmt.Sprintf("Server %s needs an update before it can take new workers. Its release does not know some of the project settings this computer sends. On the server, run: %s",
			hostName, command),
		map[string]any{"host": hostName, "updateCommand": command})
}

func (s *Service) syncProjectConfig(ctx context.Context, c *client, remoteProjectID string, localConfig domain.ProjectConfig) error {
	path := "/api/v1/projects/" + url.PathEscape(remoteProjectID)
	var current struct {
		Status  string `json:"status"`
		Project struct {
			ID     string                     `json:"id"`
			Config map[string]json.RawMessage `json:"config"`
		} `json:"project"`
	}
	if err := c.do(ctx, http.MethodGet, path, nil, nil, &current); err != nil {
		return err
	}
	if current.Project.ID != remoteProjectID || current.Status != "ok" {
		return &RemoteError{Status: http.StatusConflict, Message: "the server cannot read its project " + remoteProjectID + " right now"}
	}
	raw, err := json.Marshal(localConfig)
	if err != nil {
		return err
	}
	var wanted map[string]json.RawMessage
	if err := json.Unmarshal(raw, &wanted); err != nil {
		return err
	}
	config := current.Project.Config
	if config == nil {
		config = map[string]json.RawMessage{}
	}
	before, err := canonicalJSON(config)
	if err != nil {
		return err
	}
	for _, key := range syncedProjectFields {
		if value, ok := wanted[key]; ok {
			config[key] = value
		} else {
			delete(config, key)
		}
	}
	after, err := canonicalJSON(config)
	if err != nil {
		return err
	}
	if bytes.Equal(before, after) {
		return nil
	}
	return c.do(ctx, http.MethodPut, path+"/config", nil, map[string]any{"config": json.RawMessage(after)}, nil)
}

// canonicalJSON encodes a value with every object's keys in order, so two
// configs that differ only in key order compare equal.
func canonicalJSON(value any) ([]byte, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	var decoded any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return nil, err
	}
	return json.Marshal(decoded)
}

func rulesSyncFailure(hostName, what string, err error) error {
	message := "Server " + hostName + " did not accept " + what + " from this computer, so no worker was started there"
	details := map[string]any{"host": hostName}
	var remote *RemoteError
	if !errors.As(err, &remote) {
		return apierr.Unavailable("WORKER_HOST_RULES_SYNC_FAILED", message+": "+err.Error())
	}
	detail := remote.Message
	if detail == "" {
		detail = http.StatusText(remote.Status)
	}
	if remote.Code != "" {
		details["remoteCode"] = remote.Code
	}
	if remote.Status == http.StatusUnauthorized {
		return apierr.Unavailable("WORKER_HOST_CREDENTIAL_REJECTED", "The server no longer accepts this computer's credential; pair it again")
	}
	if remote.Status >= http.StatusInternalServerError {
		return apierr.Unavailable("WORKER_HOST_RULES_SYNC_FAILED", message+": "+detail)
	}
	return apierr.Conflict("WORKER_HOST_RULES_SYNC_FAILED", message+": "+detail, details)
}
