package forge

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// ReviewRecord is one review entry on a Change.
type ReviewRecord struct {
	Ps      int     `json:"ps"`
	By      string  `json:"by"`
	Kind    string  `json:"kind"` // "human" | "operator" | "agent"
	Verdict string  `json:"verdict"`
	Notes   *string `json:"notes,omitempty"`
}

// UnmarshalJSON is tolerant of records written before kind existed.
func (r *ReviewRecord) UnmarshalJSON(raw []byte) error {
	type reviewAlias ReviewRecord
	var value reviewAlias
	if err := json.Unmarshal(raw, &value); err != nil {
		return err
	}
	if value.Kind == "" {
		value.Kind = "human"
	}
	*r = ReviewRecord(value)
	return nil
}

func isReviewKind(kind string) bool {
	return kind == "human" || kind == "operator" || kind == "agent"
}

// VerifyRecord is one verify entry on a Change.
type VerifyRecord struct {
	Ps      int    `json:"ps"`
	Command string `json:"command"`
	Ok      bool   `json:"ok"`
	Exit    int    `json:"exit"`
	Tail    string `json:"tail"`
}

// ChangeMeta is a Change's meta.json.
type ChangeMeta struct {
	ID           string         `json:"id"`
	Number       int            `json:"number"`
	Title        string         `json:"title"`
	Branch       string         `json:"branch"`
	Status       string         `json:"status"` // "open" | "merged" | "abandoned"
	Level        Level          `json:"level"`
	Task         *string        `json:"task,omitempty"`
	Reviews      []ReviewRecord `json:"reviews"`
	Verify       []VerifyRecord `json:"verify"`
	MergedCommit *string        `json:"merged_commit,omitempty"`
}

const ChangesPrefix = "refs/constellation/changes"

func metaRef(n int) string  { return fmt.Sprintf("%s/%d/meta", ChangesPrefix, n) }
func psRef(n, k int) string { return fmt.Sprintf("%s/%d/ps/%d", ChangesPrefix, n, k) }

func changeID(n int) string { return fmt.Sprintf("CH-%06d", n) }

var changeIDPattern = regexp.MustCompile(`^(?:CH-)?(\d+)$`)

func parseChangeNumber(ref string) (int, error) {
	bare := ref
	if idx := strings.LastIndex(ref, ":"); idx != -1 {
		bare = ref[idx+1:]
	}
	match := changeIDPattern.FindStringSubmatch(strings.TrimSpace(bare))
	if match == nil {
		return 0, newError("change", "Change ID を解釈できません: "+ref)
	}
	n, err := strconv.Atoi(match[1])
	if err != nil {
		return 0, newError("change", "Change ID を解釈できません: "+ref)
	}
	return n, nil
}

func saveChangeMeta(repo string, meta *ChangeMeta, message string, mustCreate bool) error {
	pretty, err := toJSONPretty(meta)
	if err != nil {
		return err
	}
	return writeRefFile(repo, metaRef(meta.Number), "meta.json", pretty+"\n", message, mustCreate)
}

// LoadChange loads a Change by ref (a bare number, "CH-0001", or something
// ending in ":CH-0001").
func LoadChange(repo, ref string) (*ChangeMeta, error) {
	n, err := parseChangeNumber(ref)
	if err != nil {
		return nil, err
	}
	return loadChangeByNumber(repo, n)
}

func loadChangeByNumber(repo string, n int) (*ChangeMeta, error) {
	raw, ok, err := readRefFile(repo, metaRef(n), "meta.json")
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, newError("change", "Change がありません: "+changeID(n))
	}
	return parseChangeMeta(raw)
}

func parseChangeMeta(raw string) (*ChangeMeta, error) {
	var meta ChangeMeta
	if err := json.Unmarshal([]byte(raw), &meta); err != nil {
		return nil, err
	}
	return &meta, nil
}

// ListChanges returns all Changes ordered by number.
func ListChanges(repo string) ([]ChangeMeta, error) {
	numbers, err := refNumbers(repo, ChangesPrefix)
	if err != nil {
		return nil, err
	}
	objects := make([]string, len(numbers))
	for i, n := range numbers {
		objects[i] = metaRef(n) + ":meta.json"
	}
	entries, err := readObjectsBatch(repo, objects)
	if err != nil {
		return nil, err
	}
	metas := make([]ChangeMeta, 0, len(numbers))
	for i, n := range numbers {
		var meta *ChangeMeta
		if entries[i].Missing || entries[i].Type != "blob" {
			// Preserve the single-read path's distinction between a missing
			// meta ref, a missing meta.json file, and a non-blob path.
			meta, err = loadChangeByNumber(repo, n)
		} else {
			meta, err = parseChangeMeta(entries[i].Content)
		}
		if err != nil {
			return nil, err
		}
		metas = append(metas, *meta)
	}
	return metas, nil
}

