package constellation

import (
	"fmt"
	"io"
	"path/filepath"
	"strconv"
	"strings"

	"constellation/internal/forge"
)

// 照合表(contracts/constellation.md の 7 行)。config のデータではなくコード内テーブルで持ち、
// `--dry-run`(実行予定の CLI コマンド列の表示)を安全弁とする(design-c5 の v1 判断)。
const (
	rowStart   = 1  // ready・backlog でない・depends_on 全 done・WIP 余裕 → lease → run start → track start+link
	rowChange  = 2  // run succeeded・workspace に未回収 commit → collect → change new → track link
	rowVerify  = 3  // change open・現 ps の verify 未実行 → forge verify
	rowSubmit  = 4  // change open・submit 規則を充足・human/operator 不要 → change submit(自動)
	rowAccept  = 5  // change merged・受入条件が機械的に全充足 → track accept(自動)
	rowBlocked = 6  // run blocked / failed → inbox(選択肢付き)
	rowRoute   = 7  // sections.json に未分流の収穫 → 分流起票+台帳記録
	rowReturn  = 8  // merged / abandoned な Change のブランチ worktree が残存 → forge return
	rowReview  = 9  // open・agent 必須・現 ps に agent pass なし → agent review
	rowFix     = 10 // needs_fix → original implementation run resume
	rowStuck   = 11 // review round limit → inbox escalation
)

var rowTitles = map[int]string{
	rowStart:   "依頼を起動する(lease → run → start)",
	rowChange:  "成果を回収して Change 化する",
	rowVerify:  "verify を実行する",
	rowSubmit:  "人間関与不要の規則を自動 submit する",
	rowAccept:  "受入条件の機械的充足で accept する",
	rowBlocked: "inbox へ(選択肢付き)",
	rowRoute:   "収穫を分流する",
	rowReturn:  "貸与 worktree を返却する",
	rowReview:  "agent レビューを起動・回収する",
	rowFix:     "レビュー所見を元の実装 run へ追送する",
	rowStuck:   "inbox(レビュー膠着)へ",
}

// step は plan の 1 手。display は dry-run の表示、run は実行(nil なら注記のみ)。
type step struct {
	display string
	run     func(s *session) error
}

// plan は照合表 1 行 × 対象 1 件。各行は冪等に設計する(部分状態からの再実行で二重処理しない)。
type plan struct {
	row   int
	ref   string
	title string
	steps []step
}

// session は 1 パス分の実行文脈。
type session struct {
	state     *State
	tools     *tools
	out       io.Writer
	ledger    *routeLedger
	worktrees worktreeSnapshotCache
	hook      func(row int, ref string, step int) error
}

// ReconcileOptions は reconcile の引数。
type ReconcileOptions struct {
	DryRun bool
	// Once はワンショット実行の明示(常駐ループは serve の仕事なので、既定でも 1 パスで終わる)。
	Once bool
	// AfterStep は fault-injection テスト専用。各 command/domain step の成功直後に呼ぶ。
	AfterStep func(row int, ref string, step int) error
	// UpdateState は成功した副作用を対象単位の読取りで State へ反映する。
	// serve は判断用の全件ロードを投影へ再利用するために有効化する。
	UpdateState bool
}

// ReconcileSummary は 1 パスの結果。
type ReconcileSummary struct {
	Planned  int
	Executed int
	Failed   int
}

func note(format string, args ...any) step {
	return step{display: "# " + fmt.Sprintf(format, args...)}
}

// exec は実行時にコマンドを起動し、実際の argv を実行ログへ残す。
func (s *session) exec(c command) (execResult, error) {
	fmt.Fprintf(s.out, "    %s\n", c.display())
	result, err := c.exec()
	if err != nil {
		return result, err
	}
	if result.exit != 0 {
		return result, newExitError("reconcile", result.exit, "%s: exit %d\n%s", c.display(), result.exit, result.message())
	}
	return result, nil
}

// domain logs the CLI-equivalent command while executing its shared library
// implementation in-process.
func (s *session) domain(display command, action func() (string, error)) (execResult, error) {
	fmt.Fprintf(s.out, "    %s\n", display.display())
	output, err := action()
	return execResult{stdout: output}, err
}

