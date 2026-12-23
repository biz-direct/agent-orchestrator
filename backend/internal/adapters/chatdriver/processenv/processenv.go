// Package processenv builds child-process environments shared by Chat drivers.
package processenv

import (
	"os"
	"runtime"
	"slices"
	"sort"
	"strings"
)

// Merge overlays session-specific values on the daemon environment and returns
// the KEY=VALUE form expected by os/exec. Sorting makes launches deterministic
// enough to inspect and compare in tests and process diagnostics.
func Merge(overlay map[string]string) []string {
	return merge(os.Environ(), overlay, runtime.GOOS == "windows")
}

func merge(environ []string, overlay map[string]string, caseInsensitive bool) []string {
	merged := make(map[string]string, len(environ)+len(overlay))
	for _, entry := range environ {
		if key, _, ok := strings.Cut(entry, "="); ok {
			if caseInsensitive {
				key = strings.ToUpper(key)
			}
			merged[key] = entry
		}
	}
	keys := make([]string, 0, len(overlay))
	for key := range overlay {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		if caseInsensitive && strings.EqualFold(keys[i], "PATH") != strings.EqualFold(keys[j], "PATH") {
			return !strings.EqualFold(keys[i], "PATH")
		}
		if caseInsensitive && (keys[i] == "PATH") != (keys[j] == "PATH") {
			return keys[j] == "PATH"
		}
		return keys[i] < keys[j]
	})
	for _, key := range keys {
		value := overlay[key]
		entry := key + "=" + value
		if caseInsensitive {
			key = strings.ToUpper(key)
		}
		merged[key] = entry
	}

	out := make([]string, 0, len(merged))
	for _, entry := range merged {
		out = append(out, entry)
	}
	sort.Strings(out)
	return out
}

// Exact returns env alone, without the daemon environment, in the form Merge
// returns.
func Exact(env map[string]string) []string {
	out := make([]string, 0, len(env))
	for key, value := range env {
		out = append(out, key+"="+value)
	}
	sort.Strings(out)
	return out
}

// Confine keeps only what a provider needs to start, sign in and reach its
// API: the user's identity, locale, temporary and config directories, proxy
// and certificate settings, and provider account variables, from the daemon
// environment with overlay on top. PATH holds only the system directories.
func Confine(overlay map[string]string) map[string]string {
	return confine(os.Environ(), overlay, runtime.GOOS == "windows")
}

var confinedNames = []string{
	"HOME", "USER", "LOGNAME", "USERNAME", "LANG", "LANGUAGE", "TZ", "TMPDIR", "TMP", "TEMP", "XDG_CONFIG_HOME",
	"XDG_DATA_HOME", "XDG_CACHE_HOME", "XDG_STATE_HOME", "XDG_RUNTIME_DIR", "DBUS_SESSION_BUS_ADDRESS",
	"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "ALL_PROXY", "SSL_CERT_FILE", "SSL_CERT_DIR",
	"NODE_EXTRA_CA_CERTS", "GOOGLE_APPLICATION_CREDENTIALS", "GOOGLE_CLOUD_PROJECT", "CLOUD_ML_REGION",
	"SYSTEMROOT", "SYSTEMDRIVE", "WINDIR", "USERPROFILE", "APPDATA", "LOCALAPPDATA", "PROGRAMDATA",
	"PROGRAMFILES", "COMSPEC", "PATHEXT", "HOMEDRIVE", "HOMEPATH",
}

var confinedPrefixes = []string{"LC_", "ANTHROPIC_", "CLAUDE_", "OPENAI_", "AZURE_OPENAI_", "CODEX_", "AO_CODEX_ENDPOINT_", "AWS_", "VERTEX_REGION_"}

func confinedKey(key string, caseInsensitive bool) bool {
	name := key
	if caseInsensitive || strings.HasSuffix(strings.ToLower(key), "_proxy") {
		name = strings.ToUpper(key)
	}
	if name == "PATH" {
		return false
	}
	if slices.Contains(confinedNames, name) {
		return true
	}
	for _, prefix := range confinedPrefixes {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}

func confine(environ []string, overlay map[string]string, caseInsensitive bool) map[string]string {
	out := map[string]string{}
	set := func(key, value string) {
		if caseInsensitive {
			for existing := range out {
				if strings.EqualFold(existing, key) {
					delete(out, existing)
				}
			}
		}
		out[key] = value
	}
	for _, entry := range environ {
		if key, value, ok := strings.Cut(entry, "="); ok && key != "" && confinedKey(key, caseInsensitive) {
			set(key, value)
		}
	}
	keys := make([]string, 0, len(overlay))
	for key := range overlay {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if confinedKey(key, caseInsensitive) {
			set(key, overlay[key])
		}
	}
	set("PATH", systemPATH(out, caseInsensitive))
	return out
}

func systemPATH(env map[string]string, windows bool) string {
	if !windows {
		return "/usr/bin:/bin:/usr/sbin:/sbin"
	}
	root := `C:\Windows`
	for key, value := range env {
		if strings.EqualFold(key, "SYSTEMROOT") && value != "" {
			root = value
		}
	}
	system32 := root + `\System32`
	return strings.Join([]string{system32, root, system32 + `\Wbem`, system32 + `\WindowsPowerShell\v1.0`}, ";")
}

// SplitSession separates per-chat values from the shared provider environment.
func SplitSession(env []string) ([]string, map[string]string) {
	common := make([]string, 0, len(env))
	session := make(map[string]string)
	for _, entry := range env {
		key, value, _ := strings.Cut(entry, "=")
		switch strings.ToUpper(key) {
		case "AO_SESSION_ID", "AO_SESSION", "AO_ISSUE_ID", "AO_RUNTIME_LAUNCH_ID", "AO_BROWSER_CAPABILITY", "AO_PREVIEW_CAPABILITY":
			session[key] = value
		default:
			common = append(common, entry)
		}
	}
	return common, session
}
