package sessionenv

import (
	"reflect"
	"slices"
	"testing"
)

func TestScrubForDaemon(t *testing.T) {
	in := []string{
		"PATH=/bin", "CLAUDECODE=1", "CLAUDE_CODE_HOST_SESSION_ID=x", "CLAUDE_AGENT_SDK_VERSION=1",
		"CLAUDE_CODE_USE_BEDROCK=1", "AI_AGENT=codex", "AO_SESSION_ID=a", "AO_TMUX_SOCKET_NAME=s",
		"AO_DATA_DIR=/d", "AO_RUN_FILE=/r", "AO_PORT=1", "AO_AGENT_BROWSER_URL=http://127.0.0.1:9", "AO_AGENT_BROWSER_TOKEN=t",
		"AO_TELEMETRY_REMOTE=off", "NOEQUALS",
	}
	got := ScrubForDaemon(in)
	want := []string{"PATH=/bin", "CLAUDE_CODE_USE_BEDROCK=1", "AO_TMUX_SOCKET_NAME=s", "AO_DATA_DIR=/d", "AO_RUN_FILE=/r", "AO_PORT=1", "AO_AGENT_BROWSER_URL=http://127.0.0.1:9", "AO_AGENT_BROWSER_TOKEN=t", "AO_TELEMETRY_REMOTE=off", "NOEQUALS"}
	if !slices.Equal(got, want) {
		t.Fatalf("ScrubForDaemon =\n%v\nwant\n%v", got, want)
	}
}

// Every session variable is either scrubbed or kept unchanged as daemon
// configuration.
func TestEverySessionVarIsHandled(t *testing.T) {
	for _, k := range SessionVars {
		out := ScrubForDaemon([]string{k + "=v"})
		switch {
		case daemonConfigVars[k]:
			if !slices.Equal(out, []string{k + "=v"}) {
				t.Errorf("daemon setting %s = %v after the scrub, want it kept", k, out)
			}
		case len(out) != 0:
			t.Errorf("session variable %s survives the scrub: %v", k, out)
		}
	}
	for k := range daemonConfigVars {
		if out := ScrubForDaemon([]string{k + "=v"}); !slices.Equal(out, []string{k + "=v"}) {
			t.Errorf("daemon setting %s = %v after the scrub, want it kept", k, out)
		}
	}
}

// Windows environment names are case-insensitive: a mixed-case marker is the
// same variable. Elsewhere names are compared exactly.
func TestScrubForDaemonCaseInsensitiveOnWindows(t *testing.T) {
	old := CaseInsensitiveEnv
	t.Cleanup(func() { CaseInsensitiveEnv = old })
	in := []string{"Ao_Owner=app", "ClaudeCode=1", "Claude_Code_Session_Id=s", "Ao_Data_Dir=/d", "Path=C:\\bin"}

	CaseInsensitiveEnv = true
	if got, want := ScrubForDaemon(in), []string{"Ao_Data_Dir=/d", "Path=C:\\bin"}; !slices.Equal(got, want) {
		t.Fatalf("case-insensitive: %v, want %v", got, want)
	}
	CaseInsensitiveEnv = false
	if got := ScrubForDaemon(in); !slices.Equal(got, in) {
		t.Fatalf("case-sensitive: %v, want all kept (different names)", got)
	}
}

// Inside a session of the calling agent (CLAUDECODE set), the host's
// per-session CLAUDE_* settings go;
// documented user settings stay. Outside one, CLAUDE_* settings are the user's.
func TestScrubForDaemonCallerHostSettings(t *testing.T) {
	host := []string{"CLAUDECODE=1", "CLAUDE_CODE_TERMINAL_MCP_TOOLS=x", "CLAUDE_CODE_SIMPLE=0", "CLAUDE_EFFORT=medium", "CLAUDE_PREVIEW_CLASSIFIER_FLOOR=1", "CLAUDE_CODE_USE_BEDROCK=1", "CLAUDE_CONFIG_DIR=/c", "CLAUDE_CODE_OAUTH_TOKEN=tok", "CLAUDE_CODE_SKIP_PROMPT_HISTORY=1", "PATH=/bin"}
	if got, want := ScrubForDaemon(host), []string{"CLAUDE_CODE_USE_BEDROCK=1", "CLAUDE_CONFIG_DIR=/c", "CLAUDE_CODE_OAUTH_TOKEN=tok", "CLAUDE_CODE_SKIP_PROMPT_HISTORY=1", "PATH=/bin"}; !slices.Equal(got, want) {
		t.Fatalf("inside an agent session: %v, want %v", got, want)
	}
	plain := []string{"CLAUDE_CODE_DISABLE_TERMINAL_TITLE=1", "CLAUDE_EFFORT=high", "PATH=/bin"}
	if got := ScrubForDaemon(plain); !slices.Equal(got, plain) {
		t.Fatalf("plain shell: %v, want all kept", got)
	}
}

