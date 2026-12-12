package hostupdate

// FORK ONLY: a worker host (a "server") updates itself to a named release of
// biz-direct/agent-orchestrator, the same verified path as
// scripts/install-worker-host.sh. Upstream's service update installs the
// newest upstream release with upstream's setup script, which would replace
// this fork on the host; see FORK_DECISIONS.md.

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

// Where releases come from. They are variables only so tests can point them
// at a local server; no request can change them.
var (
	forkReleasesURL = "https://github.com/biz-direct/agent-orchestrator/releases"
	forkRawURL      = "https://raw.githubusercontent.com/biz-direct/agent-orchestrator"
	// allowPlainHTTP lets tests serve releases over http://; production
	// downloads and their redirects must stay on https.
	allowPlainHTTP = false
)

const (
	// forkHostAsset is the worker host package each fork release carries,
	// with forkHostAsset+".sha256" next to it.
	forkHostAsset = "ao-host-linux-x64.tar.gz"
	// UpdateCapability is announced by GET /api/v1/identity
	// (workerHostUpdate): this host updates itself to a named fork release on
	// POST /api/v1/remote-host/update. A host without it must not be sent
	// that request: its update installs upstream's newest release instead.
	UpdateCapability = 1
	// MinUpdateRelease is the oldest release ever installed: older ones' update route installs upstream.
	MinUpdateRelease = "0.3.3"

	maxAssetBytes    = 1 << 30
	maxChecksumBytes = 4 << 10
	maxScriptBytes   = 1 << 20
	prepareLimit     = 15 * time.Minute
	logTailLines     = 20
	updatesDir       = "updates"
	targetFile       = "target"
	// forkServiceRun is the transient unit's script: install the verified
	// package with the release's own setup script. It runs outside the
	// daemon's service, so it survives the restart it causes.
	// After a successful install only the target file stays in updatesDir.
	forkServiceRun = `set -euo pipefail
umask 077
bash "$1" --bundle "$2" --upgrade
rm -f -- "$2" "$1"`
)

var versionPattern = regexp.MustCompile(`^\d+\.\d+\.\d+(-[0-9A-Za-z.-]+)?$`)

// Refusals of a fork update, besides ErrUnsupported and ErrInProgress.
var (
	ErrInvalidVersion     = errors.New("the version must look like 1.2.3 or 1.2.3-rc.1")
	ErrReleaseUnavailable = errors.New("the release has no worker host package")
	ErrChecksum           = errors.New("the worker host package does not match its SHA-256")
	ErrCurrent            = errors.New("this host already runs that release")
	ErrBelowFloor         = errors.New("releases before " + MinUpdateRelease + " cannot update this host from the Mac again, so they are never installed this way, even when forced")
)

// SessionsError refuses an update whose service restart would stop the
// host's live sessions: the service does not use KillMode=process.
type SessionsError struct {
	Sessions []string
}

func (e *SessionsError) Error() string {
	return fmt.Sprintf("restarting this host's service would stop %d live session(s): %s; stop them first, or force the update", len(e.Sessions), strings.Join(e.Sessions, ", "))
}

// LiveSessions lists the ids of the host's live sessions.
type LiveSessions func(context.Context) ([]string, error)

// SetLiveSessions gives the updater the host's live sessions, which an update
// that would stop them is refused over.
func (u *Updater) SetLiveSessions(list LiveSessions) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.liveSessions = list
}

// NormalizeVersion returns version without a leading "v", or
// ErrInvalidVersion. An empty version stays empty.
func NormalizeVersion(version string) (string, error) {
	version = strings.TrimPrefix(strings.TrimSpace(version), "v")
	if version != "" && !versionPattern.MatchString(version) {
		return "", ErrInvalidVersion
	}
	return version, nil
}

