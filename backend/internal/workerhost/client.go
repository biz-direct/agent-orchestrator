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

	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

// maxResponseBytes bounds how much of a worker host's response is read.
const maxResponseBytes = 8 << 20

// RemoteError is an error response from a worker host's API.
type RemoteError struct {
	Status  int
	Code    string
	Message string
}

func (e *RemoteError) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("worker host answered %d %s: %s", e.Status, e.Code, e.Message)
	}
	return fmt.Sprintf("worker host answered %d", e.Status)
}

// client calls one worker host's API with its bearer credential.
type client struct {
	http   *http.Client
	base   string
	bearer string
	hostID string
}

func (c *client) do(ctx context.Context, method, path string, headers map[string]string, body, out any) error {
	var reader io.Reader = http.NoBody
	if body != nil {
		payload, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(c.base, "/")+path, reader)
	if err != nil {
		return err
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
		return errors.Errorf("reach worker host: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return errors.Errorf("read worker host response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		remote := &RemoteError{Status: resp.StatusCode}
		var envelope struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		}
		if json.Unmarshal(raw, &envelope) == nil {
			remote.Code, remote.Message = envelope.Code, envelope.Message
		}
		return remote
	}
	if out == nil || len(raw) == 0 {
		return nil
	}
	return json.Unmarshal(raw, out)
}

func sessionPath(sessionID, action string) string {
	return "/api/v1/sessions/" + url.PathEscape(sessionID) + "/" + action
}