// Reconcile は照合表を 1 パス評価して実行(または予定表示)する。
func Reconcile(state *State, out io.Writer, options ReconcileOptions) (ReconcileSummary, error) {
	ledger, err := loadLedger(state.cfg)
	if err != nil {
		return ReconcileSummary{}, err
	}
	s := &session{
		state: state, tools: state.tools, out: out, ledger: ledger,
		worktrees: newWorktreeSnapshotCache(), hook: options.AfterStep,
	}
	plans := s.buildPlans()
	summary := ReconcileSummary{Planned: len(plans)}

	if options.DryRun {
		if len(plans) == 0 {
			fmt.Fprintln(out, "予定アクションはありません")
		}
		for _, p := range plans {
			fmt.Fprintf(out, "[%d] %s %s\n", p.row, p.ref, p.title)
			for _, item := range p.steps {
				fmt.Fprintf(out, "    %s\n", item.display)
			}
		}
		if len(plans) > 0 {
			fmt.Fprintf(out, "\n予定: %d 件\n", len(plans))
		}
		for _, warning := range state.tools.warnings {
			fmt.Fprintf(out, "警告: %s\n", warning)
		}
		return summary, nil
	}

	if len(plans) == 0 {
		fmt.Fprintln(out, "進められるものはありません")
	}
	for _, p := range plans {
		fmt.Fprintf(out, "[%d] %s %s\n", p.row, p.ref, p.title)
		failed := false
		for index, item := range p.steps {
			if item.run == nil {
				fmt.Fprintf(out, "    %s\n", item.display)
				continue
			}
			if err := item.run(s); err != nil {
				fmt.Fprintf(out, "    失敗: %s\n", err.Error())
				failed = true
				break
			}
			if s.hook != nil {
				if err := s.hook(p.row, p.ref, index+1); err != nil {
					fmt.Fprintf(out, "    失敗: %s\n", err.Error())
					failed = true
					break
				}
			}
		}
		if options.UpdateState {
			if failed {
				s.syncFailedPlanState(p)
			} else {
				s.syncPlanState(p)
			}
		}
		if failed {
			summary.Failed++
			continue
		}
		summary.Executed++
	}
	fmt.Fprintf(out, "\n実行: %d 件 / 失敗 %d 件\n", summary.Executed, summary.Failed)
	for _, warning := range state.tools.warnings {
		fmt.Fprintf(out, "警告: %s\n", warning)
	}
	return summary, nil
}

// buildPlans は行番号順・参照順に評価する(1 パス 1 走査・決定的)。
func (s *session) buildPlans() []plan {
	plans := []plan{}
	rows := s.state.join()
	plans = append(plans, s.planStart(rows)...)
	plans = append(plans, s.planChange(rows)...)
	plans = append(plans, s.planVerify()...)
	plans = append(plans, s.planSubmit()...)
	plans = append(plans, s.planAccept(rows)...)
	plans = append(plans, s.planBlocked()...)
	plans = append(plans, s.planRoute(rows)...)
	plans = append(plans, s.planReturn()...)
	plans = append(plans, s.planReview(rows)...)
	plans = append(plans, s.planReviewFix(rows)...)
	plans = append(plans, s.planReviewStuck()...)
	return plans
}

// --- 行 1: 依頼の起動 -------------------------------------------------------

func latestSucceededRun(runs []Run) *Run {
	var latest *Run
	for index := range runs {
		run := &runs[index]
		if run.Status != "succeeded" {
			continue
		}
		if latest == nil || run.StartedAt > latest.StartedAt ||
			(run.StartedAt == latest.StartedAt && run.RunID > latest.RunID) {
			latest = run
		}
	}
	return latest
}

func (s *State) nextAttention(runs []Run) string {
	run := latestSucceededRun(runs)
	if run == nil {
		return ""
	}
	detail := s.runDetail(run.RunID)
	if detail == nil || detail.Sections == nil {
		return ""
	}
	return strings.TrimSpace(detail.Sections.Sections["次への注意"])
}

