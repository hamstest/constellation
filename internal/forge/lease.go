package forge

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// RegisteredWorktree is one entry from `git worktree list --porcelain`.
type RegisteredWorktree struct {
	Path     string
	HeadSha  string
	Branch   string // "refs/heads/<name>", empty if detached
	Detached bool
	Prunable bool
}

func comparablePath(path string) string {
	absolute, err := filepath.Abs(path)
	if err != nil {
		absolute = path
	}
	absolute = filepath.Clean(absolute)
	if runtime.GOOS == "windows" {
		return strings.ToLower(absolute)
	}
	return absolute
}

func canonicalPath(path string) string {
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return comparablePath(path)
	}
	return comparablePath(real)
}

func samePath(a, b string) bool {
	return canonicalPath(a) == canonicalPath(b)
}

// parseWorktreeList parses the NUL-delimited output of
// `git worktree list --porcelain -z` (ported from the pre-C1 workspace.ts).
func parseWorktreeList(output string) []RegisteredWorktree {
	var worktrees []RegisteredWorktree
	var current *RegisteredWorktree

	finish := func() {
		if current != nil {
			worktrees = append(worktrees, *current)
		}
		current = nil
	}

	for _, field := range strings.Split(output, "\x00") {
		if field == "" {
			finish()
			continue
		}
		sep := strings.Index(field, " ")
		key := field
		value := ""
		if sep != -1 {
			key = field[:sep]
			value = field[sep+1:]
		}
		if key == "worktree" {
			finish()
			current = &RegisteredWorktree{Path: value}
			continue
		}
		if current == nil {
			continue
		}
		switch key {
		case "HEAD":
			current.HeadSha = value
		case "branch":
			current.Branch = value
		case "detached":
			current.Detached = true
		case "prunable":
			current.Prunable = true
		}
	}
	finish()
	return worktrees
}

// RegisteredWorktrees lists the repository's git worktrees(読み取りのみ)。
func RegisteredWorktrees(repo string) ([]RegisteredWorktree, error) { return registeredWorktrees(repo) }

func registeredWorktrees(repo string) ([]RegisteredWorktree, error) {
	result, err := Git(repo, []string{"worktree", "list", "--porcelain", "-z"})
	if err != nil {
		return nil, err
	}
	return parseWorktreeList(result.Stdout), nil
}

func findRegisteredWorktree(repo, dir string) (RegisteredWorktree, bool, error) {
	worktrees, err := registeredWorktrees(repo)
	if err != nil {
		return RegisteredWorktree{}, false, err
	}
	for _, wt := range worktrees {
		if samePath(wt.Path, dir) {
			return wt, true, nil
		}
	}
	return RegisteredWorktree{}, false, nil
}

func findWorktreeForBranch(repo, branch string) (string, bool, error) {
	worktrees, err := registeredWorktrees(repo)
	if err != nil {
		return "", false, err
	}
	for _, wt := range worktrees {
		if wt.Branch == "refs/heads/"+branch {
			return wt.Path, true, nil
		}
	}
	return "", false, nil
}

func commonGitDirectory(directory string) (string, error) {
	result, err := Git(directory, []string{"rev-parse", "--git-common-dir"})
	if err != nil {
		return "", err
	}
	common := strings.TrimSpace(result.Stdout)
	return canonicalPath(resolvePath(directory, common)), nil
}

var leaseBranchPattern = regexp.MustCompile(`^c-(\d+)$`)

const setupTimeout = 10 * time.Minute

func nextLeaseBranch(repo string) (string, error) {
	result, err := Git(repo, []string{"for-each-ref", "--format=%(refname:short)", "refs/heads/c-*"})
	if err != nil {
		return "", err
	}
	max := 0
	for _, line := range strings.Split(result.Stdout, "\n") {
		if match := leaseBranchPattern.FindStringSubmatch(strings.TrimSpace(line)); match != nil {
			if n, err := strconv.Atoi(match[1]); err == nil && n > max {
				max = n
			}
		}
	}
	return fmt.Sprintf("c-%04d", max+1), nil
}

// LeaseResult is the outcome of Lease.
type LeaseResult struct {
	Dir    string
	Branch string
}

// Lease creates a new branch + worktree from default_branch's tip.
func Lease(repo string, branch string) (*LeaseResult, error) {
	config, err := LoadConfig(repo)
	if err != nil {
		return nil, err
	}
	root, err := repoRoot(repo)
	if err != nil {
		return nil, err
	}
	if branch == "" {
		branch, err = nextLeaseBranch(repo)
		if err != nil {
			return nil, err
		}
	}
	if strings.Contains(branch, "/") {
		return nil, newError("lease", "ブランチ名に / は使用できません: "+branch)
	}
	if _, ok := RefSHA(repo, "refs/heads/"+branch); ok {
		return nil, newError("lease", "ブランチが既に存在します: "+branch)
	}
	parent := filepath.Join(root, ".constellation", "worktrees")
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return nil, err
	}
	dir := filepath.Join(parent, branch)
	if _, err := Git(repo, []string{"worktree", "add", "-b", branch, dir, "refs/heads/" + config.DefaultBranch}); err != nil {
		return nil, err
	}
	if config.Setup != nil {
		stdout, stderr, exit := runShellTimeout(dir, *config.Setup, setupTimeout)
		if exit != 0 {
			tail := OutputTail(stdout, stderr)
			msg := fmt.Sprintf("setup command failed (exit %d)", exit)
			if tail != "" {
				msg += ":\n" + tail
			}
			if err := ReturnLease(repo, dir); err != nil {
				msg += "\nworktree cleanup failed: " + err.Error()
			}
			return nil, newError("lease", msg)
		}
	}
	return &LeaseResult{Dir: dir, Branch: branch}, nil
}