// StartRelease begins a fork update of a self-hosted service to version (the
// newest fork release when empty) and returns once it is under way. force
// reinstalls the running release and restarts a service that would stop live
// sessions.
func (u *Updater) StartRelease(ctx context.Context, version string, force bool) error {
	switch u.kind {
	case "":
		return ErrUnsupported
	case kindApp:
		return u.startApp(version)
	case kindLaunchd:
		// Fork releases carry no macOS server package.
		return ErrUnsupported
	}
	version, err := NormalizeVersion(version)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.Status(ctx).State == StateUpdating {
		return ErrInProgress
	}
	if version == "" {
		if version, err = u.latestRelease(ctx); err != nil {
			return err
		}
	}
	if CompareVersions(version, MinUpdateRelease) < 0 {
		return errors.Errorf("%w (%s)", ErrBelowFloor, version)
	}
	if version == strings.TrimPrefix(u.version, "v") && !force {
		return errors.Errorf("%w (%s)", ErrCurrent, version)
	}
	if !force {
		if err := u.refuseSessionStop(ctx); err != nil {
			return err
		}
	}
	_, _ = u.run(ctx, "systemctl", "--user", "reset-failed", updateUnit)
	u.forkMu.Lock()
	u.preparing, u.prepErr, u.target = true, "", version
	u.forkMu.Unlock()
	go u.prepareAndRun(context.WithoutCancel(ctx), version)
	return nil
}

// refuseSessionStop refuses when the service would stop the host's live
// sessions on restart. setup-self-hosted.sh writes KillMode=process, which
// leaves them running for the next daemon to adopt.
func (u *Updater) refuseSessionStop(ctx context.Context) error {
	out, err := u.run(ctx, "systemctl", "--user", "show", "--property=KillMode", "--value", serviceUnit)
	if err == nil && strings.TrimSpace(string(out)) == "process" {
		return nil
	}
	if u.liveSessions == nil {
		return &SessionsError{}
	}
	sessions, err := u.liveSessions(ctx)
	if err != nil {
		return errors.Errorf("could not list this host's live sessions: %w", err)
	}
	if len(sessions) > 0 {
		return &SessionsError{Sessions: sessions}
	}
	return nil
}

// prepareAndRun downloads and verifies the release, then starts the
// transient unit that installs it.
func (u *Updater) prepareAndRun(parent context.Context, version string) {
	ctx, cancel := context.WithTimeout(parent, prepareLimit)
	defer cancel()
	err := u.prepare(ctx, version)
	u.forkMu.Lock()
	defer u.forkMu.Unlock()
	u.preparing = false
	if err != nil {
		u.prepErr = err.Error()
	}
}

func (u *Updater) prepare(ctx context.Context, version string) error {
	dir := filepath.Join(u.root, updatesDir)
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, targetFile), []byte(version+"\n"), 0o600); err != nil {
		return err
	}
	bundle, setup, err := fetchRelease(ctx, u.client(), version, dir)
	if err != nil {
		return err
	}
	_, err = u.run(ctx, "systemd-run", u.forkStartArgs(setup, bundle)...)
	return err
}

func (u *Updater) forkStartArgs(setup, bundle string) []string {
	env := u.installerEnv()
	args := make([]string, 0, 8+len(env))
	args = append(args, "--user", "--unit="+updateUnit, "--description=Orchestrator worker host update", "--property=RuntimeMaxSec=30min")
	for _, pair := range env {
		args = append(args, "--setenv="+pair)
	}
	return slices.Concat(args, []string{"/bin/bash", "-c", forkServiceRun, "ao-host-update", setup, bundle})
}

func (u *Updater) client() *http.Client {
	if u.http != nil {
		return u.http
	}
	return &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("too many redirects")
		}
		return checkScheme(req.URL)
	}}
}

func checkScheme(target *url.URL) error {
	if target.Scheme == "https" || (allowPlainHTTP && target.Scheme == "http") {
		return nil
	}
	return errors.Errorf("refusing a non-https download from %s", target.Redacted())
}

// releaseCheckTimeout bounds ReleasePublished, so a stalled connection
// cannot hold up its caller.
var releaseCheckTimeout = 15 * time.Second

// ReleasePublished reports whether the fork release version is published
// with its worker host package's checksum, the asset a server's update
// fetches first. An error, including a check that outlasts
// releaseCheckTimeout, means it could not tell.
func ReleasePublished(ctx context.Context, version string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, releaseCheckTimeout)
	defer cancel()
	if !versionPattern.MatchString(strings.TrimPrefix(version, "v")) {
		return false, nil
	}
	version = strings.TrimPrefix(version, "v")
	c := (&Updater{}).client()
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, forkReleasesURL+"/download/v"+version+"/"+forkHostAsset+".sha256", http.NoBody)
	if err != nil {
		return false, err
	}
	if err := checkScheme(req.URL); err != nil {
		return false, err
	}
	resp, err := c.Do(req)
	if err != nil {
		return false, err
	}
	_ = resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
		return true, nil
	case http.StatusNotFound:
		return false, nil
	}
	return false, errors.Errorf("HTTP %d", resp.StatusCode)
}

