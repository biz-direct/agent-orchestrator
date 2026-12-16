//go:build unix

package smartrouting

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestLoadRefusesFIFO(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, PolicyPath)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := Load(t.Context(), root)
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "regular file") {
			t.Fatalf("Load error = %v, want regular file refusal", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("loading a FIFO blocked")
	}
}