// dependencyAttention は parent / depends_on の各依頼から最新 succeeded run の注意を集める。
// 「なし」だけの注意は後続契約へ持ち込まない。
func (s *State) dependencyAttention(request Request, rows []Joined) string {
	rowOf := map[string]Joined{}
	for _, row := range rows {
		rowOf[row.Request.ID] = row
	}
	refs := []string{}
	if request.Links.Parent != nil {
		refs = append(refs, *request.Links.Parent)
	}
	refs = append(refs, request.Links.DependsOn...)

	seen := map[string]bool{}
	notes := []string{}
	for _, raw := range refs {
		ref := strings.TrimSpace(raw)
		if ref == "" || seen[ref] {
			continue
		}
		seen[ref] = true
		row, ok := rowOf[ref]
		if !ok {
			continue
		}
		attention := s.nextAttention(row.Runs)
		if attention == "" || attention == "なし" {
			continue
		}
		title := row.Request.ID
		if strings.TrimSpace(row.Request.Title) != "" {
			title += ": " + row.Request.Title
		}
		notes = append(notes, "### "+title+"\n\n"+attention)
	}
	if len(notes) == 0 {
		return ""
	}
	return "## 依存元からの注意\n\n" + strings.Join(notes, "\n\n")
}

func (s *session) planStart(rows []Joined) []plan {
	plans := []plan{}
	globalRunning := len(runningRuns(s.state.Runs))
	perProject := map[string]int{}
	for _, row := range rows {
		for range runningRuns(row.Runs) {
			perProject[row.Request.Project]++
		}
	}

	for _, row := range rows {
		request := row.Request
		var existingRun *Run
		for index := range row.Runs {
			run := &row.Runs[index]
			detail := s.state.runDetail(run.RunID)
			if detail == nil || requestLeaseMarker(detail.Manifest.Workspace) != request.ID {
				continue
			}
			if existingRun == nil || run.StartedAt > existingRun.StartedAt ||
				(run.StartedAt == existingRun.StartedAt && run.RunID > existingRun.RunID) {
				existingRun = run
			}
		}
		runLinked := func(runID string) bool {
			for _, linked := range request.Links.Runs {
				if strings.TrimSpace(linked) == runID {
					return true
				}
			}
			return false
		}
		// run start 後に中断した場合は、task から見つけた既存 run を tracker へ収束させる。
		if existingRun != nil && (request.Status == "ready" || !runLinked(existingRun.RunID)) {
			runID, requestID := existingRun.RunID, request.ID
			steps := []step{}
			if request.Status == "ready" {
				trackStart, hasTrack := s.tools.track("start", requestID)
				if !hasTrack {
					continue
				}
				steps = append(steps, step{display: trackStart.display(), run: func(s *session) error {
					_, err := s.domain(trackStart, func() (string, error) {
						return transitionRequest(s.state.cfg.TrackerHome, requestID, "start")
					})
					return err
				}})
			}
			if !runLinked(runID) {
				linkDisplay, hasTrack := s.tools.track("link", requestID, "--run", runID)
				if !hasTrack {
					continue
				}
				steps = append(steps, step{display: linkDisplay.display(), run: func(s *session) error {
					_, err := s.domain(linkDisplay, func() (string, error) {
						return linkRequest(s.state.cfg.TrackerHome, requestID, "run", runID)
					})
					return err
				}})
			}
			if len(steps) > 0 {
				plans = append(plans, plan{row: rowStart, ref: requestID, title: "部分進行を run link まで収束させる", steps: steps})
			}
			continue
		}
		evaluation := s.startRule(row, globalRunning, perProject[request.Project])
		if !conditionsMet(evaluation.Conditions) {
			continue
		}
		globalRunning++
		perProject[request.Project]++

		lease, hasForge := s.tools.forge(row.RepoPath, "lease")
		trackStart, hasTrack := s.tools.track("start", request.ID)
		contract := filepath.Join(s.state.cfg.contractsDir(), request.ID+".md")
		startArgs := []string{"start", "--profile", row.Profile, "--project", request.Project, "--workspace", "<worktree>", "--task", request.ID, "--input", contract}
		if len(request.Knowledge) != 0 {
			startArgs = append(startArgs, "--knowledge", strings.Join(request.Knowledge, ","))
		}
		runStart, hasRunner := s.tools.runner(startArgs...)
		if !hasForge || !hasTrack || !hasRunner {
			continue // 基底の欠如には tolerant(あるものだけで動く)
		}
		linkDisplay, _ := s.tools.track("link", request.ID, "--run", "<run-id>")

		captured := &struct{ worktree, runID string }{}
		if registered, listErr := s.worktrees.list(row.RepoPath); listErr == nil {
			if workspace, found := findRequestLeaseIn(registered, request.ID); found {
				captured.worktree = workspace
			}
		}
		profile, project, requestID := row.Profile, request.Project, request.ID
		knowledge := append([]string(nil), request.Knowledge...)
		body := formatContract(request, s.state.dependencyAttention(request, rows))

		plans = append(plans, plan{
			row:   rowStart,
			ref:   request.ID,
			title: rowTitles[rowStart],
			steps: []step{
				{display: lease.display(), run: func(s *session) error {
					if captured.worktree != "" && registeredLease(row.RepoPath, captured.worktree) {
						fmt.Fprintf(s.out, "    # 貸与済み worktree を再利用: %s\n", captured.worktree)
						return nil
					}
					result, err := s.domain(lease, func() (string, error) {
						return leaseRepo(row.RepoPath)
					})
					if err != nil {
						return err
					}
					captured.worktree = strings.TrimSpace(result.stdout)
					if captured.worktree == "" {
						return newError("reconcile", "lease が worktree を返しませんでした")
					}
					return markRequestLease(captured.worktree, requestID)
				}},
				{display: "# 契約を整形して書き出す: " + contract, run: func(s *session) error {
					fmt.Fprintf(s.out, "    # 契約を整形して書き出す: %s\n", contract)
					return writeFileAll(contract, body)
				}},
				{display: runStart.display(), run: func(s *session) error {
					args := []string{"start", "--profile", profile, "--project", project, "--workspace", captured.worktree,
						"--task", requestID, "--input", contract}
					if len(knowledge) != 0 {
						args = append(args, "--knowledge", strings.Join(knowledge, ","))
					}
					c, _ := s.tools.runner(args...)
					result, err := s.exec(c)
					if err != nil {
						return err
					}
					captured.runID = strings.TrimSpace(result.stdout)
					if captured.runID == "" {
						return newError("reconcile", "run start が run-id を返しませんでした")
					}
					return nil
				}},
				{display: trackStart.display(), run: func(s *session) error {
					_, err := s.domain(trackStart, func() (string, error) {
						return transitionRequest(s.state.cfg.TrackerHome, requestID, "start")
					})
					return err
				}},
				{display: linkDisplay.display(), run: func(s *session) error {
					_, err := s.domain(linkDisplay, func() (string, error) {
						return linkRequest(s.state.cfg.TrackerHome, requestID, "run", captured.runID)
					})
					return err
				}},
			},
		})
	}
	return plans
}