// latestRelease reads the newest fork release from the redirect GitHub
// answers /releases/latest with.
func (u *Updater) latestRelease(ctx context.Context) (string, error) {
	c := *u.client()
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, forkReleasesURL+"/latest", http.NoBody)
	if err != nil {
		return "", err
	}
	resp, err := c.Do(req)
	if err != nil {
		return "", errors.Errorf("%w: could not look up the newest release: %w", ErrReleaseUnavailable, err)
	}
	_ = resp.Body.Close()
	tag := path.Base(resp.Header.Get("Location"))
	version, err := NormalizeVersion(tag)
	if err != nil || version == "" || !strings.HasPrefix(tag, "v") {
		return "", errors.Errorf("%w: could not tell the newest release from %q", ErrReleaseUnavailable, resp.Header.Get("Location"))
	}
	return version, nil
}

// fetchRelease downloads the release's worker host package and its .sha256
// into dir, refuses a package that does not match, then downloads the
// release's setup-self-hosted.sh. It returns the package and script paths.
func fetchRelease(ctx context.Context, c *http.Client, version, dir string) (string, string, error) {
	base := forkReleasesURL + "/download/v" + version + "/"
	sum, err := download(ctx, c, base+forkHostAsset+".sha256", maxChecksumBytes, io.Discard)
	if err != nil {
		return "", "", errors.Errorf("%w: release v%s has no %s.sha256 (%w); refusing an unverified package", ErrReleaseUnavailable, version, forkHostAsset, err)
	}
	expected, err := parseChecksum(sum)
	if err != nil {
		return "", "", errors.Errorf("%w: %s.sha256 of release v%s: %w", ErrChecksum, forkHostAsset, version, err)
	}
	bundle := filepath.Join(dir, forkHostAsset)
	file, err := os.OpenFile(bundle, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return "", "", err
	}
	hash := sha256.New()
	_, err = download(ctx, c, base+forkHostAsset, maxAssetBytes, io.MultiWriter(file, hash))
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(bundle)
		return "", "", errors.Errorf("%w: could not download %s of release v%s: %w", ErrReleaseUnavailable, forkHostAsset, version, err)
	}
	if err := verifyChecksum(expected, hash.Sum(nil)); err != nil {
		_ = os.Remove(bundle)
		return "", "", err
	}
	setup := filepath.Join(dir, "setup-self-hosted.sh")
	script, err := download(ctx, c, forkRawURL+"/v"+version+"/scripts/setup-self-hosted.sh", maxScriptBytes, io.Discard)
	if err != nil {
		return "", "", errors.Errorf("%w: could not download setup-self-hosted.sh of v%s: %w", ErrReleaseUnavailable, version, err)
	}
	if err := os.WriteFile(setup, script, 0o600); err != nil {
		return "", "", err
	}
	return bundle, setup, nil
}

// download fetches rawURL, refusing anything but a 200 within limit bytes.
// The body goes to sink; a small one (limit at most maxScriptBytes) is also
// returned.
func download(ctx context.Context, c *http.Client, rawURL string, limit int64, sink io.Writer) ([]byte, error) {
	target, err := url.Parse(rawURL)
	if err != nil {
		return nil, err
	}
	if err := checkScheme(target); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, http.NoBody)
	if err != nil {
		return nil, err
	}
	resp, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, errors.Errorf("HTTP %d", resp.StatusCode)
	}
	var kept strings.Builder
	writer := sink
	if limit <= maxScriptBytes {
		writer = io.MultiWriter(sink, &kept)
	}
	n, err := io.Copy(writer, io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if n > limit {
		return nil, errors.Errorf("larger than %d bytes", limit)
	}
	return []byte(kept.String()), nil
}

