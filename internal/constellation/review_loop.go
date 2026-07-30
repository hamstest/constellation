package constellation

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"constellation/internal/forge"
	"constellation/internal/runner"
)

var reviewContractPattern = regexp.MustCompile(`^(.+)-ps([0-9]+)\.md$`)

func reviewTask(change Change) string { return "review:" + change.Ref }

func reviewContractPath(cfg Config, change Change) string {
	name := sanitizeReviewName(change.Ref) + "-ps" + strconv.Itoa(change.latestPs()) + ".md"
	return filepath.Join(cfg.StateDir(), "reviews", name)
}

func reviewNotesPath(cfg Config, change Change) string {
	name := sanitizeReviewName(change.Ref) + "-ps" + strconv.Itoa(change.latestPs()) + ".md"
	return filepath.Join(cfg.StateDir(), "review-notes", name)
}

func reviewWorkspacePath(cfg Config, change Change) string {
	name := sanitizeReviewName(change.Ref) + "-ps" + strconv.Itoa(change.latestPs())
	return filepath.Join(cfg.StateDir(), "review-worktrees", name)
}

func sanitizeReviewName(value string) string {
	replacer := strings.NewReplacer(":", "-", "/", "-", `\`, "-", " ", "-")
	return replacer.Replace(value)
}

func reviewRunPS(detail *RunDetail) int {
	if detail == nil {
		return 0
	}
	match := reviewContractPattern.FindStringSubmatch(filepath.Base(detail.Manifest.ContractPath))
	if match == nil {
		return 0
	}
	value, _ := strconv.Atoi(match[2])
	return value
}

func profileEquivalent(requested, actual, project string) bool {
	requested, actual = strings.TrimSpace(requested), strings.TrimSpace(actual)
	if requested == "" || actual == "" {
		return false
	}
	return requested == actual || (project != "" && project+"/"+requested == actual)
}

func reviewerProfileExists(home, reviewer, project string) bool {
	if _, err := runner.LoadProfile(home, reviewer); err == nil {
		return true
	}
	if project != "" && !strings.Contains(reviewer, "/") {
		_, err := runner.LoadProfile(home, project+"/"+reviewer)
		return err == nil
	}
	return false
}

func (s *State) reviewRuns(change Change) []Run {
	task := reviewTask(change)
	result := []Run{}
	for _, run := range s.Runs {
		if taskOf(run.Task) == task {
			result = append(result, run)
		}
	}
	return result
}

func (s *State) implementationRun(change Change, rows []Joined) (*Run, *RunDetail) {
	task := taskOf(change.Task)
	if task == "" {
		return nil, nil
	}
	var selected *Run
	for index := range rows {
		if rows[index].Request.ID != task {
			continue
		}
		for runIndex := range rows[index].Runs {
			run := &rows[index].Runs[runIndex]
			if strings.HasPrefix(taskOf(run.Task), "review:") {
				continue
			}
			if selected == nil || run.StartedAt > selected.StartedAt ||
				(run.StartedAt == selected.StartedAt && run.RunID > selected.RunID) {
				copy := *run
				selected = &copy
			}
		}
	}
	if selected == nil {
		return nil, nil
	}
	return selected, s.runDetail(selected.RunID)
}

func formatReviewContract(request *Request, change Change, diff string) string {
	var body string
	if request != nil {
		body = strings.TrimSpace(request.Body)
	}
	return fmt.Sprintf(`# Agent review: %s

- Change: %s
- title: %s
- level: %s
- patchset: ps%d

## レビュー出力契約

実装は変更せず read-only でレビューすること。終了時に .constellation/result.json または最後の
`+"```json result"+` fence へ次の JSON を出力すること。

`+"```json"+`
{"verdict":"pass または needs_fix","summary":"所見の要約","findings":[{"title":"修正項目","detail":"具体的な指示"}]}
`+"```"+`

needs_fix のとき findings は 1 件以上必須。pass のときも判断根拠を summary に書くこと。

## 依頼の契約(目的・受入条件)

%s

## 現 patchset の diff

`+"```diff"+`
%s
`+"```"+`
`, change.Ref, change.Ref, change.Title, change.Level, change.latestPs(), body, strings.TrimSpace(diff))
}

func formatReviewNotes(result runner.ReviewResult) string {
	var builder strings.Builder
	builder.WriteString("# Agent review\n\n")
	builder.WriteString("- verdict: " + result.Verdict + "\n\n")
	builder.WriteString(result.Summary + "\n")
	if len(result.Findings) > 0 {
		builder.WriteString("\n## Findings\n\n")
		for _, finding := range result.Findings {
			title := strings.TrimSpace(finding.Title)
			detail := strings.TrimSpace(finding.Detail)
			if title == "" {
				title = detail
				detail = ""
			}
			builder.WriteString("- " + title + "\n")
			if detail != "" {
				builder.WriteString("  " + detail + "\n")
			}
		}
	}
	return builder.String()
}

func formatReviewFollowup(change Change, review ReviewRecord) string {
	notes := ""
	if review.Notes != nil {
		notes = strings.TrimSpace(*review.Notes)
	}
	return fmt.Sprintf(`# %s ps%d の agent review 修正依頼

元の依頼・受入条件を維持したまま、以下の所見を修正してください。
修正を commit し、指定済みの検証を実行してください。

%s
`, change.Ref, review.Ps, notes)
}

func ensureReviewWorkspace(repo, workspace, sha string) error {
	if head, err := forge.Git(workspace, []string{"rev-parse", "HEAD"}); err == nil &&
		strings.TrimSpace(head.Stdout) == sha {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(workspace), 0o755); err != nil {
		return err
	}
	if _, err := os.Stat(workspace); err == nil {
		_, _ = forge.GitAccept(repo, []string{"worktree", "remove", "--force", workspace}, []int{0, 1})
	}
	_, err := forge.Git(repo, []string{"worktree", "add", "--detach", workspace, sha})
	return err
}

func cleanupReviewWorkspace(repo, stateDir, workspace string) error {
	root := filepath.Join(stateDir, "review-worktrees")
	relative, err := filepath.Rel(root, workspace)
	if err != nil || relative == "." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) || relative == ".." {
		return fmt.Errorf("review workspace の範囲外です: %s", workspace)
	}
	_, err = forge.GitAccept(repo, []string{"worktree", "remove", "--force", workspace}, []int{0, 1})
	return err
}

func (s *session) planReview(rows []Joined) []plan {
	plans := []plan{}
	for _, change := range s.state.Changes {
		rule := s.state.submitRuleFor(change.Repo, change.Level)
		if change.Status != "open" || !rule.agentReviewPending(change) {
			continue
		}
		if change.currentAgentReview() != nil || change.agentReviewCount() >= s.state.cfg.AgentReviewMaxRounds {
			continue
		}
		reviewer := s.state.cfg.ReviewerProfileFor(change.Repo)
		if !reviewerProfileExists(s.state.cfg.RunnerHome, reviewer, change.Repo) {
			continue
		}
		implementation, implementationDetail := s.state.implementationRun(change, rows)
		if implementation != nil &&
			(profileEquivalent(reviewer, implementation.Profile, change.Repo) ||
				profileEquivalent(reviewer, s.state.cfg.ProfileFor(change.Repo), change.Repo)) {
			continue // 自己レビュー遮断
		}

		reviewRuns := s.state.reviewRuns(change)
		running := false
		var completed *Run
		for index := range reviewRuns {
			run := &reviewRuns[index]
			if run.Status == "running" {
				running = true
			}
			if run.Status == "succeeded" && reviewRunPS(s.state.runDetail(run.RunID)) == change.latestPs() &&
				(completed == nil || run.StartedAt > completed.StartedAt) {
				copy := *run
				completed = &copy
			}
		}
		if running {
			continue
		}
		repoPath, ok := s.state.cfg.RepoPath(change.Repo)
		if !ok || change.CurrentPS == nil {
			continue
		}
		if completed != nil {
			result, err := runner.ReadReviewResult(s.state.cfg.RunnerHome, completed.RunID)
			if err != nil {
				continue
			}
			notesPath := reviewNotesPath(s.state.cfg, change)
			notes := formatReviewNotes(result)
			reviewDisplay, hasForge := s.tools.forge(repoPath, "change", "review", change.ID,
				"--by", reviewer, "--kind", "agent", "--verdict", result.Verdict, "--notes", notesPath)
			if !hasForge {
				continue
			}
			workspace := ""
			if detail := s.state.runDetail(completed.RunID); detail != nil {
				workspace = detail.Manifest.Workspace
			}
			plans = append(plans, plan{
				row: rowReview, ref: change.Ref, title: "agent レビュー結果を記録する",
				steps: []step{
					{display: "# レビュー所見を書き出す: " + notesPath, run: func(s *session) error {
						fmt.Fprintf(s.out, "    # レビュー所見を書き出す: %s\n", notesPath)
						return writeFileAll(notesPath, notes)
					}},
					{display: reviewDisplay.display(), run: func(s *session) error {
						_, err := s.domain(reviewDisplay, func() (string, error) {
							return reviewChange(repoPath, change.ID, ReviewOptions{
								Verdict: result.Verdict, By: reviewer, Kind: "agent", NotesFile: notesPath,
							})
						})
						return err
					}},
					{display: "# review checkout を返却: " + workspace, run: func(s *session) error {
						if workspace == "" {
							return nil
						}
						fmt.Fprintf(s.out, "    # review checkout を返却: %s\n", workspace)
						return cleanupReviewWorkspace(repoPath, s.state.cfg.StateDir(), workspace)
					}},
				},
			})
			continue
		}

		contractPath := reviewContractPath(s.state.cfg, change)
		workspace := reviewWorkspacePath(s.state.cfg, change)
		diff, err := forge.ChangeDiff(repoPath, change.ID, &change.CurrentPS.Ps)
		if err != nil {
			continue
		}
		var request *Request
		if implementation != nil {
			if found, ok := s.state.request(taskOf(change.Task)); ok {
				copy := found
				request = &copy
			}
		}
		contract := formatReviewContract(request, change, diff)
		start, hasRunner := s.tools.runner("start", "--profile", reviewer, "--project", change.Repo,
			"--workspace", workspace, "--task", reviewTask(change), "--input", contractPath)
		if !hasRunner {
			continue
		}
		sha := change.CurrentPS.Sha
		plans = append(plans, plan{
			row: rowReview, ref: change.Ref, title: rowTitles[rowReview],
			steps: []step{
				{display: "git -C " + quoteArg(repoPath) + " worktree add --detach " + quoteArg(workspace) + " " + sha,
					run: func(s *session) error {
						fmt.Fprintf(s.out, "    git -C %s worktree add --detach %s %s\n",
							quoteArg(repoPath), quoteArg(workspace), sha)
						return ensureReviewWorkspace(repoPath, workspace, sha)
					}},
				{display: "# レビュー入力を書き出す: " + contractPath, run: func(s *session) error {
					fmt.Fprintf(s.out, "    # レビュー入力を書き出す: %s\n", contractPath)
					return writeFileAll(contractPath, contract)
				}},
				{display: start.display(), run: func(s *session) error {
					_, err := s.exec(start)
					return err
				}},
			},
		})
		_ = implementationDetail
	}
	return plans
}

func (s *session) planReviewFix(rows []Joined) []plan {
	plans := []plan{}
	for _, change := range s.state.Changes {
		review := change.currentAgentReview()
		if change.Status != "open" || review == nil || review.Verdict != "needs_fix" ||
			change.agentReviewCount() >= s.state.cfg.AgentReviewMaxRounds {
			continue
		}
		implementation, detail := s.state.implementationRun(change, rows)
		if implementation == nil || detail == nil || implementation.Status == "running" {
			continue
		}
		sessionID := detail.Status.SessionID
		if sessionID == nil {
			sessionID = detail.Manifest.SessionID
		}
		if sessionID == nil || strings.TrimSpace(*sessionID) == "" {
			continue
		}
		followupPath := reviewNotesPath(s.state.cfg, change)
		followup := formatReviewFollowup(change, *review)
		resume, hasRunner := s.tools.runner("resume", implementation.RunID, "--input", followupPath)
		if !hasRunner {
			continue
		}
		plans = append(plans, plan{
			row: rowFix, ref: change.Ref, title: rowTitles[rowFix],
			steps: []step{
				{display: "# 修正指示を書き出す: " + followupPath, run: func(s *session) error {
					fmt.Fprintf(s.out, "    # 修正指示を書き出す: %s\n", followupPath)
					return writeFileAll(followupPath, followup)
				}},
				{display: resume.display(), run: func(s *session) error {
					_, err := s.exec(resume)
					return err
				}},
			},
		})
	}
	return plans
}

func (s *session) planReviewStuck() []plan {
	plans := []plan{}
	for _, change := range s.state.Changes {
		review := change.currentAgentReview()
		if change.Status != "open" || review == nil || review.Verdict != "needs_fix" ||
			change.agentReviewCount() < s.state.cfg.AgentReviewMaxRounds {
			continue
		}
		plans = append(plans, plan{
			row: rowStuck, ref: change.Ref, title: rowTitles[rowStuck],
			steps: []step{note("inbox: レビュー膠着。cst show %s / cst rerun <run-id>", change.Ref)},
		})
	}
	return plans
}
