package hostupdate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestNormalizeVersion(t *testing.T) {
	for in, want := range map[string]string{"": "", "1.2.3": "1.2.3", "v0.3.3": "0.3.3", " 1.2.3-rc.1 ": "1.2.3-rc.1"} {
		if got, err := NormalizeVersion(in); err != nil || got != want {
			t.Errorf("NormalizeVersion(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"latest", "1.2", "1.2.3; rm -rf ~", "../1.2.3", "https://evil.example/ao.tar.gz", "1.2.3/../../x", "1.2.3 --force", "vv1.2.3"} {
		if _, err := NormalizeVersion(bad); !errors.Is(err, ErrInvalidVersion) {
			t.Errorf("NormalizeVersion(%q) err = %v, want ErrInvalidVersion", bad, err)
		}
	}
}

func TestChecksum(t *testing.T) {
	sum := sha256.Sum256([]byte("package"))
	hexSum := hex.EncodeToString(sum[:])
	for _, content := range []string{hexSum, strings.ToUpper(hexSum) + "  ao-host-linux-x64.tar.gz\n"} {
		got, err := parseChecksum([]byte(content))
		if err != nil || verifyChecksum(got, sum[:]) != nil {
			t.Errorf("parseChecksum(%q) = %x, %v", content, got, err)
		}
	}
	for _, content := range []string{"", "not-a-sum", hexSum[:63], "<html>Not Found</html>"} {
		if _, err := parseChecksum([]byte(content)); err == nil {
			t.Errorf("parseChecksum(%q) accepted", content)
		}
	}
	other := sha256.Sum256([]byte("tampered"))
	if err := verifyChecksum(sum[:], other[:]); !errors.Is(err, ErrChecksum) {
		t.Errorf("mismatch err = %v", err)
	}
}

// releaseServer serves fork releases the way GitHub does, from a map of path
// to body.
func releaseServer(t *testing.T, files map[string]string) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/releases/latest" {
			if latest, ok := files["latest"]; ok {
				w.Header().Set("Location", "https://github.example/releases/tag/"+latest)
				w.WriteHeader(http.StatusFound)
				return
			}
		}
		body, ok := files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	oldReleases, oldRaw, oldHTTP := forkReleasesURL, forkRawURL, allowPlainHTTP
	forkReleasesURL, forkRawURL, allowPlainHTTP = srv.URL+"/releases", srv.URL+"/raw", true
	t.Cleanup(func() { forkReleasesURL, forkRawURL, allowPlainHTTP = oldReleases, oldRaw, oldHTTP })
}

func releaseFiles(version, pkg, sum string) map[string]string {
	if sum == "" {
		digest := sha256.Sum256([]byte(pkg))
		sum = hex.EncodeToString(digest[:]) + "  " + forkHostAsset + "\n"
	}
	return map[string]string{
		"/releases/download/v" + version + "/" + forkHostAsset:             pkg,
		"/releases/download/v" + version + "/" + forkHostAsset + ".sha256": sum,
		"/raw/v" + version + "/scripts/setup-self-hosted.sh":               "#!/usr/bin/env bash\necho setup\n",
	}
}

func TestFetchRelease(t *testing.T) {
	ctx := context.Background()
	releaseServer(t, releaseFiles("0.3.3", "package bytes", ""))
	dir := t.TempDir()
	bundle, setup, err := fetchRelease(ctx, http.DefaultClient, "0.3.3", dir)
	if err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(bundle); string(data) != "package bytes" {
		t.Errorf("bundle = %q", data)
	}
	if data, _ := os.ReadFile(setup); !strings.Contains(string(data), "echo setup") {
		t.Errorf("setup = %q", data)
	}

	if _, _, err := fetchRelease(ctx, http.DefaultClient, "9.9.9", t.TempDir()); !errors.Is(err, ErrReleaseUnavailable) {
		t.Errorf("missing release err = %v", err)
	}
}

func TestFetchReleaseRefusesBadPackages(t *testing.T) {
	ctx := context.Background()
	wrong := sha256.Sum256([]byte("something else"))
	cases := map[string]map[string]string{
		"mismatched":  releaseFiles("1.0.0", "tampered package", hex.EncodeToString(wrong[:])),
		"garbage sum": releaseFiles("1.0.0", "package", "<html>Not Found</html>"),
	}
	unsigned := releaseFiles("1.0.0", "package", "")
	delete(unsigned, "/releases/download/v1.0.0/"+forkHostAsset+".sha256")
	cases["unsigned"] = unsigned
	for name, files := range cases {
		t.Run(name, func(t *testing.T) {
			releaseServer(t, files)
			dir := t.TempDir()
			_, _, err := fetchRelease(ctx, http.DefaultClient, "1.0.0", dir)
			if err == nil {
				t.Fatal("accepted")
			}
			if name == "unsigned" && !errors.Is(err, ErrReleaseUnavailable) || name != "unsigned" && !errors.Is(err, ErrChecksum) {
				t.Errorf("err = %v", err)
			}
			if _, statErr := os.Stat(filepath.Join(dir, forkHostAsset)); !os.IsNotExist(statErr) {
				t.Errorf("a refused package was left behind: %v", statErr)
			}
		})
	}
}