// formatContract は tracker の依頼を run へ渡す契約 md へ整形する
// (frontmatter は除去済み。受入条件を含む本文をそのまま渡す)。
func formatContract(request Request, dependencyAttention string) string {
	body := strings.ReplaceAll(request.Body, "\r\n", "\n")
	header := []string{
		"# " + request.ID + ": " + request.Title,
		"",
		"- project: " + request.Project,
		"- 保護水準: " + request.Level,
		"",
	}
	text := strings.Join(header, "\n") + strings.TrimLeft(body, "\n")
	if !strings.HasSuffix(text, "\n") {
		text += "\n"
	}
	if dependencyAttention != "" {
		text = strings.TrimRight(text, "\n") + "\n\n" + dependencyAttention + "\n"
	}
	return text
}

// --- 行 2: 回収と Change 化 -------------------------------------------------

// workspaceState は貸与 worktree の状態(branch / 未コミット変更 / default_branch より先のコミット数)。
// reconcile(行 2)と inbox(成果なし succeeded の判定)の両方から使う共通の読み。
func workspaceState(workspace, defaultBranch string) (branch string, dirty bool, ahead int, ok bool) {
	result, err := forge.Git(workspace, []string{"rev-parse", "--abbrev-ref", "HEAD"})
	if err != nil {
		return "", false, 0, false
	}
	branch = strings.TrimSpace(result.Stdout)
	if status, err := forge.Git(workspace, []string{"status", "--porcelain"}); err == nil {
		dirty = strings.TrimSpace(status.Stdout) != ""
	}
	ahead = -1
	if defaultBranch != "" {
		if count, err := forge.Git(workspace, []string{"rev-list", "--count", "refs/heads/" + defaultBranch + "..HEAD"}); err == nil {
			if n, err := strconv.Atoi(strings.TrimSpace(count.Stdout)); err == nil {
				ahead = n
			}
		}
	}
	return branch, dirty, ahead, true
}