// ReturnLease returns a worktree. The branch and its Change record survive.
func ReturnLease(repo, dir string) error {
	_, ok, err := findRegisteredWorktree(repo, dir)
	if err != nil {
		return err
	}
	if !ok {
		return newError("lease", "対象リポジトリに登録された worktree ではありません: "+dir)
	}
	dirCommon, dirErr := commonGitDirectory(dir)
	if dirErr != nil {
		dirCommon = ""
	}
	repoCommon, err := commonGitDirectory(repo)
	if err != nil {
		return err
	}
	if dirCommon != repoCommon {
		return newError("lease", "worktree の git 管理元が対象リポジトリと一致しません: "+dir)
	}
	if _, err := Git(repo, []string{"worktree", "remove", "--force", dir}); err != nil {
		_ = os.RemoveAll(dir)
		if _, err := Git(repo, []string{"worktree", "prune", "--expire", "now"}); err != nil {
			return err
		}
		if _, stillOk, err := findRegisteredWorktree(repo, dir); err != nil {
			return err
		} else if stillOk {
			return newError("lease", "worktree 登録を削除できません: "+dir)
		}
	}
	return nil
}

// CollectResult is the outcome of Collect.
type CollectResult struct {
	Committed  bool
	Sha        string
	ResetCount int
}

// Collect folds all of the agent's changes in dir, excluding orchestrator
// paths, into a single commit (ported from the pre-C1 workspace.ts
// collectChanges; the "round" concept was dropped).
func Collect(repo, dir, message string) (CollectResult, error) {
	config, err := LoadConfig(repo)
	if err != nil {
		return CollectResult{}, err
	}
	if _, ok, err := findRegisteredWorktree(repo, dir); err != nil {
		return CollectResult{}, err
	} else if !ok {
		return CollectResult{}, newError("collect", "対象リポジトリに登録された worktree ではありません: "+dir)
	}

	headBeforeResult, err := Git(dir, []string{"rev-parse", "HEAD"})
	if err != nil {
		return CollectResult{}, err
	}
	headBefore := strings.TrimSpace(headBeforeResult.Stdout)

	baseResult, err := Git(dir, []string{"merge-base", "refs/heads/" + config.DefaultBranch, "HEAD"})
	if err != nil {
		return CollectResult{}, err
	}
	base := strings.TrimSpace(baseResult.Stdout)

	countResult, err := Git(dir, []string{"rev-list", "--count", base + "..HEAD"})
	if err != nil {
		return CollectResult{}, err
	}
	resetCount, err := strconv.Atoi(strings.TrimSpace(countResult.Stdout))
	if err != nil {
		return CollectResult{}, err
	}
	if resetCount > 0 {
		// エージェント commit は許可し、resetCount を情報として残したうえで 1 コミットへまとめる。
		if _, err := Git(dir, []string{"reset", "--soft", base}); err != nil {
			return CollectResult{}, err
		}
	}

	// soft reset 前からのステージも含め、一度外して除外規則を機械的に適用し直す。
	if _, err := Git(dir, []string{"reset"}); err != nil {
		return CollectResult{}, err
	}
	addArgs := []string{"add", "-A", "--", "."}
	for _, path := range DefaultCollectExclude {
		addArgs = append(addArgs, ":(exclude)"+path)
	}
	for _, path := range config.CollectExclude {
		addArgs = append(addArgs, ":(exclude)"+path)
	}
	if _, err := Git(dir, addArgs); err != nil {
		return CollectResult{}, err
	}

	staged, err := GitAccept(dir, []string{"diff", "--cached", "--quiet"}, []int{0, 1})
	if err != nil {
		return CollectResult{}, err
	}
	if staged.ExitCode == 0 {
		if _, err := Git(dir, []string{"reset", "--soft", headBefore}); err != nil {
			return CollectResult{}, err
		}
		return CollectResult{Committed: false}, nil
	}

	if message == "" {
		message = "collect"
	}
	commitArgs := []string{
		"-c", "user.name=forge-agent",
		"-c", "user.email=agent@constellation.local",
		"-c", "commit.gpgsign=false",
		"commit", "-m", message,
	}
	if _, err := Git(dir, commitArgs); err != nil {
		return CollectResult{}, err
	}
	shaResult, err := Git(dir, []string{"rev-parse", "HEAD"})
	if err != nil {
		return CollectResult{}, err
	}
	sha := strings.TrimSpace(shaResult.Stdout)
	// A correction resume reuses the original worktree and Change branch.
	// Fix the next patchset as part of collection so reviews/verify always
	// refer to the newly collected immutable snapshot.
	branchResult, branchErr := GitAccept(dir, []string{"symbolic-ref", "--quiet", "--short", "HEAD"}, []int{0, 1})
	if branchErr == nil && branchResult.ExitCode == 0 {
		branch := strings.TrimSpace(branchResult.Stdout)
		if changes, listErr := ListChanges(repo); listErr == nil {
			for index := range changes {
				change := &changes[index]
				if change.Status == "open" && change.Branch == branch {
					if _, fixErr := ensureCurrentPs(repo, change); fixErr != nil {
						return CollectResult{}, fixErr
					}
				}
			}
		}
	}
	return CollectResult{Committed: true, Sha: sha, ResetCount: resetCount}, nil
}
