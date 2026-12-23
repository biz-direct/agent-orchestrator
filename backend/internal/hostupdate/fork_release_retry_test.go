package hostupdate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// flakyRelease serves a release whose files answer with the given statuses
// first (0 serves the body, -1 cuts the body off midway), then the file.
type flakyRelease struct {
	mu       sync.Mutex
	answers  map[string][]int
	headers  map[string]string
	requests map[string]int
}

func serveFlakyRelease(t *testing.T, files map[string]string, answers map[string][]int) *flakyRelease {
	t.Helper()
	f := &flakyRelease{answers: answers, headers: map[string]string{}, requests: map[string]int{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.requests[r.URL.Path]++
		var answer int
		if queue := f.answers[r.URL.Path]; len(queue) > 0 {
			answer, f.answers[r.URL.Path] = queue[0], queue[1:]
		}
		retry := f.headers[r.URL.Path]
		f.mu.Unlock()
		body, ok := files[r.URL.Path]
		switch {
		case answer > 0:
			if retry != "" {
				w.Header().Set("Retry-After", retry)
			}
			w.WriteHeader(answer)
		case !ok:
			http.NotFound(w, r)
		case answer < 0:
			w.Header().Set("Content-Length", "100000")
			_, _ = w.Write([]byte(body[:len(body)/2]))
		default:
			_, _ = w.Write([]byte(body))
		}
	}))
	t.Cleanup(srv.Close)
	oldReleases, oldRaw, oldHTTP := forkReleasesURL, forkRawURL, allowPlainHTTP
	forkReleasesURL, forkRawURL, allowPlainHTTP = srv.URL+"/releases", srv.URL+"/raw", true
	t.Cleanup(func() { forkReleasesURL, forkRawURL, allowPlainHTTP = oldReleases, oldRaw, oldHTTP })
	return f
}

func (f *flakyRelease) set(path string, answers []int, retryAfter string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if answers != nil {
		f.answers[path] = answers
	}
	f.headers[path] = retryAfter
}

func (f *flakyRelease) count(path string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.requests[path]
}

// recordWaits replaces the retry wait, so no test sleeps.
func recordWaits(t *testing.T) *[]time.Duration {
	t.Helper()
	var waits []time.Duration
	old := sleep
	sleep = func(ctx context.Context, d time.Duration) error {
		waits = append(waits, d)
		return ctx.Err()
	}
	t.Cleanup(func() { sleep = old })
	return &waits
}

const (
	sumPath    = "/releases/download/v1.0.0/" + forkHostAsset + ".sha256"
	bundlePath = "/releases/download/v1.0.0/" + forkHostAsset
)

func TestFetchReleaseRetriesWhatMayPass(t *testing.T) {
	for _, tc := range []struct {
		name      string
		answers   map[string][]int
		wantWaits []time.Duration
		wantErr   error
		wantText  string
		wantTries int
	}{
		{name: "a 504 then the file", answers: map[string][]int{sumPath: {504}}, wantWaits: []time.Duration{2 * time.Second}, wantTries: 2},
		{name: "a 429 and a 503", answers: map[string][]int{sumPath: {429, 503}}, wantWaits: []time.Duration{2 * time.Second, 6 * time.Second}, wantTries: 3},
		{name: "a package cut off midway", answers: map[string][]int{bundlePath: {-1, -1}}, wantWaits: []time.Duration{2 * time.Second, 6 * time.Second}},
		{
			name: "a 504 every time", answers: map[string][]int{sumPath: {504, 504, 504, 504}},
			wantWaits: []time.Duration{2 * time.Second, 6 * time.Second, 15 * time.Second}, wantErr: ErrDownload,
			wantText: "could not download " + forkHostAsset + ".sha256 of release v1.0.0 from GitHub (HTTP 504 after 4 tries); refusing an unverified package", wantTries: 4,
		},
		{name: "a 403", answers: map[string][]int{sumPath: {403}}, wantErr: ErrDownload, wantText: "(HTTP 403)", wantTries: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			waits := recordWaits(t)
			release := serveFlakyRelease(t, releaseFiles("1.0.0", "package bytes", ""), tc.answers)
			dir := t.TempDir()
			bundle, _, err := fetchRelease(context.Background(), http.DefaultClient, "1.0.0", dir)
			if !slices.Equal(*waits, tc.wantWaits) {
				t.Errorf("waits = %v, want %v", *waits, tc.wantWaits)
			}
			if tc.wantTries > 0 && release.count(sumPath) != tc.wantTries {
				t.Errorf("checksum requests = %d, want %d", release.count(sumPath), tc.wantTries)
			}
			if tc.wantErr == nil {
				if err != nil {
					t.Fatal(err)
				}
				if data, _ := os.ReadFile(bundle); string(data) != "package bytes" {
					t.Fatalf("bundle = %q, want only the last attempt's bytes", data)
				}
				return
			}
			if !errors.Is(err, tc.wantErr) || errors.Is(err, ErrReleaseUnavailable) || !strings.Contains(err.Error(), tc.wantText) {
				t.Fatalf("err = %v, want %v containing %q", err, tc.wantErr, tc.wantText)
			}
			if _, statErr := os.Stat(filepath.Join(dir, forkHostAsset)); !os.IsNotExist(statErr) {
				t.Errorf("a package was kept without a verified checksum: %v", statErr)
			}
		})
	}
}

