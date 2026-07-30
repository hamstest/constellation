package constellation

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"constellation/internal/forge"
)

const leaseRequestMarker = "request"

type worktreeSnapshot struct {
	entries []forge.RegisteredWorktree
	err     error
}

type worktreeSnapshotCache map[string]worktreeSnapshot

func newWorktreeSnapshotCache() worktreeSnapshotCache {
	return worktreeSnapshotCache{}
}

func (c worktreeSnapshotCache) list(repo string) ([]forge.RegisteredWorktree, error) {
	if snapshot, ok := c[repo]; ok {
		return snapshot.entries, snapshot.err
	}
	entries, err := forge.RegisteredWorktrees(repo)
	c[repo] = worktreeSnapshot{entries: entries, err: err}
	return entries, err
}

func leaseMarkerPath(workspace string) string {
	// marker は worktree 内へ置かない。ignored directory でも `git add -A` の pathspec と干渉するため、
	// lease 群と同じ repo 側の管理領域へ branch ごとの sidecar として置く。
	management := filepath.Dir(filepath.Dir(filepath.Clean(workspace)))
	return filepath.Join(management, "leases", filepath.Base(workspace)+"."+leaseRequestMarker)
}

func markRequestLease(workspace, requestID string) error {
	return writeFileAll(leaseMarkerPath(workspace), strings.TrimSpace(requestID)+"\n")
}

func requestLeaseMarker(workspace string) string {
	raw, err := os.ReadFile(leaseMarkerPath(workspace))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(raw))
}

func registeredLease(repo, workspace string) bool {
	if strings.TrimSpace(workspace) == "" || !isLeasedWorktreePath(workspace) {
		return false
	}
	worktrees, err := forge.RegisteredWorktrees(repo)
	if err != nil {
		return false
	}
	for _, worktree := range worktrees {
		if comparablePath(worktree.Path) == comparablePath(workspace) {
			return true
		}
	}
	return false
}

func findRequestLease(repo, requestID string) (string, bool, error) {
	worktrees, err := forge.RegisteredWorktrees(repo)
	if err != nil {
		return "", false, domainError(err)
	}
	workspace, found := findRequestLeaseIn(worktrees, requestID)
	return workspace, found, nil
}

func findRequestLeaseIn(worktrees []forge.RegisteredWorktree, requestID string) (string, bool) {
	for _, worktree := range worktrees {
		if !isLeasedWorktreePath(worktree.Path) {
			continue
		}
		if requestLeaseMarker(worktree.Path) == requestID {
			return worktree.Path, true
		}
	}
	return "", false
}

func pristineWorkspace(repo, workspace, defaultBranch string) bool {
	if !registeredLease(repo, workspace) {
		return false
	}
	_, dirty, ahead, ok := workspaceState(workspace, defaultBranch)
	return ok && !dirty && ahead == 0
}

func requestWorkspace(repo, requestID, preferred, defaultBranch string) (string, bool, error) {
	if pristineWorkspace(repo, preferred, defaultBranch) {
		if marker := requestLeaseMarker(preferred); marker == "" || marker == requestID {
			if err := markRequestLease(preferred, requestID); err != nil {
				return "", false, err
			}
			return preferred, true, nil
		}
	}
	if workspace, found, err := findRequestLease(repo, requestID); err != nil {
		return "", false, err
	} else if found && pristineWorkspace(repo, workspace, defaultBranch) {
		return workspace, true, nil
	}
	result, err := forge.Lease(repo, "")
	if err != nil {
		return "", false, domainError(err)
	}
	if err := markRequestLease(result.Dir, requestID); err != nil {
		return "", false, errors.Join(err, forge.ReturnLease(repo, result.Dir))
	}
	return result.Dir, false, nil
}

func changeUsesRequestLease(repo string, change Change, requestID string) bool {
	worktrees, err := forge.RegisteredWorktrees(repo)
	if err != nil {
		return false
	}
	return changeUsesRequestLeaseIn(worktrees, change, requestID)
}

func changeUsesRequestLeaseIn(worktrees []forge.RegisteredWorktree, change Change, requestID string) bool {
	for _, worktree := range worktrees {
		if worktree.Branch == "refs/heads/"+change.Branch &&
			requestLeaseMarker(worktree.Path) == requestID {
			return true
		}
	}
	return false
}
