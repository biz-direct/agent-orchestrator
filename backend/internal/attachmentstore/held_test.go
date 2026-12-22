package attachmentstore

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A queued start keeps its uploads past the upload sweep and puts them back
// for the start; a hold whose files are gone says so.
func TestHeldUploadsOutliveTheUploadAndComeBack(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	s := New(dataDir)
	upload, _, err := s.Upload(ctx, strings.NewReader("file bytes"))
	if err != nil {
		t.Fatalf("Upload: %v", err)
	}
	if err := s.HoldUploads(ctx, "qs-1", []string{upload}); err != nil {
		t.Fatalf("HoldUploads: %v", err)
	}
	// The upload sweep removed the pending upload while the start waited.
	if err := os.Remove(filepath.Join(dataDir, uploadsDir, upload)); err != nil {
		t.Fatal(err)
	}
	if !s.HeldUploadsPresent("qs-1", []string{upload}) {
		t.Fatal("the held copy went with the upload")
	}
	if err := s.RestoreHeldUploads(ctx, "qs-1", []string{upload}); err != nil {
		t.Fatalf("RestoreHeldUploads: %v", err)
	}
	f, _, err := s.OpenUpload(ctx, upload)
	if err != nil {
		t.Fatalf("OpenUpload after restore: %v", err)
	}
	got, _ := io.ReadAll(f)
	_ = f.Close()
	if string(got) != "file bytes" {
		t.Fatalf("restored upload = %q", got)
	}
	if err := s.ReleaseHold("qs-1"); err != nil {
		t.Fatalf("ReleaseHold: %v", err)
	}
	if s.HeldUploadsPresent("qs-1", []string{upload}) {
		t.Fatal("released hold still present")
	}
	if err := s.ReleaseHold("qs-unknown"); err != nil {
		t.Fatalf("ReleaseHold of an unknown hold: %v", err)
	}
}

func TestHoldUploadsRefusesMissingOrBadInput(t *testing.T) {
	ctx := context.Background()
	s := New(t.TempDir())
	if err := s.HoldUploads(ctx, "qs-1", []string{uploadPrefix + "0123456789abcdef0123456789abcdef"}); !errors.Is(err, ErrUploadNotFound) {
		t.Fatalf("missing upload: err = %v", err)
	}
	if err := s.HoldUploads(ctx, "../escape", []string{"x"}); err == nil {
		t.Fatal("a hold id outside its folder was accepted")
	}
	if err := s.HoldUploads(ctx, "qs-2", []string{"../../etc/passwd"}); !errors.Is(err, ErrUploadNotFound) {
		t.Fatalf("bad upload id: err = %v", err)
	}
	if s.HeldUploadsPresent("qs-3", []string{"../x"}) {
		t.Fatal("a bad upload id counts as present")
	}
}

// ListHolds names each kept hold with when it was written; files outside a
// hold's folder are not holds.
func TestListHoldsNamesEachHold(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	s := New(dataDir)
	if holds, err := s.ListHolds(); err != nil || len(holds) != 0 {
		t.Fatalf("no holds yet: %v, %v", holds, err)
	}
	upload, _, err := s.Upload(ctx, strings.NewReader("file bytes"))
	if err != nil {
		t.Fatal(err)
	}
	for _, hold := range []string{"qs-1", "qs-2"} {
		if err := s.HoldUploads(ctx, hold, []string{upload}); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dataDir, heldDir, "stray"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	holds, err := s.ListHolds()
	if err != nil || len(holds) != 2 || holds["qs-1"].IsZero() || holds["qs-2"].IsZero() {
		t.Fatalf("holds = %v, err = %v", holds, err)
	}
	if err := s.ReleaseHold("qs-1"); err != nil {
		t.Fatal(err)
	}
	if holds, _ := s.ListHolds(); len(holds) != 1 {
		t.Fatalf("after release: %v", holds)
	}
}
