package project

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	aoprocess "github.com/aoagents/agent-orchestrator/backend/internal/process"
)

// RemoveCloneInput names a controller's clone on this worker host. Folder is
// the clone's own folder (the repository sits inside it); BranchSessions maps
// a branch to the sessions that worked on it, to name them in a refusal.
type RemoveCloneInput struct {
	ProjectID      domain.ProjectID
	Folder         string
	BranchSessions map[string][]string
}

// UnpushedBranch is a branch of a clone with commits no remote has, or one
// that could not be checked.
type UnpushedBranch struct {
	Branch   string   `json:"branch"`
	Reason   string   `json:"reason"`
	Sessions []string `json:"sessions,omitempty"`
}

// RemoveCloneResult is what removing a worker host's copy of a project did.
type RemoveCloneResult struct {
	ProjectID     domain.ProjectID `json:"projectId"`
	Unregistered  bool             `json:"unregistered"`
	RemovedFolder bool             `json:"removedFolder"`
}

// RemoveClone removes a project a controller cloned on this worker host, and
// its folder, so the next spawn clones the controller's current origin. A
// project registered anywhere else, or another project inside the folder, is
// refused, so a project the user added on this computer is never removed. So
// is a clone with a branch whose commits no remote has, such as an ended
// worker's unpushed branch, since deleting the clone would lose it. Callers
// check for live sessions first; Remove stops any that are left.
func (m *Service) RemoveClone(ctx context.Context, in RemoveCloneInput) (RemoveCloneResult, error) {
	id, folder := in.ProjectID, in.Folder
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
	if unpushed := unpushedBranches(ctx, dir, in.BranchSessions); len(unpushed) > 0 {
		names := make([]string, len(unpushed))
		for i, branch := range unpushed {
			names[i] = branch.Branch
			if len(branch.Sessions) > 0 {
				names[i] += " (" + strings.Join(branch.Sessions, ", ") + ")"
			}
		}
		return result, apierr.Conflict("HOST_PROJECT_HAS_UNPUSHED_BRANCHES",
			"The copy of project "+string(id)+" has branches with commits that are on no remote, which removing it would lose: "+strings.Join(names, ", "),
			map[string]any{"projectId": string(id), "branches": unpushed})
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

// unpushedBranches lists the local branches, in each repository directly
// inside dir, that hold commits no remote has, or that git could not check.
func unpushedBranches(ctx context.Context, dir string, sessions map[string][]string) []UnpushedBranch {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []UnpushedBranch
	for _, entry := range entries {
		repo := filepath.Join(dir, entry.Name())
		if !entry.IsDir() {
			continue
		}
		if _, err := os.Stat(filepath.Join(repo, ".git")); err != nil {
			continue
		}
		refs, err := aoprocess.CommandContext(ctx, "git", "-C", repo, "for-each-ref", "--format=%(refname)", "refs/heads/").Output()
		if err != nil {
			out = append(out, UnpushedBranch{Branch: entry.Name(), Reason: "could not list its branches"})
			continue
		}
		for _, ref := range strings.Fields(string(refs)) {
			branch := strings.TrimPrefix(ref, "refs/heads/")
			count, err := aoprocess.CommandContext(ctx, "git", "-C", repo, "rev-list", "--count", ref, "--not", "--remotes").Output()
			switch n := strings.TrimSpace(string(count)); {
			case err != nil:
				out = append(out, UnpushedBranch{Branch: branch, Reason: "could not check it for commits on no remote", Sessions: sessions[branch]})
			case n != "0":
				out = append(out, UnpushedBranch{Branch: branch, Reason: n + " commits on no remote", Sessions: sessions[branch]})
			}
		}
	}
	return out
}
