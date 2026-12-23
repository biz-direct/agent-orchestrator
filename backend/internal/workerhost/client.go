package workerhost

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

// maxResponseBytes bounds how much of a worker host's response is read into
// memory at once. The report list is not read whole: streamReports decodes it
// one report at a time, so a long history is never cut off by this cap.
const maxResponseBytes = 8 << 20

// Variables so tests can shorten them.
var (
	// requestTimeout bounds a short call: an identity probe, pairing, a
	// project or session listing, send and kill.
	requestTimeout = 60 * time.Second
	// reportListTimeout bounds one streamed read of a project's report history
	// during relay polling.
	reportListTimeout = 5 * time.Minute
)

// RemoteError is an error response from a worker host's API.
type RemoteError struct {
	Status  int
	Code    string
	Message string
	Details map[string]any
}

func (e *RemoteError) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("worker host answered %d %s: %s", e.Status, e.Code, e.Message)
	}
	return fmt.Sprintf("worker host answered %d", e.Status)
}

// client calls one worker host's API with its bearer credential. timeout
// bounds each call; zero leaves the call bounded only by ctx (see setupCall).
type client struct {
	http      *http.Client
	base      string
	bearer    string
	hostID    string
	timeout   time.Duration
	autoLimit bool
	// limitRecovery is set for a host that follows this computer's handoff setting.
	limitRecovery bool
}

// setupCall returns a copy of c without a per-call timeout, for a clone, a
// spawn or a restore. Those run the host project's Setup, which the host
// bounds by its own step limits; a shorter ceiling here would cancel Setup
// the host allows. The caller's context still cancels the call.
func (c *client) setupCall() *client {
	copied := *c
	copied.timeout = 0
	return &copied
}

func (c *client) do(ctx context.Context, method, path string, headers map[string]string, body, out any) error {
	ctx, cancel := c.bound(ctx)
	defer cancel()
	resp, err := c.send(ctx, method, path, headers, body)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return errors.Errorf("read worker host response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return remoteErrorFrom(resp.StatusCode, raw)
	}
	if out == nil || len(raw) == 0 {
		return nil
	}
	return json.Unmarshal(raw, out)
}

// streamReports reads GET path ({"reports": [...]}) and calls each with every
// report in order, decoding one report at a time so a history of any size is
// read in full. each returning an error stops the read with that error.
func (c *client) streamReports(ctx context.Context, path string, each func(remoteReport) error) error {
	ctx, cancel := context.WithTimeout(ctx, reportListTimeout)
	defer cancel()
	resp, err := c.send(ctx, http.MethodGet, path, nil, nil)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
		return remoteErrorFrom(resp.StatusCode, raw)
	}
	dec := json.NewDecoder(resp.Body)
	if err := expectDelim(dec, '{'); err != nil {
		return err
	}
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return errors.Errorf("read worker host reports: %w", err)
		}
		if key != "reports" {
			var skip json.RawMessage
			if err := dec.Decode(&skip); err != nil {
				return errors.Errorf("read worker host reports: %w", err)
			}
			continue
		}
		if err := expectDelim(dec, '['); err != nil {
			return err
		}
		for dec.More() {
			var report remoteReport
			if err := dec.Decode(&report); err != nil {
				return errors.Errorf("read worker host report: %w", err)
			}
			if err := each(report); err != nil {
				return err
			}
		}
		if err := expectDelim(dec, ']'); err != nil {
			return err
		}
	}
	return expectDelim(dec, '}')
}

func expectDelim(dec *json.Decoder, want json.Delim) error {
	tok, err := dec.Token()
	if err != nil {
		return errors.Errorf("read worker host reports: %w", err)
	}
	if got, ok := tok.(json.Delim); !ok || got != want {
		return errors.Errorf("read worker host reports: expected %q, got %v", want, tok)
	}
	return nil
}

func (c *client) bound(ctx context.Context) (context.Context, context.CancelFunc) {
	if c.timeout > 0 {
		return context.WithTimeout(ctx, c.timeout)
	}
	return context.WithCancel(ctx)
}

func remoteErrorFrom(status int, raw []byte) error {
	remote := &RemoteError{Status: status}
	var envelope struct {
		Code    string         `json:"code"`
		Message string         `json:"message"`
		Details map[string]any `json:"details"`
	}
	if json.Unmarshal(raw, &envelope) == nil {
		remote.Code, remote.Message, remote.Details = envelope.Code, envelope.Message, envelope.Details
	}
	return remote
}

func (c *client) send(ctx context.Context, method, path string, headers map[string]string, body any) (*http.Response, error) {
	var reader io.Reader = http.NoBody
	if body != nil {
		payload, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		reader = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(c.base, "/")+path, reader)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.bearer != "" {
		req.Header.Set("Authorization", "Bearer "+c.bearer)
	}
	if c.hostID != "" {
		req.Header.Set("X-AO-Expected-Host-ID", c.hostID)
	}
	for name, value := range headers {
		req.Header.Set(name, value)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, errors.Errorf("reach worker host: %w", err)
	}
	return resp, nil
}

func sessionPath(sessionID, action string) string {
	return "/api/v1/sessions/" + url.PathEscape(sessionID) + "/" + action
}