func branchSha(repo, branch string) (string, error) {
	sha, ok := RefSHA(repo, "refs/heads/"+branch)
	if !ok {
		return "", newError("change", "ブランチがありません: "+branch)
	}
	return sha, nil
}

type PatchsetPointer struct {
	Ps  int    `json:"ps"`
	Sha string `json:"sha"`
}

// CurrentPatchset derives the latest fixed patchset from the Change refs.
func CurrentPatchset(repo string, n int) (PatchsetPointer, error) {
	result, err := Git(repo, []string{"for-each-ref", "--format=%(refname) %(objectname)", fmt.Sprintf("%s/%d/ps", ChangesPrefix, n)})
	if err != nil {
		return PatchsetPointer{}, err
	}
	var best PatchsetPointer
	found := false
	for _, line := range strings.Split(result.Stdout, "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) != 2 {
			continue
		}
		name, sha := fields[0], fields[1]
		segments := strings.Split(name, "/")
		k, err := strconv.Atoi(segments[len(segments)-1])
		if err != nil {
			continue
		}
		if !found || k > best.Ps {
			best = PatchsetPointer{Ps: k, Sha: sha}
			found = true
		}
	}
	if !found {
		return PatchsetPointer{}, newError("change", "patchset がありません: "+changeID(n))
	}
	return best, nil
}

func psSha(repo string, n, k int) (string, error) {
	sha, ok := RefSHA(repo, psRef(n, k))
	if !ok {
		return "", newError("change", fmt.Sprintf("patchset がありません: %s ps%d", changeID(n), k))
	}
	return sha, nil
}

// CreateChangeOptions are the parameters to CreateChange.
type CreateChangeOptions struct {
	Branch string
	Title  *string
	Task   *string
	Level  *string
}

// CreateChange creates a new Change with ps/1 fixed at branch's current tip.
func CreateChange(repo string, opts CreateChangeOptions) (*ChangeMeta, error) {
	config, err := LoadConfig(repo)
	if err != nil {
		return nil, err
	}
	if opts.Branch == config.DefaultBranch {
		return nil, newError("change", "default_branch から Change は作れません")
	}
	if opts.Level != nil && !isLevel(*opts.Level) {
		return nil, newError("change", "保護水準が不正です: "+*opts.Level+"(S / A / B / C)")
	}
	tip, err := branchSha(repo, opts.Branch)
	if err != nil {
		return nil, err
	}
	aheadResult, err := Git(repo, []string{"rev-list", "--count", "refs/heads/" + config.DefaultBranch + ".." + tip})
	if err != nil {
		return nil, err
	}
	ahead, err := strconv.Atoi(strings.TrimSpace(aheadResult.Stdout))
	if err != nil {
		return nil, err
	}
	if ahead == 0 {
		return nil, newError("change", fmt.Sprintf("ブランチ %s に default_branch より先のコミットがありません(先に collect してください)", opts.Branch))
	}
	title := ""
	if opts.Title != nil {
		title = *opts.Title
	} else {
		subjectResult, err := Git(repo, []string{"log", "-1", "--format=%s", tip})
		if err != nil {
			return nil, err
		}
		title = strings.TrimSpace(subjectResult.Stdout)
	}

	level := "A"
	if opts.Level != nil {
		level = *opts.Level
	}

	for attempt := 0; attempt < 5; attempt++ {
		n, err := nextRefNumber(repo, ChangesPrefix)
		if err != nil {
			return nil, err
		}
		meta := &ChangeMeta{
			ID:      changeID(n),
			Number:  n,
			Title:   title,
			Branch:  opts.Branch,
			Status:  "open",
			Level:   level,
			Task:    opts.Task,
			Reviews: []ReviewRecord{},
			Verify:  []VerifyRecord{},
		}
		err = saveChangeMeta(repo, meta, "change new: "+meta.ID, true)
		if err != nil {
			if _, ok := RefSHA(repo, metaRef(n)); ok {
				continue // 採番衝突は再試行
			}
			return nil, err
		}
		if _, err := Git(repo, []string{"update-ref", psRef(n, 1), tip, ""}); err != nil {
			return nil, err
		}
		return meta, nil
	}
	return nil, newError("change", "Change の採番に失敗しました(連続衝突)")
}

