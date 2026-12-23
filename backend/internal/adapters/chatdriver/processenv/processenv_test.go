package processenv

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestMergeInheritsDaemonEnvironmentAndAppliesOverlay(t *testing.T) {
	// Windows has prefix-related names such as PROGRAMFILES and PROGRAMFILES(X86).
	t.Setenv("AO_PROCESSENV", "prefix")
	t.Setenv("AO_PROCESSENV(X86)", "related")
	t.Setenv("AO_PROCESSENV_INHERITED", "parent")
	t.Setenv("AO_PROCESSENV_REPLACED", "old")

	got := Merge(map[string]string{
		"AO_PROCESSENV_REPLACED": "new",
		"AO_PROCESSENV_SESSION":  "session",
	})
	if !slices.IsSorted(got) {
		t.Fatalf("environment is not sorted: %v", got)
	}
	want := map[string]string{
		"AO_PROCESSENV_INHERITED": "parent",
		"AO_PROCESSENV_REPLACED":  "new",
		"AO_PROCESSENV_SESSION":   "session",
	}
	for _, entry := range got {
		key, value, ok := strings.Cut(entry, "=")
		if ok {
			if expected, exists := want[key]; exists {
				if value != expected {
					t.Fatalf("%s = %q, want %q", key, value, expected)
				}
				delete(want, key)
			}
		}
	}
	if len(want) != 0 {
		t.Fatalf("missing environment values: %v", want)
	}
}

func TestMergeWindowsExactPATHWinsConflictingOverlaySpelling(t *testing.T) {
	for range 1000 {
		got := merge(
			[]string{"Path=inherited"},
			map[string]string{"Path": "project", "PATH": "ao-pinned"},
			true,
		)
		var paths []string
		for _, entry := range got {
			key, _, _ := strings.Cut(entry, "=")
			if strings.EqualFold(key, "PATH") {
				paths = append(paths, entry)
			}
		}
		if !slices.Equal(paths, []string{"PATH=ao-pinned"}) {
			t.Fatalf("PATH entries = %v, want protected AO PATH", paths)
		}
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
	if exact := Exact(map[string]string{"B": "2", "A": "1"}); !slices.Equal(exact, []string{"A=1", "B=2"}) {
		t.Fatalf("Exact = %v", exact)
	}
}