func (s *session) planChange(rows []Joined) []plan {
	plans := []plan{}
	for _, row := range rows {
		linked := map[string]bool{}
		for _, ref := range row.Request.Links.Changes {
			linked[strings.TrimSpace(ref)] = true
		}
		var unlinked *Change
		registered, _ := s.worktrees.list(row.RepoPath)
		for index := range row.Changes {
			change := &row.Changes[index]
			if !linked[change.Ref] && !linked[change.ID] &&
				changeUsesRequestLeaseIn(registered, *change, row.Request.ID) {
				unlinked = change
				break
			}
		}
		if unlinked != nil {
			forgeLabel := s.state.forgeName(row.RepoLabel)
			value := forgeLabel + ":" + unlinked.ID
			linkDisplay, hasTrack := s.tools.track("link", row.Request.ID, "--change", value)
			if hasTrack {
				requestID := row.Request.ID
				plans = append(plans, plan{
					row: rowChange, ref: requestID, title: "部分進行を Change link まで収束させる",
					steps: []step{{display: linkDisplay.display(), run: func(s *session) error {
						_, err := s.domain(linkDisplay, func() (string, error) {
							return linkRequest(s.state.cfg.TrackerHome, requestID, "change", value)
						})
						return err
					}}},
				})
			}
			continue
		}
		evaluation := s.changeRule(row)
		if !conditionsMet(evaluation.rule.Conditions) {
			continue
		}
		workspace, branch := evaluation.workspace, evaluation.branch
		// collect のコミットメッセージ・Change のタイトルには「<T-id>: <依頼タイトル>」を使う(照合表 行 2)。
		title := row.Request.ID + ": " + row.Request.Title
		collect, hasForge := s.tools.forge(row.RepoPath, "collect", workspace, "-m", title)
		if !hasForge {
			continue
		}
		var existing *Change
		for index := range row.Changes {
			if row.Changes[index].Status == "open" && row.Changes[index].Branch == branch {
				existing = &row.Changes[index]
				break
			}
		}
		if existing != nil {
			plans = append(plans, plan{
				row: rowChange, ref: existing.Ref, title: "修正成果を回収して patchset を前進する",
				steps: []step{{display: collect.display(), run: func(s *session) error {
					_, err := s.domain(collect, func() (string, error) {
						return collectRepo(row.RepoPath, workspace, title)
					})
					return err
				}}},
			})
			continue
		}
		changeNew, _ := s.tools.forge(row.RepoPath, "change", "new", "--branch", branch, "--task", row.Request.ID, "--level", row.Request.Level, "--title", title)
		forgeLabel := s.state.forgeName(row.RepoLabel)
		linkDisplay, hasTrack := s.tools.track("link", row.Request.ID, "--change", forgeLabel+":<CH-id>")
		if !hasTrack {
			continue
		}

		captured := &struct{ changeID string }{}
		repoPath, requestID, level := row.RepoPath, row.Request.ID, row.Request.Level
		defaultBranch := s.state.Repos[row.RepoLabel].DefaultBranch

		plans = append(plans, plan{
			row:   rowChange,
			ref:   requestID,
			title: rowTitles[rowChange],
			steps: []step{
				{display: collect.display(), run: func(s *session) error {
					_, err := s.domain(collect, func() (string, error) {
						return collectRepo(repoPath, workspace, title)
					})
					return err
				}},
				{display: changeNew.display(), run: func(s *session) error {
					_, _, ahead, ok := workspaceState(workspace, defaultBranch)
					if !ok || ahead == 0 {
						fmt.Fprintln(s.out, "    # 回収できる成果がありません(Change は作りません)")
						return nil
					}
					result, err := s.domain(changeNew, func() (string, error) {
						return createChange(repoPath, branch, requestID, level, title)
					})
					if err != nil {
						return err
					}
					captured.changeID = strings.TrimSpace(result.stdout)
					return nil
				}},
				{display: linkDisplay.display(), run: func(s *session) error {
					if captured.changeID == "" {
						return nil
					}
					_, err := s.domain(linkDisplay, func() (string, error) {
						return linkRequest(s.state.cfg.TrackerHome, requestID, "change", forgeLabel+":"+captured.changeID)
					})
					return err
				}},
			},
		})
	}
	return plans
}