func requireOpen(meta *ChangeMeta, operation string) error {
	if meta.Status != "open" {
		return newError("change", fmt.Sprintf("open ではない Change は %s できません: %s (%s)", operation, meta.ID, meta.Status))
	}
	return nil
}

// ensureCurrentPs fixes a new patchset if branch's tip has moved past the
// latest recorded one.
func ensureCurrentPs(repo string, meta *ChangeMeta) (PatchsetPointer, error) {
	tip, err := branchSha(repo, meta.Branch)
	if err != nil {
		return PatchsetPointer{}, err
	}
	latest, err := CurrentPatchset(repo, meta.Number)
	if err != nil {
		return PatchsetPointer{}, err
	}
	if latest.Sha == tip {
		return latest, nil
	}
	next := latest.Ps + 1
	if _, err := Git(repo, []string{"update-ref", psRef(meta.Number, next), tip, ""}); err != nil {
		return PatchsetPointer{}, err
	}
	return PatchsetPointer{Ps: next, Sha: tip}, nil
}

// RecordReviewOptions are the parameters to RecordReview.
type RecordReviewOptions struct {
	Verdict   string // "pass" | "fail" | "needs_fix"
	By        string
	Kind      string // "human" | "operator" | "agent", defaults to "human"
	NotesFile string // optional path
}

// RecordReview appends a review record, fixing a new patchset first if
// branch has moved.
func RecordReview(repo, ref string, opts RecordReviewOptions) (*ChangeMeta, int, error) {
	meta, err := LoadChange(repo, ref)
	if err != nil {
		return nil, 0, err
	}
	if err := requireOpen(meta, "review"); err != nil {
		return nil, 0, err
	}
	current, err := ensureCurrentPs(repo, meta)
	if err != nil {
		return nil, 0, err
	}
	var notes *string
	if opts.NotesFile != "" {
		data, err := os.ReadFile(opts.NotesFile)
		if err != nil {
			return nil, 0, err
		}
		tail := OutputTail(string(data), "")
		notes = &tail
	}
	kind := opts.Kind
	if kind == "" {
		kind = "human"
	}
	if !isReviewKind(kind) {
		return nil, 0, newError("review", "review kind が不正です: "+kind+"(human / operator / agent)")
	}
	if opts.Verdict != "pass" && opts.Verdict != "fail" && opts.Verdict != "needs_fix" {
		return nil, 0, newError("review", "verdict が不正です: "+opts.Verdict+"(pass / fail / needs_fix)")
	}
	meta.Reviews = append(meta.Reviews, ReviewRecord{
		Ps:      current.Ps,
		By:      opts.By,
		Kind:    kind,
		Verdict: opts.Verdict,
		Notes:   notes,
	})
	if err := saveChangeMeta(repo, meta, fmt.Sprintf("review: %s ps%d %s", meta.ID, current.Ps, opts.Verdict), false); err != nil {
		return nil, 0, err
	}
	return meta, current.Ps, nil
}

// isPristineAt reports whether dir's HEAD equals sha and the working tree is
// clean (untracked files count as dirty; ignored files do not). Any error
// reading state is treated as "not pristine" (do not reuse an unreadable
// worktree).
func isPristineAt(dir, sha string) bool {
	head, err := Git(dir, []string{"rev-parse", "HEAD"})
	if err != nil {
		return false
	}
	if strings.TrimSpace(head.Stdout) != sha {
		return false
	}
	status, err := Git(dir, []string{"status", "--porcelain", "--untracked-files=normal", "--ignored=no"})
	if err != nil {
		return false
	}
	return strings.TrimSpace(status.Stdout) == ""
}

type verifyWorkdir struct {
	Dir     string
	Cleanup func()
}