// A marker that says "off" is treated as off, like caller detection does:
// the caller's user settings are kept, and the marker itself still goes.
func TestScrubForDaemonMarkerSetToFalse(t *testing.T) {
	for _, v := range []string{"false", "0", " FALSE ", ""} {
		in := []string{"CLAUDECODE=" + v, "CLAUDE_EFFORT=high", "PATH=/bin"}
		if got, want := ScrubForDaemon(in), []string{"CLAUDE_EFFORT=high", "PATH=/bin"}; !slices.Equal(got, want) {
			t.Errorf("CLAUDECODE=%q: %v, want %v", v, got, want)
		}
	}
	if !MarkerSet("1") || !MarkerSet("yes") || MarkerSet("False") {
		t.Fatal("MarkerSet disagrees with caller detection")
	}
}

func TestConfineKeepsOnlyProviderEnvironment(t *testing.T) {
	got := confine([]string{
		"HOME=/home/u", "LANG=C.UTF-8", "https_proxy=http://proxy", "ANTHROPIC_API_KEY=user-key",
		"PATH=/opt/ao/bin:/usr/bin", "AO_DATA_DIR=/data", "GITHUB_TOKEN=secret", "SSH_AUTH_SOCK=/agent",
	}, map[string]string{
		"AO_SESSION_ID": "s-1", "AO_PROJECT_ID": "p", "PATH": "/opt/ao/bin:/usr/bin", "CLAUDE_CONFIG_DIR": "/account",
		"ANTHROPIC_API_KEY": "", "AO_CODEX_ENDPOINT_BASE_URL": "https://gateway", "CODEX_HOME": "/codex",
	}, false)
	want := map[string]string{
		"HOME": "/home/u", "LANG": "C.UTF-8", "https_proxy": "http://proxy", "ANTHROPIC_API_KEY": "",
		"CLAUDE_CONFIG_DIR": "/account", "AO_CODEX_ENDPOINT_BASE_URL": "https://gateway", "CODEX_HOME": "/codex",
		"PATH": "/usr/bin:/bin:/usr/sbin:/sbin",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("confine = %#v, want %#v", got, want)
	}
}

func TestConfineScratchKeepsNoAccountHomeOrProxy(t *testing.T) {
	environ := []string{
		"HOME=/Users/me", "USER=me", "LANG=en_CA.UTF-8", "LC_ALL=C", "TMPDIR=/tmp/x", "PATH=/opt/bin:/usr/bin",
		"ANTHROPIC_API_KEY=real", "CLAUDE_CODE_OAUTH_TOKEN=real", "CLAUDE_CONFIG_DIR=/Users/me/.claude", "AWS_PROFILE=prod",
		"HTTPS_PROXY=http://proxy", "XDG_CONFIG_HOME=/Users/me/.config", "AO_DATA_DIR=/Users/me/.ao", "GOOGLE_APPLICATION_CREDENTIALS=/k.json",
	}
	got := confineScratch(environ, "/scratch/home", map[string]string{"ANTHROPIC_BASE_URL": "http://127.0.0.1:9", "ANTHROPIC_API_KEY": "stub"}, false)
	want := map[string]string{
		"USER": "me", "LANG": "en_CA.UTF-8", "LC_ALL": "C", "TMPDIR": "/tmp/x", "PATH": "/usr/bin:/bin:/usr/sbin:/sbin",
		"HOME": "/scratch/home", "USERPROFILE": "/scratch/home", "APPDATA": "/scratch/home/AppData/Roaming", "LOCALAPPDATA": "/scratch/home/AppData/Local",
		"XDG_CONFIG_HOME": "/scratch/home/.config", "XDG_DATA_HOME": "/scratch/home/.local/share", "XDG_CACHE_HOME": "/scratch/home/.cache",
		"XDG_STATE_HOME": "/scratch/home/.local/state", "CLAUDE_CONFIG_DIR": "/scratch/home/.claude",
		"NO_PROXY": "127.0.0.1,localhost", "no_proxy": "127.0.0.1,localhost",
		"ANTHROPIC_BASE_URL": "http://127.0.0.1:9", "ANTHROPIC_API_KEY": "stub",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("confineScratch = %v\nwant %v", got, want)
	}
}