// --- 行 3 / 4: verify と人間関与不要規則の auto-submit -----------------------

func (s *session) planVerify() []plan {
	plans := []plan{}
	for _, change := range s.state.Changes {
		evaluation := s.verifyRule(change)
		if !conditionsMet(evaluation.Conditions) {
			continue
		}
		repoPath, _ := s.state.cfg.RepoPath(change.Repo)
		verify, hasForge := s.tools.forge(repoPath, "change", "verify", change.ID)
		if !hasForge {
			continue
		}
		plans = append(plans, plan{
			row:   rowVerify,
			ref:   change.Ref,
			title: rowTitles[rowVerify],
			steps: []step{{display: verify.display(), run: func(s *session) error {
				_, err := s.domain(verify, func() (string, error) {
					return verifyChange(repoPath, change.ID)
				})
				return err
			}}},
		})
	}
	return plans
}

func (s *session) planSubmit() []plan {
	plans := []plan{}
	for _, change := range s.state.Changes {
		rule := s.state.submitRuleFor(change.Repo, change.Level)
		if rule.requiresHumanAction() {
			continue
		}
		evaluation := s.submitRule(change)
		if !conditionsMet(evaluation.Conditions) {
			continue
		}
		repoPath, ok := s.state.cfg.RepoPath(change.Repo)
		if !ok {
			continue
		}
		submit, hasForge := s.tools.forge(repoPath, "change", "submit", change.ID)
		if !hasForge {
			continue
		}
		steps := []step{{display: submit.display(), run: func(s *session) error {
			_, err := s.domain(submit, func() (string, error) {
				return submitChange(repoPath, change.ID)
			})
			return err
		}}}
		if command := s.notifyCommand("submit: " + change.Ref); command != nil {
			notify := *command
			steps = append(steps, step{display: notify.display(), run: func(s *session) error {
				_, err := s.exec(notify)
				return err
			}})
		}
		plans = append(plans, plan{row: rowSubmit, ref: change.Ref, title: rowTitles[rowSubmit], steps: steps})
	}
	return plans
}

// notifyCommand は config の notify_command(設定時のみ)。引数にメッセージを 1 つ渡す。
func (s *session) notifyCommand(message string) *command {
	if s.state.cfg.NotifyCommand == nil || strings.TrimSpace(*s.state.cfg.NotifyCommand) == "" {
		return nil
	}
	name := strings.TrimSpace(*s.state.cfg.NotifyCommand)
	return &command{name: filepath.Base(name), bin: name, args: []string{message}}
}

// --- 行 5: 自動受入 ---------------------------------------------------------

// autoAcceptable は「受入条件が機械的に全充足」の判定。
// 受入条件の本文は自然言語なので機械判定できない。代わりに、失敗コストで較正された
// 保護水準 C(= verify green だけで submit してよい水準)に限り、
// 「open な Change が残っておらず・merged Change の verify が green・全 run が succeeded」
// を機械的充足とみなす。S/A/B は必ず人間の受入(inbox の受入待ち)へ回す。
func (s *State) autoAcceptable(row Joined) (bool, string) {
	if row.Request.Level != "C" {
		return false, "保護水準 " + row.Request.Level + " は人間の受入が必要"
	}
	merged := mergedChanges(row.Changes)
	if len(merged) == 0 {
		return false, "merged な Change がありません"
	}
	if len(openChanges(row.Changes)) > 0 {
		return false, "open な Change が残っています"
	}
	for _, change := range merged {
		if !change.verifyGreen() {
			return false, change.Ref + " の verify が green ではありません"
		}
	}
	for _, run := range row.Runs {
		if run.Status != "succeeded" {
			return false, "run " + run.RunID + " が " + run.Status + " です"
		}
	}
	return true, ""
}