// verifyWorkdirFor picks the working directory verify should run in. The
// verify record proves "this patchset's tree is green" — C-level auto-submit
// depends solely on it — so the leased worktree may only be reused when its
// HEAD equals the target patchset AND it is clean. Otherwise fall back to a
// temporary detached worktree at the patchset tip (not an error: the
// fallback lets us verify the correct tree).
func verifyWorkdirFor(repo string, meta *ChangeMeta, sha string) (verifyWorkdir, error) {
	existing, ok, err := findWorktreeForBranch(repo, meta.Branch)
	if err != nil {
		return verifyWorkdir{}, err
	}
	if ok && isPristineAt(existing, sha) {
		return verifyWorkdir{Dir: existing, Cleanup: func() {}}, nil
	}
	root, err := repoRoot(repo)
	if err != nil {
		return verifyWorkdir{}, err
	}
	dir := filepath.Join(root, ".constellation", fmt.Sprintf("verify-%d-%d-%d", meta.Number, os.Getpid(), time.Now().UnixMilli()))
	if _, err := Git(repo, []string{"worktree", "add", "--detach", dir, sha}); err != nil {
		return verifyWorkdir{}, err
	}
	cleanup := func() {
		if _, err := Git(repo, []string{"worktree", "remove", "--force", dir}); err != nil {
			_ = os.RemoveAll(dir)
			_, _ = GitAccept(repo, []string{"worktree", "prune", "--expire", "now"}, []int{0, 1})
		}
	}
	return verifyWorkdir{Dir: dir, Cleanup: cleanup}, nil
}

// RunVerify runs config.verify against the Change's current patchset tree
// and records the result.
func RunVerify(repo, ref string) (*ChangeMeta, *VerifyRecord, error) {
	config, err := LoadConfig(repo)
	if err != nil {
		return nil, nil, err
	}
	if config.Verify == nil {
		return nil, nil, newError("verify", `config.verify が設定されていません(forge config set verify "<command>")`)
	}
	meta, err := LoadChange(repo, ref)
	if err != nil {
		return nil, nil, err
	}
	if err := requireOpen(meta, "verify"); err != nil {
		return nil, nil, err
	}
	current, err := ensureCurrentPs(repo, meta)
	if err != nil {
		return nil, nil, err
	}
	workdir, err := verifyWorkdirFor(repo, meta, current.Sha)
	if err != nil {
		return nil, nil, err
	}
	defer workdir.Cleanup()

	stdout, stderr, exit := runShell(workdir.Dir, *config.Verify)
	record := VerifyRecord{
		Ps:      current.Ps,
		Command: *config.Verify,
		Ok:      exit == 0,
		Exit:    exit,
		Tail:    OutputTail(stdout, stderr),
	}
	meta.Verify = append(meta.Verify, record)
	status := "red"
	if record.Ok {
		status = "green"
	}
	if err := saveChangeMeta(repo, meta, fmt.Sprintf("verify: %s ps%d %s", meta.ID, current.Ps, status), false); err != nil {
		return nil, nil, err
	}
	return meta, &record, nil
}

// ChangeDiff returns the diff from merge-base(default_branch, target) to
// target, where target defaults to the latest patchset.
func ChangeDiff(repo, ref string, ps *int) (string, error) {
	config, err := LoadConfig(repo)
	if err != nil {
		return "", err
	}
	meta, err := LoadChange(repo, ref)
	if err != nil {
		return "", err
	}
	var target PatchsetPointer
	if ps == nil {
		target, err = CurrentPatchset(repo, meta.Number)
	} else {
		var sha string
		sha, err = psSha(repo, meta.Number, *ps)
		target = PatchsetPointer{Ps: *ps, Sha: sha}
	}
	if err != nil {
		return "", err
	}
	baseResult, err := Git(repo, []string{"merge-base", "refs/heads/" + config.DefaultBranch, target.Sha})
	if err != nil {
		return "", err
	}
	base := strings.TrimSpace(baseResult.Stdout)
	diffResult, err := Git(repo, []string{"diff", base + ".." + target.Sha})
	if err != nil {
		return "", err
	}
	return diffResult.Stdout, nil
}

// AbandonChange marks an open Change as abandoned.
func AbandonChange(repo, ref string) (*ChangeMeta, error) {
	meta, err := LoadChange(repo, ref)
	if err != nil {
		return nil, err
	}
	if err := requireOpen(meta, "abandon"); err != nil {
		return nil, err
	}
	meta.Status = "abandoned"
	if err := saveChangeMeta(repo, meta, "abandon: "+meta.ID, false); err != nil {
		return nil, err
	}
	return meta, nil
}
