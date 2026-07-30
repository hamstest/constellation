package forge

import (
	"fmt"
	"strings"
)

// hold reports a submit precondition that was not met: a rejection (exit 2),
// not an error (exit 1). The Change stays open.
func hold(message string) *ForgeError {
	return newErrorExit("submit_hold", message, 2)
}

// SubmitResult is the outcome of a successful SubmitChange.
type SubmitResult struct {
	Meta        ChangeMeta
	MergeCommit string
}

// SubmitChange evaluates the submit rule for meta.level, checks merge
// preconditions (ported from the pre-C1 merge.ts assertMergePreconditions),
// and — if everything holds — merges the latest patchset into
// default_branch with --no-ff.
func SubmitChange(repo, ref string) (*SubmitResult, error) {
	config, err := LoadConfig(repo)
	if err != nil {
		return nil, err
	}
	meta, err := LoadChange(repo, ref)
	if err != nil {
		return nil, err
	}
	if meta.Status != "open" {
		return nil, newError("change", fmt.Sprintf("open ではない Change は submit できません: %s (%s)", meta.ID, meta.Status))
	}
	rule, ok := config.SubmitRules.forLevel(meta.Level)
	if !ok {
		return nil, newError("change", "保護水準が不正です: "+meta.Level)
	}
	latest, err := CurrentPatchset(repo, meta.Number)
	if err != nil {
		return nil, err
	}
	tip, tipOk := RefSHA(repo, "refs/heads/"+meta.Branch)
	if !tipOk {
		return nil, hold("ブランチがありません: " + meta.Branch)
	}
	if tip != latest.Sha {
		return nil, hold(fmt.Sprintf("ブランチが最終 patchset(ps%d)と一致しません。review / verify をやり直してください", latest.Ps))
	}

	// submit 規則(保護水準別)の評価: meta 内のデータのみで判定する
	if rule.Verify {
		record := findLastVerify(meta.Verify, latest.Ps)
		if record == nil {
			return nil, hold(fmt.Sprintf("ps%d の verify がありません", latest.Ps))
		}
		if !record.Ok {
			return nil, hold(fmt.Sprintf("ps%d の verify が red です(exit %d)", latest.Ps, record.Exit))
		}
	}
	missingKinds := missingReviewPassKinds(meta.Reviews, latest.Ps, rule.Require)
	if len(missingKinds) > 0 {
		return nil, hold(fmt.Sprintf(
			"ps%d の必須 review pass が不足しています(kind: %s; 保護水準 %s)",
			latest.Ps, strings.Join(missingKinds, " / "), meta.Level))
	}

	// マージ前提検査(旧版 merge.ts §assertMergePreconditions の移植)
	branchResult, err := GitAccept(repo, []string{"symbolic-ref", "--quiet", "--short", "HEAD"}, []int{0, 1})
	if err != nil {
		return nil, err
	}
	if branchResult.ExitCode != 0 || strings.TrimSpace(branchResult.Stdout) != config.DefaultBranch {
		current := "detached HEAD"
		if branchResult.ExitCode == 0 {
			current = strings.TrimSpace(branchResult.Stdout)
		}
		return nil, hold(fmt.Sprintf("主 checkout が default_branch(%s)を checkout していません: %s", config.DefaultBranch, current))
	}
	// 未追跡ファイルは検査しない(無関係な未追跡物はマージを妨げず、上書き衝突は git 自身が abort する)
	porcelainResult, err := Git(repo, []string{"status", "--porcelain", "--untracked-files=no"})
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(porcelainResult.Stdout) != "" {
		return nil, hold("主 checkout に未コミット変更があります:\n" + strings.TrimRight(porcelainResult.Stdout, "\n"))
	}

	message := fmt.Sprintf("merge: %s %s\n\nChange: %s:%s", meta.ID, meta.Title, config.Name, meta.ID)
	mergeArgs := append(append([]string{}, GIT_IDENTITY...), "merge", "--no-ff", latest.Sha, "-m", message)
	if _, err := Git(repo, mergeArgs); err != nil {
		conflictsResult, cErr := GitAccept(repo, []string{"diff", "--name-only", "--diff-filter=U"}, []int{0, 1})
		var conflicts []string
		if cErr == nil {
			for _, line := range strings.Split(conflictsResult.Stdout, "\n") {
				if trimmed := strings.TrimSpace(line); trimmed != "" {
					conflicts = append(conflicts, trimmed)
				}
			}
		}
		inProgress, ipErr := GitAccept(repo, []string{"rev-parse", "--verify", "--quiet", "MERGE_HEAD"}, []int{0, 1})
		if ipErr == nil && inProgress.ExitCode == 0 {
			_, _ = GitAccept(repo, []string{"merge", "--abort"}, []int{0, 1})
		}
		if len(conflicts) > 0 {
			return nil, hold("マージコンフリクト: " + strings.Join(conflicts, ", "))
		}
		return nil, err
	}
	mergeCommitResult, err := Git(repo, []string{"rev-parse", "HEAD"})
	if err != nil {
		return nil, err
	}
	mergeCommit := strings.TrimSpace(mergeCommitResult.Stdout)
	meta.Status = "merged"
	meta.MergedCommit = &mergeCommit
	if err := saveChangeMeta(repo, meta, "submit: "+meta.ID, false); err != nil {
		return nil, err
	}
	return &SubmitResult{Meta: *meta, MergeCommit: mergeCommit}, nil
}

func findLastVerify(records []VerifyRecord, ps int) *VerifyRecord {
	for i := len(records) - 1; i >= 0; i-- {
		if records[i].Ps == ps {
			return &records[i]
		}
	}
	return nil
}

func reviewKindPassed(records []ReviewRecord, ps int, requiredKind string) bool {
	for _, record := range records {
		kind := record.Kind
		if kind == "" {
			kind = "human"
		}
		if record.Ps == ps && kind == requiredKind && record.Verdict == "pass" {
			return true
		}
	}
	return false
}

func missingReviewPassKinds(records []ReviewRecord, ps int, required []string) []string {
	missing := []string{}
	for _, kind := range required {
		if !reviewKindPassed(records, ps, kind) {
			missing = append(missing, kind)
		}
	}
	return missing
}

func anyReviewPass(records []ReviewRecord, ps int, allowed []string) bool {
	for _, kind := range allowed {
		if reviewKindPassed(records, ps, kind) {
			return true
		}
	}
	return false
}
