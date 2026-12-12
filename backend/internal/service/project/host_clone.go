package project

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
)

// RemoveCloneResult is what removing a worker host's copy of a project did.
type RemoveCloneResult struct {
	ProjectID     domain.ProjectID `json:"projectId"`
	Unregistered  bool             `json:"unregistered"`
	RemovedFolder bool             `json:"removedFolder"`
}

// RemoveClone removes a project a controller cloned on this worker host, and
// its folder, so the next spawn clones the controller's current origin.
// folder is the clone's own folder (the repository sits inside it). A project
// registered anywhere else, or another project inside folder, is refused, so
// a project the user added on this computer is never removed. Callers check
// for live sessions first; Remove stops any that are left.
func (m *Service) RemoveClone(ctx context.Context, id domain.ProjectID, folder string) (RemoveCloneResult, error) {
	if err := validateProjectID(id); err != nil {
		return RemoveCloneResult{}, err
	}
	dir, err := normalizePath(folder)
	if err != nil {
		return RemoveCloneResult{}, err
	}
	if err := validateRepositorySetupPathSafety(dir); err != nil {
		return RemoveCloneResult{}, err
	}
	m.addMu.Lock()
	defer m.addMu.Unlock()

	result := RemoveCloneResult{ProjectID: id}
	row, ok, err := m.store.GetProject(ctx, string(id))
	if err != nil {
		return result, apierr.Internal("PROJECT_REMOVE_FAILED", "Failed to remove project")
	}
	registered := ok && row.ArchivedAt.IsZero()
	if registered && !pathInside(dir, row.Path) {
		return result, apierr.Conflict("HOST_PROJECT_NOT_MANAGED",
			"Project "+string(id)+" is at "+row.Path+", not in "+folder+", so it was not cloned for a worker host and is left as is",
			map[string]any{"projectId": string(id), "path": row.Path})
	}
	active, err := m.store.ListProjects(ctx)
	if err != nil {
		return result, apierr.Internal("PROJECT_REMOVE_FAILED", "Failed to remove project")
	}
	for _, other := range active {
		if other.ID != string(id) && pathInside(dir, other.Path) {
			return result, apierr.Conflict("HOST_PROJECT_FOLDER_IN_USE",
				"Project "+other.ID+" is also in "+folder+", so the folder is left as is",
				map[string]any{"projectId": string(id), "otherProjectId": other.ID})
		}
	}
	if registered {
		if _, err := m.Remove(ctx, id); err != nil {
			return result, err
		}
		result.Unregistered = true
	}
	info, err := os.Lstat(dir)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return result, nil
	case err != nil:
		return result, apierr.Internal("HOST_PROJECT_FOLDER_REMOVE_FAILED", "Could not inspect "+folder)
	case !info.IsDir() || info.Mode()&os.ModeSymlink != 0:
		return result, apierr.Conflict("HOST_PROJECT_FOLDER_IN_USE", folder+" is not a folder, so it is left as is", map[string]any{"projectId": string(id)})
	}
	if err := os.RemoveAll(dir); err != nil {
		m.logger.Warn("project: remove host clone folder", "path", dir, "error", err)
		return result, apierr.Internal("HOST_PROJECT_FOLDER_REMOVE_FAILED", "The project was removed, but its folder "+folder+" could not be deleted; try again")
	}
	result.RemovedFolder = true
	return result, nil
}

func pathInside(dir, path string) bool {
	rel, err := filepath.Rel(comparablePath(dir), comparablePath(path))
	return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}