func TestDownloadRefusesPlainHTTP(t *testing.T) {
	if _, err := download(context.Background(), http.DefaultClient, "http://example.invalid/ao.tar.gz", 10, nil); err == nil || !strings.Contains(err.Error(), "non-https") {
		t.Fatalf("err = %v", err)
	}
	u := &Updater{}
	req := httptest.NewRequest(http.MethodGet, "http://mirror.example/x", nil)
	if err := u.client().CheckRedirect(req, nil); err == nil {
		t.Fatal("a redirect to http was followed")
	}
}

// forkSystemd fakes systemctl, journalctl and systemd-run for a fork update.
type forkSystemd struct {
	mu       sync.Mutex
	state    string
	killMode string
	calls    [][]string
}

func (f *forkSystemd) run(_ context.Context, name string, args ...string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, append([]string{name}, args...))
	if name == "systemctl" && len(args) > 2 && args[1] == "show" {
		switch args[2] {
		case "--property=KillMode":
			return []byte(f.killMode + "\n"), nil
		case "--property=InvocationID":
			return []byte("inv\n"), nil
		default:
			return []byte(f.state + "\n"), nil
		}
	}
	if name == "journalctl" {
		return []byte("==> Checksum OK\nUpdated Orchestrator host to 0.3.3\n"), nil
	}
	return nil, nil
}

func (f *forkSystemd) systemdRun() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, call := range f.calls {
		if call[0] == "systemd-run" {
			return call
		}
	}
	return nil
}

func forkUpdater(t *testing.T, f *forkSystemd, sessions []string) *Updater {
	u := &Updater{version: "0.3.2", kind: kindSystemd, root: t.TempDir(), run: f.run, getenv: func(string) string { return "" }, http: http.DefaultClient}
	u.SetLiveSessions(func(context.Context) ([]string, error) { return sessions, nil })
	return u
}