func (s *session) planAccept(rows []Joined) []plan {
	plans := []plan{}
	for _, row := range rows {
		if row.Request.Status != "in_progress" || len(mergedChanges(row.Changes)) == 0 {
			continue
		}
		evaluation := s.acceptRule(row)
		ok := conditionsMet(evaluation.Conditions)
		reason := ""
		if !ok && len(evaluation.Conditions) > 0 {
			reason = evaluation.Conditions[0].Evidence
		}
		if !ok {
			plans = append(plans, plan{
				row:   rowAccept,
				ref:   row.Request.ID,
				title: "inbox(受入待ち)へ",
				steps: []step{note("%s。cst accept %s", reason, row.Request.ID)},
			})
			continue
		}
		accept, hasTrack := s.tools.track("accept", row.Request.ID)
		if !hasTrack {
			continue
		}
		plans = append(plans, plan{
			row:   rowAccept,
			ref:   row.Request.ID,
			title: rowTitles[rowAccept],
			steps: []step{{display: accept.display(), run: func(s *session) error {
				_, err := s.domain(accept, func() (string, error) {
					return transitionRequest(s.state.cfg.TrackerHome, row.Request.ID, "accept")
				})
				return err
			}}},
		})
	}
	return plans
}

// --- 行 6: blocked / failed -------------------------------------------------

func (s *session) planBlocked() []plan {
	plans := []plan{}
	for _, run := range s.state.Runs {
		evaluation := s.blockedRule(run)
		if !conditionsMet(evaluation.Conditions) {
			continue
		}
		detail := ""
		if info := s.state.runDetail(run.RunID); info != nil && info.Status.Blocked != nil {
			detail = info.Status.Blocked.Detail
		}
		choices := resolveChoices(detail)
		steps := []step{note("inbox: %s(選択肢 %d)。cst resolve %s --choice <n>", run.Status, len(choices), run.RunID)}
		plans = append(plans, plan{row: rowBlocked, ref: run.RunID, title: rowTitles[rowBlocked], steps: steps})
	}
	return plans
}

// --- 行 7: 収穫の分流 -------------------------------------------------------

// harvestSections は runner の出力契約の収穫セクション(architecture §4)。
var harvestSections = []struct {
	section string
	kind    string
}{
	{"発見した問題", "issue"},
	{"発見したバグ", "bug"},
}

func (s *session) planRoute(rows []Joined) []plan {
	plans := []plan{}
	requestOf := map[string]Request{}
	for _, row := range rows {
		for _, run := range row.Runs {
			requestOf[run.RunID] = row.Request
		}
	}
	for _, run := range s.state.Runs {
		detail := s.state.runDetail(run.RunID)
		if detail == nil || detail.Sections == nil {
			continue
		}
		parent := requestOf[run.RunID]
		steps := []step{}
		for _, harvest := range harvestSections {
			body := detail.Sections.Sections[harvest.section]
			for _, item := range harvestItems(body) {
				key := itemKey(item)
				if s.ledger.routed(run.RunID, harvest.section, key) {
					continue
				}
				title := truncate(firstLine(item), 60)
				args := []string{harvest.kind, "new", "--title", title}
				if parent.Project != "" {
					args = append(args, "--project", parent.Project)
				}
				if parent.Level != "" {
					args = append(args, "--level", parent.Level)
				}
				args = append(args, "--backlog")
				create, hasTrack := s.tools.track(args...)
				if !hasTrack {
					continue
				}
				contract := "## 目的\n\n" + item + "\n\n(分流元: " + run.RunID + ")\n\n## 受入条件\n\n## 検証方法\n"
				runID, section, itemText, itemKind := run.RunID, harvest.section, item, harvest.kind
				createdID := ""
				steps = append(steps, step{display: create.display(), run: func(s *session) error {
					result, err := s.domain(create, func() (string, error) {
						return createRequest(s.state.cfg.TrackerHome, FileRequestOptions{
							Kind: itemKind, Title: title, Project: parent.Project, Level: parent.Level,
							Backlog: true, Body: contract, AllowEmptyLevel: parent.ID == "",
						})
					})
					if err != nil {
						return err
					}
					createdID = strings.TrimSpace(result.stdout)
					return nil
				}})
				link, _ := s.tools.track("link", "<work-item-id>", "--run", runID)
				steps = append(steps, step{display: link.display(), run: func(s *session) error {
					if createdID == "" {
						return newError("route", "分流先 ID を取得できません: %s", runID)
					}
					actual, _ := s.tools.track("link", createdID, "--run", runID)
					if _, err := s.domain(actual, func() (string, error) {
						return linkRequest(s.state.cfg.TrackerHome, createdID, "run", runID)
					}); err != nil {
						return err
					}
					return s.ledger.record(runID, section, itemKey(itemText), createdID)
				}})
			}
		}
		evaluation := s.routeRule(run, detail, len(steps))
		if !conditionsMet(evaluation.Conditions) {
			continue
		}
		steps = append(steps, note("分流台帳に記録: %s", s.ledger.path))
		plans = append(plans, plan{row: rowRoute, ref: run.RunID, title: rowTitles[rowRoute], steps: steps})
	}
	return plans
}

