package workerhost

// The first update of a server from before the update route.
//
// A server on such a release (0.3.2 and older) has POST
// /api/v1/remote-host/update, but there it installs upstream's newest release
// with upstream's setup script, which would replace this fork; so it is never
// called. What every paired server does accept, over the same authenticated
// channel and credential, is a shell terminal: POST /api/v1/shell-terminals,
// then keystrokes on the terminal socket (/mux). This computer opens one, types
// a single command, reads back its result and closes the terminal. The command
// starts scripts/install-worker-host.sh from this fork, for the named release,
// in a transient systemd user unit: the installer verifies the package's
// SHA-256 and updates in place, and the unit outlives the service restart it
// causes (and the shell). It uses the unit name the new release's update route
// reports on, so once the server is back on the new release its progress and
// log are read from there. No SSH is involved.
// A macOS (launchd) or non-systemd server is refused before anything is written.

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/hostupdate"
)

const (
	// bootstrapUnit is the update unit hostupdate reports on.
	bootstrapUnit = "ao-self-hosted-update.service"
	// bootstrapScript runs in that unit with the release as $1, and --force
	// as $2 for a forced update: the fork's installer, read from main like
	// UpdateCommand, which verifies the release's checksum before installing
	// anything.
	bootstrapScript = `#!/usr/bin/env bash
# Written by an Orchestrator controller to update this worker host once, from a
# release that has no update route of its own.
set -euo pipefail
installer="$(mktemp)"
trap 'rm -f -- "$installer"' EXIT
curl --proto '=https' --proto-redir '=https' --tlsv1.2 -fsSL --retry 3 --connect-timeout 20 --max-time 120 -o "$installer" ` + workerHostInstallScript + `
bash "$installer" --version "$1" "${@:2}"
`
	bootstrapCols = 250
	bootstrapRows = 50
	// maxBootstrapOutput bounds the terminal output kept while waiting.
	maxBootstrapOutput = 64 << 10
	// Results of the typed command's own checks.
	bootstrapNotLinux   = 95
	bootstrapNoSystemd  = 96
	bootstrapWriteError = 97
)

// unsupportedServerError: the bootstrap cannot run on this server at all.
type unsupportedServerError struct{ reason string }

func (e *unsupportedServerError) Error() string { return e.reason }

// bootstrapTimeout bounds opening the terminal and starting the unit; the
// update itself runs on afterwards. A variable so tests can shorten it.
var bootstrapTimeout = 90 * time.Second

var (
	bootstrapResult = regexp.MustCompile(`AO_UPDATE_RESULT:(\d+)`)
	ansiEscape      = regexp.MustCompile(`\x1b(\[[0-9;?]*[\x20-\x2f]*[\x40-\x7e]|\][^\x07\x1b]*(\x07|\x1b\\)|[()][0-9A-Za-z]|[=>78DEHM])`)
)

// bootstrapCommand is the line typed into the server's shell: it writes the
// script, starts it as a transient unit and prints AO_UPDATE_RESULT:<status of
// systemd-run>. The marker is assembled by printf so the typed line, which
// the terminal echoes, never contains it. It runs under sh -c so the user's
// own shell (bash, zsh, fish) only has to pass one single-quoted word, and it
// starts with a space so shells that honor ignorespace keep it out of
// history. version is a checked release version: digits, letters, dots and
// hyphens only.
func bootstrapCommand(version string, force bool) string {
	encoded := base64.StdEncoding.EncodeToString([]byte(bootstrapScript))
	args := version
	if force {
		args += " --force"
	}
	script := strings.Join([]string{
		`export XDG_RUNTIME_DIR="${XDG_RUNTIME_DIR:-/run/user/$(id -u)}"`,
		`f="$HOME/.ao/host/update-bootstrap.sh"`,
		// The unit starts with systemd's environment, not this shell's.
		`set --`,
		`[ -z "${AO_DATA_DIR:-}" ] || set -- "$@" "--setenv=AO_DATA_DIR=$AO_DATA_DIR"`,
		`[ -z "${AO_RUN_FILE:-}" ] || set -- "$@" "--setenv=AO_RUN_FILE=$AO_RUN_FILE"`,
		`[ -z "${AO_PORT:-}" ] || set -- "$@" "--setenv=AO_PORT=$AO_PORT"`,
		`if [ "$(uname -s)" != Linux ]; then r=` + strconv.Itoa(bootstrapNotLinux) + `; ` +
			`elif ! command -v systemd-run >/dev/null 2>&1 || [ ! -f "$HOME/.config/systemd/user/ao-self-hosted.service" ]; then r=` + strconv.Itoa(bootstrapNoSystemd) + `; ` +
			`elif mkdir -p "$HOME/.ao/host" && printf %s ` + encoded + ` | base64 -d > "$f"; then ` +
			`systemctl --user reset-failed ` + bootstrapUnit + ` 2>/dev/null; ` +
			`systemd-run --user --quiet --unit=` + bootstrapUnit + ` "--description=Orchestrator worker host update" --property=RuntimeMaxSec=30min "$@" /bin/bash "$f" ` + args + `; ` +
			`r=$?; else r=` + strconv.Itoa(bootstrapWriteError) + `; fi`,
		`printf "AO_UPDATE_%s:%s\n" RESULT "$r"`,
	}, "; ")
	return " sh -c '" + script + "'\r"
}