// parseChecksum reads the SHA-256 a .sha256 file starts with, as sha256sum
// writes it: 64 hex digits, then optionally the file name.
func parseChecksum(content []byte) ([]byte, error) {
	fields := strings.Fields(string(content))
	if len(fields) == 0 {
		return nil, errors.New("it holds no SHA-256")
	}
	sum, err := hex.DecodeString(strings.ToLower(fields[0]))
	if err != nil || len(sum) != sha256.Size {
		return nil, errors.New("it holds no SHA-256")
	}
	return sum, nil
}

func verifyChecksum(expected, actual []byte) error {
	if !bytes.Equal(expected, actual) {
		return errors.Errorf("%w (expected %s, got %s); nothing was installed", ErrChecksum, hex.EncodeToString(expected), hex.EncodeToString(actual))
	}
	return nil
}

// forkStatus adds the fork update's own progress to a systemd host's status:
// the release it installs, a download or check still running or failed, and
// the update unit's last log lines.
func (u *Updater) forkStatus(ctx context.Context, status *Status) {
	if data, err := os.ReadFile(filepath.Join(u.root, updatesDir, targetFile)); err == nil {
		status.Target = strings.TrimSpace(string(data))
	}
	u.forkMu.Lock()
	preparing, prepErr, target := u.preparing, u.prepErr, u.target
	u.forkMu.Unlock()
	if target != "" {
		status.Target = target
	}
	switch {
	case preparing:
		status.State, status.Error, status.LogTail = StateUpdating, "", nil
		return
	case prepErr != "":
		status.State, status.Error, status.LogTail = StateFailed, prepErr, nil
		return
	}
	if status.State != StateIdle {
		status.LogTail = u.logTail(ctx)
		return
	}
	if status.Target != "" && status.Target == strings.TrimPrefix(u.version, "v") {
		u.removeDownloads()
	}
}

// removeDownloads catches leftovers of an update unit that did not remove them (0.3.3).
func (u *Updater) removeDownloads() {
	dir := filepath.Join(u.root, updatesDir)
	for _, name := range []string{forkHostAsset, "setup-self-hosted.sh"} {
		_ = os.Remove(filepath.Join(dir, name))
	}
}

func (u *Updater) logTail(ctx context.Context) []string {
	invocation, err := u.run(ctx, "systemctl", "--user", "show", "--property=InvocationID", "--value", updateUnit)
	if err != nil || strings.TrimSpace(string(invocation)) == "" {
		return nil
	}
	out, err := u.run(ctx, "journalctl", "--user", "_SYSTEMD_INVOCATION_ID="+strings.TrimSpace(string(invocation)), "--lines="+strconv.Itoa(logTailLines), "--output=cat", "--no-pager")
	if err != nil {
		return nil
	}
	text := strings.TrimSpace(string(out))
	if text == "" {
		return nil
	}
	return strings.Split(text, "\n")
}

// CompareVersions orders two release versions (no leading v) by semver precedence.
func CompareVersions(a, b string) int {
	coreA, preA, _ := strings.Cut(a, "-")
	coreB, preB, _ := strings.Cut(b, "-")
	partsA, partsB := strings.Split(coreA, "."), strings.Split(coreB, ".")
	for i := 0; i < 3; i++ {
		if order := compareNumbers(versionPart(partsA, i), versionPart(partsB, i)); order != 0 {
			return order
		}
	}
	switch {
	case preA == preB:
		return 0
	case preA == "":
		return 1
	case preB == "":
		return -1
	}
	idsA, idsB := strings.Split(preA, "."), strings.Split(preB, ".")
	for i := 0; i < len(idsA) && i < len(idsB); i++ {
		numA, errA := strconv.Atoi(idsA[i])
		numB, errB := strconv.Atoi(idsB[i])
		var order int
		switch {
		case errA == nil && errB == nil:
			order = cmp.Compare(numA, numB)
		case errA == nil:
			order = -1
		case errB == nil:
			order = 1
		default:
			order = strings.Compare(idsA[i], idsB[i])
		}
		if order != 0 {
			return order
		}
	}
	return cmp.Compare(len(idsA), len(idsB))
}

func versionPart(parts []string, i int) string {
	if i < len(parts) {
		return parts[i]
	}
	return "0"
}

func compareNumbers(a, b string) int {
	numA, _ := strconv.Atoi(a)
	numB, _ := strconv.Atoi(b)
	return cmp.Compare(numA, numB)
}