func TestFetchReleaseDoesNotRetryAMissingFile(t *testing.T) {
	waits := recordWaits(t)
	files := releaseFiles("1.0.0", "package", "")
	delete(files, sumPath)
	release := serveFlakyRelease(t, files, nil)
	_, _, err := fetchRelease(context.Background(), http.DefaultClient, "1.0.0", t.TempDir())
	if !errors.Is(err, ErrReleaseUnavailable) || !strings.Contains(err.Error(), "release v1.0.0 has no "+forkHostAsset+".sha256 (HTTP 404); refusing an unverified package") {
		t.Fatalf("err = %v", err)
	}
	if len(*waits) != 0 || release.count(sumPath) != 1 {
		t.Fatalf("a 404 was retried: waits %v, requests %d", *waits, release.count(sumPath))
	}
}

// A package that does not match its checksum is refused at once: a retry
// would only fetch the same bytes, and nothing unverified is installed.
func TestFetchReleaseNeverRetriesAChecksumMismatch(t *testing.T) {
	waits := recordWaits(t)
	wrong := sha256.Sum256([]byte("something else"))
	release := serveFlakyRelease(t, releaseFiles("1.0.0", "tampered package", hex.EncodeToString(wrong[:])), map[string][]int{sumPath: {502}})
	dir := t.TempDir()
	_, _, err := fetchRelease(context.Background(), http.DefaultClient, "1.0.0", dir)
	if !errors.Is(err, ErrChecksum) {
		t.Fatalf("err = %v, want a checksum refusal", err)
	}
	if release.count(bundlePath) != 1 || len(*waits) != 1 {
		t.Fatalf("package requests %d, waits %v; want the mismatch final", release.count(bundlePath), *waits)
	}
	if _, statErr := os.Stat(filepath.Join(dir, forkHostAsset)); !os.IsNotExist(statErr) {
		t.Errorf("a mismatched package was left behind: %v", statErr)
	}
}

func TestDownloadHonoursRetryAfterUpToItsCap(t *testing.T) {
	waits := recordWaits(t)
	release := serveFlakyRelease(t, releaseFiles("1.0.0", "package", ""), map[string][]int{sumPath: {503, 503}})
	release.set(sumPath, nil, "20")
	if _, err := download(context.Background(), http.DefaultClient, forkReleasesURL+"/download/v1.0.0/"+forkHostAsset+".sha256", maxChecksumBytes, discard); err != nil {
		t.Fatal(err)
	}
	release.set(sumPath, []int{503}, "600")
	if _, err := download(context.Background(), http.DefaultClient, forkReleasesURL+"/download/v1.0.0/"+forkHostAsset+".sha256", maxChecksumBytes, discard); err != nil {
		t.Fatal(err)
	}
	if want := []time.Duration{20 * time.Second, 20 * time.Second, 30 * time.Second}; !slices.Equal(*waits, want) {
		t.Fatalf("waits = %v, want %v", *waits, want)
	}
}

func TestDownloadStopsAtOnceWhenCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	old := sleep
	sleep = func(ctx context.Context, _ time.Duration) error {
		cancel()
		return ctx.Err()
	}
	t.Cleanup(func() { sleep = old })
	release := serveFlakyRelease(t, releaseFiles("1.0.0", "package", ""), map[string][]int{sumPath: {504, 504, 504, 504}})
	_, err := download(ctx, http.DefaultClient, forkReleasesURL+"/download/v1.0.0/"+forkHostAsset+".sha256", maxChecksumBytes, discard)
	if !errors.Is(err, context.Canceled) || release.count(sumPath) != 1 {
		t.Fatalf("err %v after %d requests, want a stop after the first", err, release.count(sumPath))
	}
}