func waitPrepared(t *testing.T, u *Updater) Status {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		u.forkMu.Lock()
		preparing := u.preparing
		u.forkMu.Unlock()
		if !preparing {
			return u.Status(context.Background())
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the update is still preparing")
	return Status{}
}

func TestStartReleaseRefusals(t *testing.T) {
	ctx := context.Background()
	if err := (&Updater{}).StartRelease(ctx, "0.3.3", false); !errors.Is(err, ErrUnsupported) {
		t.Errorf("unsupported host err = %v", err)
	}
	if err := (&Updater{kind: kindLaunchd}).StartRelease(ctx, "0.3.3", false); !errors.Is(err, ErrUnsupported) {
		t.Errorf("launchd host err = %v", err)
	}
	f := &forkSystemd{killMode: "process"}
	if err := forkUpdater(t, f, nil).StartRelease(ctx, "https://evil.example/pkg", false); !errors.Is(err, ErrInvalidVersion) {
		t.Errorf("url version err = %v", err)
	}
	if err := forkUpdater(t, &forkSystemd{state: "active", killMode: "process"}, nil).StartRelease(ctx, "0.3.3", false); !errors.Is(err, ErrInProgress) {
		t.Errorf("running update err = %v", err)
	}
	current := forkUpdater(t, f, nil)
	current.version = "0.3.3"
	if err := current.StartRelease(ctx, "v0.3.3", false); !errors.Is(err, ErrCurrent) {
		t.Errorf("current release err = %v", err)
	}

	killing := &forkSystemd{killMode: "control-group"}
	err := forkUpdater(t, killing, []string{"vm-ao-1", "vm-ao-2"}).StartRelease(ctx, "0.3.3", false)
	var refused *SessionsError
	if !errors.As(err, &refused) || !slices.Equal(refused.Sessions, []string{"vm-ao-1", "vm-ao-2"}) {
		t.Fatalf("session-stopping update err = %v", err)
	}
	if killing.systemdRun() != nil {
		t.Error("a refused update started the unit")
	}
	// No live sessions: nothing to stop, so it goes ahead.
	releaseServer(t, releaseFiles("0.3.3", "pkg", ""))
	idle := &forkSystemd{killMode: "control-group"}
	u := forkUpdater(t, idle, nil)
	if err := u.StartRelease(ctx, "0.3.3", false); err != nil {
		t.Fatalf("idle host err = %v", err)
	}
	waitPrepared(t, u)
}

func TestStartReleaseForce(t *testing.T) {
	releaseServer(t, releaseFiles("0.3.3", "pkg", ""))
	f := &forkSystemd{killMode: "control-group"}
	u := forkUpdater(t, f, []string{"vm-ao-1"})
	u.version = "0.3.3"
	if err := u.StartRelease(context.Background(), "0.3.3", true); err != nil {
		t.Fatalf("forced reinstall err = %v", err)
	}
	if status := waitPrepared(t, u); status.Error != "" {
		t.Fatalf("status = %+v", status)
	}
}

// TestStartReleaseRefusesReleasesBeforeTheFloor: a release without
// workerHostUpdate:1 is never installed, even forced, named or as the
// newest release: its update route would install upstream's release.
func TestStartReleaseRefusesReleasesBeforeTheFloor(t *testing.T) {
	ctx := context.Background()
	files := releaseFiles("0.3.2", "pkg", "")
	files["latest"] = "v0.3.2"
	releaseServer(t, files)
	for _, c := range []struct {
		version string
		force   bool
	}{{"0.3.2", false}, {"v0.3.2", true}, {"0.2.8", true}, {"0.3.3-rc.1", true}, {"", true}} {
		f := &forkSystemd{killMode: "process"}
		u := forkUpdater(t, f, nil)
		u.version = "0.3.3"
		if err := u.StartRelease(ctx, c.version, c.force); !errors.Is(err, ErrBelowFloor) {
			t.Errorf("StartRelease(%q, force=%v) err = %v", c.version, c.force, err)
		}
		if _, err := os.Stat(filepath.Join(u.root, updatesDir)); !os.IsNotExist(err) || f.systemdRun() != nil {
			t.Errorf("StartRelease(%q) downloaded or started something", c.version)
		}
	}
	for _, c := range []struct {
		a, b string
		want int
	}{
		{"0.3.2", "0.3.3", -1}, {"0.3.10", "0.3.9", 1}, {"1.0.0", "1.0.0", 0}, {"0.4.0", "0.3.99", 1}, {"0.3.3-rc.1", "0.3.3", -1},
	} {
		if got := CompareVersions(c.a, c.b); got != c.want {
			t.Errorf("CompareVersions(%q, %q) = %d, want %d", c.a, c.b, got, c.want)
		}
	}
}

// TestUpdateRemovesItsDownloads: the unit drops the package and script once
// the install succeeds, and a host back idle on the target release drops
// what an earlier release's unit left behind. The target file stays.
func TestUpdateRemovesItsDownloads(t *testing.T) {
	if !strings.Contains(forkServiceRun, "--upgrade\nrm -f -- \"$2\" \"$1\"") {
		t.Errorf("the update unit does not remove its downloads after installing:\n%s", forkServiceRun)
	}
	// Run the unit's script with a stand-in setup script: removed on
	// success, kept on failure.
	for name, setupExit := range map[string]string{"success": "0", "failure": "3"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			setup, bundle := filepath.Join(dir, "setup-self-hosted.sh"), filepath.Join(dir, forkHostAsset)
			if err := os.WriteFile(setup, []byte("exit "+setupExit+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(bundle, []byte("pkg"), 0o600); err != nil {
				t.Fatal(err)
			}
			_ = exec.Command("bash", "-c", forkServiceRun, "ao-host-update", setup, bundle).Run()
			_, err := os.Stat(bundle)
			if removed := os.IsNotExist(err); removed != (setupExit == "0") {
				t.Errorf("bundle removed = %v after a %s", removed, name)
			}
		})
	}

	u := forkUpdater(t, &forkSystemd{state: "inactive"}, nil)
	dir := filepath.Join(u.root, updatesDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(target string) {
		for name, data := range map[string]string{targetFile: target + "\n", forkHostAsset: "pkg", "setup-self-hosted.sh": "exit 0\n"} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	// A failed update to another release keeps its files for inspection.
	write("0.4.0")
	if status := u.Status(context.Background()); status.Target != "0.4.0" {
		t.Fatalf("status = %+v", status)
	}
	if _, err := os.Stat(filepath.Join(dir, forkHostAsset)); err != nil {
		t.Errorf("the package of an update that did not install was removed: %v", err)
	}
	write("0.3.2")
	if status := u.Status(context.Background()); status.Target != "0.3.2" {
		t.Fatalf("status = %+v", status)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 || entries[0].Name() != targetFile {
		t.Errorf("updates dir after a finished update = %v", entries)
	}
}

func TestStartReleaseRunsDetachedUnit(t *testing.T) {
	releaseServer(t, releaseFiles("0.3.3", "pkg", ""))
	f := &forkSystemd{killMode: "process"}
	u := forkUpdater(t, f, []string{"vm-ao-1"})
	u.getenv = func(name string) string { return map[string]string{"HOME": "/home/u", "PATH": "/usr/bin"}[name] }
	if err := u.StartRelease(context.Background(), "v0.3.3", false); err != nil {
		t.Fatal(err)
	}
	status := waitPrepared(t, u)
	if status.Target != "0.3.3" || status.Error != "" {
		t.Fatalf("status = %+v", status)
	}
	run := f.systemdRun()
	dir := filepath.Join(u.root, updatesDir)
	for _, want := range []string{"--user", "--unit=" + updateUnit, "--property=RuntimeMaxSec=30min", "--setenv=PATH=/usr/bin", forkServiceRun,
		filepath.Join(dir, "setup-self-hosted.sh"), filepath.Join(dir, forkHostAsset)} {
		if !slices.Contains(run, want) {
			t.Errorf("systemd-run args missing %q: %v", want, run)
		}
	}
	if slices.Contains(run, installerURL) {
		t.Errorf("the fork update ran upstream's installer: %v", run)
	}
	if data, _ := os.ReadFile(filepath.Join(dir, targetFile)); strings.TrimSpace(string(data)) != "0.3.3" {
		t.Errorf("target file = %q", data)
	}
}

func TestStartReleaseReportsChecksumFailure(t *testing.T) {
	wrong := sha256.Sum256([]byte("other"))
	releaseServer(t, releaseFiles("0.3.3", "pkg", hex.EncodeToString(wrong[:])))
	f := &forkSystemd{killMode: "process"}
	u := forkUpdater(t, f, nil)
	if err := u.StartRelease(context.Background(), "0.3.3", false); err != nil {
		t.Fatal(err)
	}
	status := waitPrepared(t, u)
	if status.State != StateFailed || !strings.Contains(status.Error, "SHA-256") {
		t.Fatalf("status = %+v", status)
	}
	if f.systemdRun() != nil {
		t.Error("a mismatched package was installed")
	}
}

func TestStartReleaseLatest(t *testing.T) {
	files := releaseFiles("0.4.0", "pkg", "")
	files["latest"] = "v0.4.0"
	releaseServer(t, files)
	u := forkUpdater(t, &forkSystemd{killMode: "process"}, nil)
	if err := u.StartRelease(context.Background(), "", false); err != nil {
		t.Fatal(err)
	}
	if status := waitPrepared(t, u); status.Target != "0.4.0" {
		t.Fatalf("status = %+v", status)
	}
}

func TestStatusLogTail(t *testing.T) {
	f := &forkSystemd{state: "failed", killMode: "process"}
	status := forkUpdater(t, f, nil).Status(context.Background())
	if status.State != StateFailed || len(status.LogTail) != 2 || status.LogTail[1] != "Updated Orchestrator host to 0.3.3" {
		t.Fatalf("status = %+v", status)
	}
	idle := forkUpdater(t, &forkSystemd{state: "inactive"}, nil).Status(context.Background())
	if idle.State != StateIdle || idle.LogTail != nil {
		t.Fatalf("idle status = %+v", idle)
	}
}

func TestReleasePublished(t *testing.T) {
	releaseServer(t, releaseFiles("0.3.4", "package", ""))
	ctx := context.Background()
	if ok, err := ReleasePublished(ctx, "0.3.4"); err != nil || !ok {
		t.Fatalf("published release: %v, %v", ok, err)
	}
	// An unstamped build reports upstream's version, which the fork never released.
	if ok, err := ReleasePublished(ctx, "0.15.3"); err != nil || ok {
		t.Fatalf("unpublished release: %v, %v", ok, err)
	}
	if ok, err := ReleasePublished(ctx, "not a version"); err != nil || ok {
		t.Fatalf("invalid version: %v, %v", ok, err)
	}
}

func TestReleasePublishedGivesUpOnAStalledServer(t *testing.T) {
	stop := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-stop }))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(stop) })
	oldReleases, oldHTTP, oldTimeout := forkReleasesURL, allowPlainHTTP, releaseCheckTimeout
	forkReleasesURL, allowPlainHTTP, releaseCheckTimeout = srv.URL+"/releases", true, 50*time.Millisecond
	t.Cleanup(func() { forkReleasesURL, allowPlainHTTP, releaseCheckTimeout = oldReleases, oldHTTP, oldTimeout })
	done := make(chan error, 1)
	go func() {
		_, err := ReleasePublished(context.Background(), "0.3.4")
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("a server that never answers counted as an answer")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the release check never gave up on a stalled server")
	}
}
