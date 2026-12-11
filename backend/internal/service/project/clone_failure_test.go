package project

import (
	"strings"
	"testing"
)

func TestCloneFailureReasonKeepsGitsCauseWithoutSecrets(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, stderr, want string
	}{
		{
			name:   "ssh without a key",
			stderr: "Cloning into '/home/ao/x'...\ngit@github.com: Permission denied (publickey).\r\nfatal: Could not read from remote repository.\n\nPlease make sure you have the correct access rights\nand the repository exists.\n",
			want:   "git@github.com: Permission denied (publickey).; Could not read from remote repository.",
		},
		{
			name:   "credentials in a URL",
			stderr: "fatal: Authentication failed for 'https://octo:hunter2@example.test/acme/app.git/'\n",
			want:   "Authentication failed for 'https://***@example.test/acme/app.git/'",
		},
		{
			name:   "token",
			stderr: "error: token ghp_abcdefghijklmnopqrstuvwxyz0123 rejected\n",
			want:   "token *** rejected",
		},
		{name: "nothing", stderr: "\n\n", want: ""},
	} {
		if got := cloneFailureReason(tt.stderr); got != tt.want {
			t.Errorf("%s: reason = %q, want %q", tt.name, got, tt.want)
		}
	}
	long := cloneFailureReason("fatal: " + strings.Repeat("x", 1000))
	if n := len([]rune(long)); n != maxCloneReasonRunes {
		t.Fatalf("reason of %d runes, want %d", n, maxCloneReasonRunes)
	}
}

func TestCloneFailedErrorHintsAtTheFix(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		url, stderr, want string
	}{
		{"git@github.com:acme/app.git", "git@github.com: Permission denied (publickey).", "git found no SSH key that github.com accepts"},
		{"ssh://git@git.example.com/acme/app.git", "Host key verification failed.", "The SSH host key of git.example.com is not trusted yet"},
		{"https://github.com/acme/app.git", "fatal: could not read Username for 'https://github.com': terminal prompts disabled", "git has no https credentials for github.com"},
		{"https://github.com/acme/app.git", "remote: Repository not found.", "Check the URL, and that these Git credentials can read the repository."},
	} {
		message := cloneFailedError(tt.url, tt.stderr).Error()
		if !strings.Contains(message, "Could not clone this repository: ") || !strings.Contains(message, tt.want) {
			t.Errorf("cloneFailedError(%q, %q) = %q, want it to contain %q", tt.url, tt.stderr, message, tt.want)
		}
	}
	if message := cloneFailedError("https://github.com/acme/app.git", "").Error(); !strings.Contains(message, genericCloneFailure) {
		t.Errorf("without output the generic message stays: %q", message)
	}
}