// muxFrame is one terminal-socket frame, in either direction.
type muxFrame struct {
	Ch    string `json:"ch"`
	ID    string `json:"id,omitempty"`
	Type  string `json:"type"`
	Data  string `json:"data,omitempty"`
	Cols  int    `json:"cols,omitempty"`
	Rows  int    `json:"rows,omitempty"`
	Error string `json:"error,omitempty"`
}

// bootstrapUpdate starts the update of an older server through a shell
// terminal and returns once the server's systemd has started it.
func (c *client) bootstrapUpdate(ctx context.Context, version string, force bool) error {
	if _, err := hostupdate.NormalizeVersion(version); err != nil || version == "" {
		return errors.New("refusing to type an unchecked version into the server's shell")
	}
	ctx, cancel := context.WithTimeout(ctx, bootstrapTimeout)
	defer cancel()
	var opened struct {
		ShellTerminal struct {
			HandleID string `json:"handleId"`
		} `json:"shellTerminal"`
	}
	body := map[string]any{"title": "Orchestrator update", "cols": bootstrapCols, "rows": bootstrapRows}
	if err := c.do(ctx, http.MethodPost, "/api/v1/shell-terminals", nil, body, &opened); err != nil {
		return errors.Errorf("open a shell terminal on the server: %w", err)
	}
	handle := opened.ShellTerminal.HandleID
	if handle == "" {
		return errors.New("the server opened a shell terminal without an id")
	}
	defer func() {
		closing, done := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer done()
		// The shell holds nothing once the unit runs, so a failed close is harmless.
		_ = c.do(closing, http.MethodDelete, "/api/v1/shell-terminals/"+url.PathEscape(handle), nil, nil, nil)
	}()
	status, output, err := c.typeCommand(ctx, handle, bootstrapCommand(version, force))
	if err != nil {
		return err
	}
	switch status {
	case 0:
		return nil
	case bootstrapNotLinux:
		return &unsupportedServerError{"it is not a Linux host (a macOS server runs its service under launchd)"}
	case bootstrapNoSystemd:
		return &unsupportedServerError{"it has no systemd user service ao-self-hosted.service"}
	default:
		return errors.Errorf("systemd-run exited %d on the server: %s", status, lastLines(output, 5))
	}
}

// typeCommand attaches to the shell terminal, types line and waits for the
// result marker, returning its status and the terminal output read.
func (c *client) typeCommand(ctx context.Context, handle, line string) (int, string, error) {
	socket := strings.TrimRight(c.base, "/") + "/mux"
	socket = "ws" + strings.TrimPrefix(socket, "http")
	headers := http.Header{}
	headers.Set("Authorization", "Bearer "+c.bearer)
	if c.hostID != "" {
		headers.Set("X-AO-Expected-Host-ID", c.hostID)
	}
	conn, resp, err := websocket.Dial(ctx, socket, &websocket.DialOptions{HTTPClient: c.http, HTTPHeader: headers})
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if err != nil {
		return 0, "", errors.Errorf("attach to the server's shell terminal: %w", err)
	}
	defer func() { _ = conn.Close(websocket.StatusNormalClosure, "") }()
	conn.SetReadLimit(1 << 20)
	if err := wsjson.Write(ctx, conn, muxFrame{Ch: "terminal", ID: handle, Type: "open", Cols: bootstrapCols, Rows: bootstrapRows}); err != nil {
		return 0, "", errors.Errorf("attach to the server's shell terminal: %w", err)
	}
	var output strings.Builder
	typed := false
	for {
		var frame muxFrame
		if err := wsjson.Read(ctx, conn, &frame); err != nil {
			return 0, output.String(), errors.Errorf("the server's shell terminal stopped answering before the update started: %w (output: %s)", err, lastLines(output.String(), 5))
		}
		if frame.Ch != "terminal" || frame.ID != handle {
			continue
		}
		switch frame.Type {
		case "error":
			return 0, output.String(), errors.Errorf("the server's shell terminal refused: %s", frame.Error)
		case "exited":
			return 0, output.String(), errors.Errorf("the server's shell exited before the update started (output: %s)", lastLines(output.String(), 5))
		case "opened":
			if !typed {
				typed = true
				data := base64.StdEncoding.EncodeToString([]byte(line))
				if err := wsjson.Write(ctx, conn, muxFrame{Ch: "terminal", ID: handle, Type: "data", Data: data}); err != nil {
					return 0, "", errors.Errorf("type into the server's shell terminal: %w", err)
				}
			}
		case "data":
			raw, err := base64.StdEncoding.DecodeString(frame.Data)
			if err != nil {
				continue
			}
			if output.Len() < maxBootstrapOutput {
				output.Write(raw)
			}
			if match := bootstrapResult.FindStringSubmatch(plainText(output.String())); match != nil {
				status, _ := strconv.Atoi(match[1])
				return status, output.String(), nil
			}
		}
	}
}

// plainText drops terminal escape sequences and carriage returns.
func plainText(s string) string {
	return strings.ReplaceAll(ansiEscape.ReplaceAllString(s, ""), "\r", "")
}

func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimSpace(plainText(s)), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, " | ")
}
