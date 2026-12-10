package mcpserver

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Fork rule: agents may edit project instructions, never the global worker or
// orchestrator rules. Neither the agent tool catalog nor the access catalog may
// name those settings.
func TestAgentToolsNeverReachGlobalRules(t *testing.T) {
	for _, dir := range []string{".", filepath.Join("..", "access")} {
		files, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil || len(files) == 0 {
			t.Fatalf("list %s: %v (%d files)", dir, err, len(files))
		}
		for _, file := range files {
			if strings.HasSuffix(file, "_test.go") {
				continue
			}
			raw, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			lower := strings.ToLower(string(raw))
			for _, needle := range []string{"global-worker-rules", "global-orchestrator-rules", "globalworkerrules", "globalorchestratorrules"} {
				if strings.Contains(lower, needle) {
					t.Errorf("%s names %q: agents must not be able to edit global rules", file, needle)
				}
			}
		}
	}
}
