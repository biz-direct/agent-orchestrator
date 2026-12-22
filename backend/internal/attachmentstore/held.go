package attachmentstore

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

// heldDir keeps the uploads of a start that waits (a queued start) past
// UploadTTL: one folder per hold, beside uploadsDir so holding is a hard link.
const heldDir = "attachment-held"

var holdIDShape = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

// HoldUploads keeps uploads for hold until ReleaseHold, however long the start
// waits. ErrUploadNotFound when one is already gone.
func (s *Store) HoldUploads(ctx context.Context, hold string, uploads []string) error {
	if !holdIDShape.MatchString(hold) {
		return errors.Errorf("invalid attachment hold %q", hold)
	}
	if len(uploads) == 0 {
		return nil
	}
	dataRoot, err := s.openDataRoot()
	if err != nil {
		return err
	}
	defer func() { _ = dataRoot.Close() }()
	dir := filepath.Join(heldDir, hold)
	if err := dataRoot.MkdirAll(dir, 0o700); err != nil {
		return errors.Errorf("create attachment hold: %w", err)
	}
	for _, upload := range uploads {
		if ValidateUploadID(upload) != nil {
			return ErrUploadNotFound
		}
		if err := linkOrCopy(ctx, dataRoot, filepath.Join(uploadsDir, upload), dir, upload); err != nil {
			return err
		}
	}
	return nil
}

// RestoreHeldUploads puts hold's uploads back as pending uploads, freshly
// dated so the upload sweep keeps them, for the start that names them.
// ErrUploadNotFound when a held one is gone.
func (s *Store) RestoreHeldUploads(ctx context.Context, hold string, uploads []string) error {
	if !holdIDShape.MatchString(hold) {
		return errors.Errorf("invalid attachment hold %q", hold)
	}
	if len(uploads) == 0 {
		return nil
	}
	dataRoot, err := s.openDataRoot()
	if err != nil {
		return err
	}
	defer func() { _ = dataRoot.Close() }()
	if err := dataRoot.MkdirAll(uploadsDir, 0o700); err != nil {
		return errors.Errorf("open attachment uploads: %w", err)
	}
	now := time.Now()
	for _, upload := range uploads {
		if ValidateUploadID(upload) != nil {
			return ErrUploadNotFound
		}
		pending := filepath.Join(uploadsDir, upload)
		if _, err := dataRoot.Lstat(pending); errors.Is(err, fs.ErrNotExist) {
			if err := linkOrCopy(ctx, dataRoot, filepath.Join(heldDir, hold, upload), uploadsDir, upload); err != nil {
				return err
			}
		} else if err != nil {
			return errors.Errorf("read attachment upload: %w", err)
		}
		if err := dataRoot.Chtimes(pending, now, now); err != nil {
			return errors.Errorf("date attachment upload: %w", err)
		}
	}
	return nil
}

// HeldUploadsPresent reports whether every one of hold's uploads is still
// kept.
func (s *Store) HeldUploadsPresent(hold string, uploads []string) bool {
	if !holdIDShape.MatchString(hold) {
		return false
	}
	dataRoot, err := s.openDataRoot()
	if err != nil {
		return false
	}
	defer func() { _ = dataRoot.Close() }()
	for _, upload := range uploads {
		if ValidateUploadID(upload) != nil {
			return false
		}
		info, err := dataRoot.Lstat(filepath.Join(heldDir, hold, upload))
		if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
			return false
		}
	}
	return true
}

// ReleaseHold removes hold's kept uploads. Unknown holds are fine.
func (s *Store) ReleaseHold(hold string) error {
	if !holdIDShape.MatchString(hold) {
		return errors.Errorf("invalid attachment hold %q", hold)
	}
	dataRoot, err := s.openDataRoot()
	if err != nil {
		return err
	}
	defer func() { _ = dataRoot.Close() }()
	if err := dataRoot.RemoveAll(filepath.Join(heldDir, hold)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return errors.Errorf("release attachment hold: %w", err)
	}
	return nil
}

// ListHolds names every hold kept, with when its folder was last written.
func (s *Store) ListHolds() (map[string]time.Time, error) {
	dataRoot, err := s.openDataRoot()
	if err != nil {
		return nil, err
	}
	defer func() { _ = dataRoot.Close() }()
	dir, err := dataRoot.Open(heldDir)
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]time.Time{}, nil
	}
	if err != nil {
		return nil, errors.Errorf("open attachment holds: %w", err)
	}
	defer func() { _ = dir.Close() }()
	entries, err := dir.ReadDir(-1)
	if err != nil {
		return nil, errors.Errorf("list attachment holds: %w", err)
	}
	holds := make(map[string]time.Time, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() || !holdIDShape.MatchString(entry.Name()) {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		holds[entry.Name()] = info.ModTime()
	}
	return holds, nil
}

func (s *Store) openDataRoot() (*os.Root, error) {
	if s.dataDir == "" {
		return nil, errors.New("attachment data directory is empty")
	}
	if err := os.MkdirAll(s.dataDir, 0o750); err != nil {
		return nil, err
	}
	return os.OpenRoot(s.dataDir)
}

// linkOrCopy makes dir/name the same file as source: a hard link, or a
// streamed copy where the data directory cannot link.
func linkOrCopy(ctx context.Context, dataRoot *os.Root, source, dir, name string) error {
	file, info, err := openRegularFile(ctx, dataRoot, source, noLimit)
	if errors.Is(err, fs.ErrNotExist) {
		return ErrUploadNotFound
	}
	if err != nil {
		return errors.Errorf("open attachment upload: %w", err)
	}
	defer func() { _ = file.Close() }()
	if info.Size() == 0 {
		return ErrEmpty
	}
	target := filepath.Join(dir, name)
	linkErr := dataRoot.Link(source, target)
	if linkErr == nil || errors.Is(linkErr, fs.ErrExist) {
		return nil
	}
	dirRoot, err := dataRoot.OpenRoot(dir)
	if err != nil {
		return errors.Errorf("open attachment folder: %w", err)
	}
	defer func() { _ = dirRoot.Close() }()
	if err := writeReaderAtomicRoot(ctx, dirRoot, ".", name, file, false, noLimit); err != nil && !errors.Is(err, fs.ErrExist) {
		return errors.Errorf("copy attachment upload: %w", err)
	}
	return nil
}
