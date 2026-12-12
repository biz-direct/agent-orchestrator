package controllers_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/config"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/hostupdate"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/controllers"
	projectsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/project"
)

type fakeHostUpdater struct {
	status   hostupdate.Status
	startErr error
	started  bool
	version  string
	force    bool
	checked  bool
	next     string
	checkErr error
}

func (f *fakeHostUpdater) Status(context.Context) hostupdate.Status { return f.status }
func (f *fakeHostUpdater) Check(context.Context) (string, error) {
	f.checked = true
	return f.next, f.checkErr
}
func (f *fakeHostUpdater) StartRelease(_ context.Context, version string, force bool) error {
	f.started, f.version, f.force = true, version, force
	if f.startErr == nil {
		f.status.State = hostupdate.StateUpdating
	}
	return f.startErr
}

func hostUpdateServer(t *testing.T, updater *fakeHostUpdater) *httptest.Server {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := httptest.NewServer(httpd.NewRouterWithControl(config.Config{}, log, nil, httpd.APIDeps{HostUpdate: updater}, httpd.ControlDeps{}))
	t.Cleanup(srv.Close)
	return srv
}

func TestRemoteHostUpdateStatusAndStart(t *testing.T) {
	updater := &fakeHostUpdater{status: hostupdate.Status{Version: "0.15.0", Supported: true, Method: hostupdate.MethodApp, State: hostupdate.StateIdle}}
	srv := hostUpdateServer(t, updater)

	res, err := http.Get(srv.URL + "/api/v1/remote-host/update")
	if err != nil {
		t.Fatal(err)
	}
	var body struct {
		Version   string `json:"version"`
		Supported bool   `json:"supported"`
		Method    string `json:"method"`
		State     string `json:"state"`
	}
	if err := json.NewDecoder(res.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK || body.Version != "0.15.0" || !body.Supported || body.Method != "app" || body.State != "idle" {
		t.Fatalf("GET = %d %+v", res.StatusCode, body)
	}

	res, err = http.Post(srv.URL+"/api/v1/remote-host/update", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.NewDecoder(res.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusAccepted || !updater.started || body.State != "updating" {
		t.Fatalf("POST = %d %+v", res.StatusCode, body)
	}
}

func TestRemoteHostUpdateCheckAndConfirmedVersion(t *testing.T) {
	updater := &fakeHostUpdater{status: hostupdate.Status{Version: "0.15.0", Supported: true, Method: hostupdate.MethodApp, State: hostupdate.StateIdle}, next: "0.16.0"}
	srv := hostUpdateServer(t, updater)

	res, err := http.Post(srv.URL+"/api/v1/remote-host/update/check", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	var checked struct {
		Version string `json:"version"`
	}
	_ = json.NewDecoder(res.Body).Decode(&checked)
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK || checked.Version != "0.16.0" || updater.started {
		t.Fatalf("check = %d %+v, started %v", res.StatusCode, checked, updater.started)
	}

	res, err = http.Post(srv.URL+"/api/v1/remote-host/update", "application/json", strings.NewReader(`{"version":"0.16.0"}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusAccepted || updater.version != "0.16.0" {
		t.Fatalf("start = %d, version %q", res.StatusCode, updater.version)
	}

	res, err = http.Post(srv.URL+"/api/v1/remote-host/update", "application/json", strings.NewReader(`{"version":`))
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("bad body = %d", res.StatusCode)
	}

	for checkErr, want := range map[error]string{
		errors.New("the app found no newer version"): "HOST_UPDATE_CHECK_FAILED",
		hostupdate.ErrNoCheck:                        "HOST_UPDATE_NO_CHECK",
		hostupdate.ErrInProgress:                     "HOST_UPDATE_IN_PROGRESS",
	} {
		updater.checkErr = checkErr
		res, err = http.Post(srv.URL+"/api/v1/remote-host/update/check", "", nil)
		if err != nil {
			t.Fatal(err)
		}
		var refused struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		}
		_ = json.NewDecoder(res.Body).Decode(&refused)
		_ = res.Body.Close()
		if res.StatusCode != http.StatusConflict || refused.Code != want || refused.Message != checkErr.Error() {
			t.Errorf("%v: got %d %+v, want 409 %s", checkErr, res.StatusCode, refused, want)
		}
	}
}

func TestRemoteHostUpdateRefusals(t *testing.T) {
	for err, code := range map[error]string{hostupdate.ErrUnsupported: "HOST_UPDATE_UNSUPPORTED", hostupdate.ErrInProgress: "HOST_UPDATE_IN_PROGRESS"} {
		srv := hostUpdateServer(t, &fakeHostUpdater{startErr: err})
		res, reqErr := http.Post(srv.URL+"/api/v1/remote-host/update", "", nil)
		if reqErr != nil {
			t.Fatal(reqErr)
		}
		var body struct {
			Code string `json:"code"`
		}
		_ = json.NewDecoder(res.Body).Decode(&body)
		_ = res.Body.Close()
		if res.StatusCode != http.StatusConflict || body.Code != code {
			t.Errorf("%v: got %d %q, want 409 %s", err, res.StatusCode, body.Code, code)
		}
	}
}

func TestRemoteHostUpdateRefusesABrowserOrigin(t *testing.T) {
	updater := &fakeHostUpdater{status: hostupdate.Status{Supported: true, State: hostupdate.StateIdle}}
	srv := hostUpdateServer(t, updater)
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/remote-host/update", nil)
	req.Header.Set("Origin", "https://attacker.example")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusForbidden || updater.started {
		t.Fatalf("cross-origin POST = %d, started %v", res.StatusCode, updater.started)
	}
	req, _ = http.NewRequest(http.MethodPost, srv.URL+"/api/v1/remote-host/update/check", nil)
	req.Header.Set("Origin", "https://attacker.example")
	res, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusForbidden || updater.checked {
		t.Fatalf("cross-origin check = %d, checked %v", res.StatusCode, updater.checked)
	}
}

// FORK: a self-hosted host installs a named fork release, forced when asked,
// and says why it refuses.
func TestRemoteHostUpdateForkRelease(t *testing.T) {
	updater := &fakeHostUpdater{status: hostupdate.Status{Version: "0.3.2", Supported: true, Method: hostupdate.MethodService, State: hostupdate.StateIdle, Target: "0.3.3", LogTail: []string{"==> Checksum OK"}}}
	srv := hostUpdateServer(t, updater)
	res, err := http.Post(srv.URL+"/api/v1/remote-host/update", "application/json", strings.NewReader(`{"version":"0.3.3","force":true}`))
	if err != nil {
		t.Fatal(err)
	}
	var body struct {
		Target  string   `json:"target"`
		LogTail []string `json:"logTail"`
	}
	_ = json.NewDecoder(res.Body).Decode(&body)
	_ = res.Body.Close()
	if res.StatusCode != http.StatusAccepted || updater.version != "0.3.3" || !updater.force || body.Target != "0.3.3" || len(body.LogTail) != 1 {
		t.Fatalf("start = %d %+v, updater %+v", res.StatusCode, body, updater)
	}

	for startErr, want := range map[error]struct {
		status int
		code   string
	}{
		hostupdate.ErrInvalidVersion:     {http.StatusBadRequest, "HOST_UPDATE_VERSION_INVALID"},
		hostupdate.ErrCurrent:            {http.StatusConflict, "HOST_UPDATE_CURRENT"},
		hostupdate.ErrReleaseUnavailable: {http.StatusConflict, "HOST_UPDATE_RELEASE_UNAVAILABLE"},
		hostupdate.ErrBelowFloor:         {http.StatusConflict, "HOST_UPDATE_RELEASE_TOO_OLD"},
		&hostupdate.SessionsError{Sessions: []string{"vm-ao-1", "vm-ao-2"}}: {http.StatusConflict, "HOST_UPDATE_WOULD_STOP_SESSIONS"},
	} {
		srv := hostUpdateServer(t, &fakeHostUpdater{startErr: startErr})
		res, err := http.Post(srv.URL+"/api/v1/remote-host/update", "application/json", strings.NewReader(`{"version":"0.3.3"}`))
		if err != nil {
			t.Fatal(err)
		}
		var refused struct {
			Code    string `json:"code"`
			Details struct {
				Sessions []string `json:"sessions"`
			} `json:"details"`
		}
		_ = json.NewDecoder(res.Body).Decode(&refused)
		_ = res.Body.Close()
		if res.StatusCode != want.status || refused.Code != want.code {
			t.Errorf("%v: got %d %q, want %d %s", startErr, res.StatusCode, refused.Code, want.status, want.code)
		}
		if want.code == "HOST_UPDATE_WOULD_STOP_SESSIONS" && len(refused.Details.Sessions) != 2 {
			t.Errorf("sessions not listed: %+v", refused)
		}
	}
}

type fakeHostClones struct {
	removed  []string
	branches map[string][]string
}

func (f *fakeHostClones) RemoveClone(_ context.Context, in projectsvc.RemoveCloneInput) (projectsvc.RemoveCloneResult, error) {
	f.removed = append(f.removed, string(in.ProjectID)+" "+in.Folder)
	f.branches = in.BranchSessions
	return projectsvc.RemoveCloneResult{ProjectID: in.ProjectID, Unregistered: true, RemovedFolder: true}, nil
}

func TestRemoteHostProjectRemovalRefusesLiveSessionsAndBrowsers(t *testing.T) {
	clones := &fakeHostClones{}
	sessions := map[domain.ProjectID][]controllers.HostProjectSession{
		"vm-app":   {{ID: "vm-app-3", Branch: "ao/vm-app-3", Live: true}},
		"vm-other": {{ID: "vm-other-1", Branch: "ao/vm-other-1"}, {ID: "vm-other-2", Branch: "ao/vm-other-1"}},
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := httptest.NewServer(httpd.NewRouterWithControl(config.Config{}, log, nil, httpd.APIDeps{
		HostClones: clones,
		HostCloneLive: func(_ context.Context, id domain.ProjectID) ([]controllers.HostProjectSession, error) {
			return sessions[id], nil
		},
	}, httpd.ControlDeps{}))
	t.Cleanup(srv.Close)
	remove := func(id, origin string) (int, string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodDelete, srv.URL+"/api/v1/remote-host/projects/"+id, nil)
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		body, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(body)
	}

	if status, body := remove("vm-app", ""); status != http.StatusConflict || !strings.Contains(body, "HOST_PROJECT_HAS_LIVE_SESSIONS") || !strings.Contains(body, "vm-app-3") {
		t.Fatalf("live sessions must refuse: %d %s", status, body)
	}
	if status, _ := remove("vm-other", "https://attacker.example"); status != http.StatusForbidden {
		t.Fatalf("a browser origin must be refused: %d", status)
	}
	if len(clones.removed) != 0 {
		t.Fatalf("nothing removed yet: %q", clones.removed)
	}
	if status, body := remove("vm-other", ""); status != http.StatusOK || !strings.Contains(body, `"removedFolder":true`) {
		t.Fatalf("removal = %d %s", status, body)
	}
	if want := []string{"vm-other ~/ao-projects/vm-other"}; strings.Join(clones.removed, ",") != want[0] {
		t.Fatalf("removed %q, want %q", clones.removed, want)
	}
	if got := strings.Join(clones.branches["ao/vm-other-1"], ","); got != "vm-other-1,vm-other-2" {
		t.Fatalf("ended sessions are passed by branch: %q", got)
	}
}