// --- 行 8: 貸与 worktree の返却 ---------------------------------------------

// worktreeEntry は `git worktree list --porcelain` の 1 エントリ(path / branch のみ使う)。
type worktreeEntry struct {
	path   string
	branch string // "refs/heads/<name>"。detached なら空。
}

func parseWorktreeList(output string) []worktreeEntry {
	entries := []worktreeEntry{}
	var current *worktreeEntry
	flush := func() {
		if current != nil {
			entries = append(entries, *current)
		}
		current = nil
	}
	for _, line := range strings.Split(strings.ReplaceAll(output, "\r\n", "\n"), "\n") {
		if strings.TrimSpace(line) == "" {
			flush()
			continue
		}
		key, value, _ := strings.Cut(line, " ")
		switch key {
		case "worktree":
			flush()
			current = &worktreeEntry{path: value}
		case "branch":
			if current != nil {
				current.branch = value
			}
		}
	}
	flush()
	return entries
}

// isLeasedWorktreePath は forge lease が貸し出す worktree(`.constellation/worktrees/` 配下)かの判定。
// 主 checkout(リポジトリ本体)を誤って対象にしないための絞り込み。
func isLeasedWorktreePath(path string) bool {
	clean := filepath.Clean(path)
	worktrees := filepath.Dir(clean)
	management := filepath.Dir(worktrees)
	return filepath.Base(worktrees) == "worktrees" && filepath.Base(management) == ".constellation"
}

// planReturn は merged / abandoned な Change のブランチを checkout している貸与 worktree を返却する
// (照合表 行 8)。主 checkout や、まだ Change 化されていない worktree(行 2 の対象)は触らない。
func (s *session) planReturn() []plan {
	plans := []plan{}
	for _, label := range s.state.cfg.RepoLabels() {
		repoPath, ok := s.state.cfg.RepoPath(label)
		if !ok {
			continue
		}
		registered, err := s.worktrees.list(repoPath)
		if err != nil {
			continue
		}
		for _, worktree := range registered {
			entry := worktreeEntry{path: worktree.Path, branch: worktree.Branch}
			branch := strings.TrimPrefix(entry.branch, "refs/heads/")
			change, ok := s.state.changeByBranch(label, branch)
			if !ok {
				continue
			}
			evaluation := s.returnRule(change, entry)
			if !conditionsMet(evaluation.Conditions) {
				continue
			}
			ret, hasForge := s.tools.forge(repoPath, "return", entry.path)
			if !hasForge {
				continue
			}
			plans = append(plans, plan{
				row:   rowReturn,
				ref:   change.Ref,
				title: rowTitles[rowReturn],
				steps: []step{{display: ret.display(), run: func(s *session) error {
					_, err := s.domain(ret, func() (string, error) {
						return returnLease(repoPath, entry.path)
					})
					return err
				}}},
			})
		}
	}
	return plans
}
