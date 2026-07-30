package constellation

import (
	"fmt"
	"io"
	"strings"

	"constellation/internal/forge"
)

const (
	VerdictCanAdvance          = "can_advance"
	VerdictWaitingHuman        = "waiting_human"
	VerdictBlockedByConditions = "blocked_by_conditions"
	VerdictTerminal            = "terminal"
)

type ExplainCondition struct {
	Code     string `json:"code"`
	Met      bool   `json:"met"`
	Text     string `json:"text"`
	Evidence string `json:"evidence,omitempty"`
	Remedy   string `json:"remedy,omitempty"`
}

type ExplainRule struct {
	Row        int                `json:"row"`
	Action     string             `json:"action"`
	Conditions []ExplainCondition `json:"conditions"`
	Human      bool               `json:"-"`
}

type ExplainResult struct {
	Ref      string        `json:"ref"`
	Kind     string        `json:"kind"`
	Stage    string        `json:"stage"`
	Verdict  string        `json:"verdict"`
	Rules    []ExplainRule `json:"rules"`
	Warnings []string      `json:"warnings,omitempty"`
}

func condition(code string, met bool, text, evidence, remedy string) ExplainCondition {
	return ExplainCondition{Code: code, Met: met, Text: text, Evidence: evidence, Remedy: remedy}
}

func conditionsMet(conditions []ExplainCondition) bool {
	for _, item := range conditions {
		if !item.Met {
			return false
		}
	}
	return true
}

func conditionRefs(refs []string) string {
	if len(refs) == 0 {
		return "なし"
	}
	return strings.Join(refs, ", ")
}

func (s *session) startRule(row Joined, globalRunning, projectRunning int) ExplainRule {
	dependencies := []string{}
	for _, ref := range row.Request.Links.DependsOn {
		dependency, ok := s.state.request(strings.TrimSpace(ref))
		if !ok {
			dependencies = append(dependencies, strings.TrimSpace(ref)+"(不明)")
		} else if dependency.Status != "done" {
			dependencies = append(dependencies, dependency.ID+"("+dependency.Status+")")
		}
	}
	running := []string{}
	for _, run := range runningRuns(row.Runs) {
		running = append(running, run.RunID)
	}
	wipOK := globalRunning < s.state.cfg.WIP.Global && projectRunning < s.state.cfg.WIP.PerProject
	return ExplainRule{Row: rowStart, Action: "forge lease → runner start → track start/link", Conditions: []ExplainCondition{
		condition("request_ready", row.Request.Status == "ready", "依頼が ready です", "status: "+row.Request.Status, "cst approve で ready にする"),
		condition("backlog", !row.Request.Backlog, "backlog ではありません", fmt.Sprintf("backlog: %t", row.Request.Backlog), "backlog から実行対象へ移す"),
		condition("depends_unmet", len(dependencies) == 0, "依存する依頼が全て done です", "未完了: "+conditionRefs(dependencies), "依存する依頼を完了する"),
		condition("profile_missing", row.RepoPath != "" && row.Profile != "", "project の repo と実行プロファイルを解決できます", strings.Join(row.Missing, "; "), "config の repos / profiles を設定する"),
		condition("run_running", len(running) == 0, "同じ依頼の run が実行中ではありません", "実行中: "+conditionRefs(running), "実行中の run の完了を待つ"),
		condition("wip_exceeded", wipOK, "WIP 上限に余裕があります",
			fmt.Sprintf("global %d/%d, project %d/%d", globalRunning, s.state.cfg.WIP.Global, projectRunning, s.state.cfg.WIP.PerProject),
			"いずれかの run の完了を待つか config の wip を上げる"),
	}}
}

type changeRuleContext struct {
	rule      ExplainRule
	run       *Run
	workspace string
	branch    string
	dirty     bool
	ahead     int
}

func (s *session) changeRule(row Joined) changeRuleContext {
	context := changeRuleContext{}
	var succeeded *Run
	for index := range row.Runs {
		if row.Runs[index].Status == "succeeded" {
			succeeded = &row.Runs[index]
		}
	}
	context.run = succeeded
	if succeeded != nil {
		if detail := s.state.runDetail(succeeded.RunID); detail != nil {
			context.workspace = detail.Manifest.Workspace
		}
	}
	ok := false
	if context.workspace != "" {
		context.branch, context.dirty, context.ahead, ok = workspaceState(
			context.workspace, s.state.Repos[row.RepoLabel].DefaultBranch)
	}
	uncollected := ok && context.branch != "" && context.branch != "HEAD" && (context.dirty || context.ahead > 0)
	changeEligible := len(mergedChanges(row.Changes)) == 0
	if opens := openChanges(row.Changes); len(opens) > 0 {
		changeEligible = false
		for _, change := range opens {
			if change.Branch == context.branch {
				changeEligible = true
				// ahead is relative to default_branch and therefore remains
				// positive after the initial Change was created. For an
				// existing Change, only dirt or a branch tip beyond the fixed
				// current patchset is uncollected correction work.
				uncollected = ok && (context.dirty || !change.branchMatchesCurrentPS())
				break
			}
		}
	}
	runEvidence := "succeeded run: なし"
	if succeeded != nil {
		runEvidence = succeeded.RunID
	}
	context.rule = ExplainRule{Row: rowChange, Action: "forge collect → forge change new → track link", Conditions: []ExplainCondition{
		condition("run_succeeded", succeeded != nil, "succeeded な run があります", runEvidence, "run を完了させる"),
		condition("change_missing", changeEligible,
			"新規 Change 化または既存 open Change の patchset 前進ができます",
			"Change: "+conditionRefs(changeRefs(row.Changes)), "同じ branch の open Change を進める"),
		condition("no_uncollected_commits", uncollected, "workspace に未回収の成果があります",
			fmt.Sprintf("workspace=%s, branch=%s, dirty=%t, ahead=%d", context.workspace, context.branch, context.dirty, context.ahead),
			"workspace へ変更または commit を作る"),
	}}
	return context
}

func (s *session) verifyRule(change Change) ExplainRule {
	_, configured := s.state.Repos[change.Repo]
	configured = configured && s.state.Repos[change.Repo].Verify != nil
	return ExplainRule{Row: rowVerify, Action: "forge change verify " + change.ID, Conditions: []ExplainCondition{
		condition("change_open", change.Status == "open", "Change が open です", "status: "+change.Status, "open な Change を対象にする"),
		condition("verify_missing", !change.verifyRun(), "現在の patchset の verify が未実行です",
			fmt.Sprintf("ps%d / verify_run=%t", change.latestPs(), change.verifyRun()), "新しい patchset を作るか verify 結果を確認する"),
		condition("verify_profile_missing", configured, "verify コマンドが設定されています", "repo: "+change.Repo, "repo の verify を設定する"),
	}}
}

func primaryCheckoutConditions(state *State, change Change) []ExplainCondition {
	repoPath, ok := state.cfg.RepoPath(change.Repo)
	if !ok {
		return []ExplainCondition{condition("profile_missing", false, "repo を解決できます", change.Repo, "config の repos を設定する")}
	}
	config := state.Repos[change.Repo]
	branch := ""
	if result, err := forge.Git(repoPath, []string{"symbolic-ref", "--quiet", "--short", "HEAD"}); err == nil {
		branch = strings.TrimSpace(result.Stdout)
	}
	dirty := true
	if result, err := forge.Git(repoPath, []string{"status", "--porcelain", "--untracked-files=no"}); err == nil {
		dirty = strings.TrimSpace(result.Stdout) != ""
	}
	conflicts := []string{}
	if result, err := forge.Git(repoPath, []string{"diff", "--name-only", "--diff-filter=U"}); err == nil {
		for _, line := range strings.Split(strings.TrimSpace(result.Stdout), "\n") {
			if strings.TrimSpace(line) != "" {
				conflicts = append(conflicts, strings.TrimSpace(line))
			}
		}
	}
	return []ExplainCondition{
		condition("checkout_branch", branch == config.DefaultBranch, "主 checkout が default branch です",
			"current: "+branch+", default: "+config.DefaultBranch, "主 checkout で default branch を checkout する"),
		condition("checkout_dirty", !dirty, "主 checkout に未コミット変更がありません",
			fmt.Sprintf("dirty: %t", dirty), "主 checkout の変更を commit、stash、または破棄する"),
		condition("merge_conflict", len(conflicts) == 0, "未解決のマージコンフリクトがありません",
			"conflicts: "+conditionRefs(conflicts), "コンフリクトを解消する"),
	}
}

func (s *session) submitRule(change Change) ExplainRule {
	rule := s.state.submitRuleFor(change.Repo, change.Level)
	missingKinds := rule.missingKinds(change)
	reviewsOK := len(missingKinds) == 0
	verifyOK := !rule.Verify || change.verifyGreen()
	conditions := []ExplainCondition{
		condition("change_open", change.Status == "open", "Change が open です", "status: "+change.Status, "open な Change を対象にする"),
		condition("verify_missing", verifyOK, "必要な verify が green です", fmt.Sprintf("verify_green=%t", change.verifyGreen()), "現在の patchset で verify を通す"),
		condition("review_missing", reviewsOK, "必須の各 review kind がすべて pass です",
			"required="+conditionRefs(rule.Require)+", missing="+conditionRefs(missingKinds),
			"agent → operator → human の順に不足している必須 review を記録する"),
	}
	action := "forge change submit " + change.ID
	human := rule.requiresHumanAction()
	return ExplainRule{Row: rowSubmit, Action: action, Conditions: conditions, Human: human}
}

func (s *session) acceptRule(row Joined) ExplainRule {
	ok, reason := s.state.autoAcceptable(row)
	return ExplainRule{Row: rowAccept, Action: "track accept " + row.Request.ID, Human: !ok, Conditions: []ExplainCondition{
		condition("acceptance_unmet", ok, "機械的な受入条件を全て満たしています", reason, "不足条件を満たすか cst accept で人間が受け入れる"),
	}}
}

func (s *session) blockedRule(run Run) ExplainRule {
	met := run.Status == "blocked" || run.Status == "failed"
	return ExplainRule{Row: rowBlocked, Action: "inbox / runner resume", Human: true, Conditions: []ExplainCondition{
		condition("run_blocked", met, "run が人間の判断を必要としています", "status: "+run.Status, "選択肢を選び resume する"),
	}}
}

func (s *session) routeRule(run Run, detail *RunDetail, pending int) ExplainRule {
	hasSections := detail != nil && detail.Sections != nil
	return ExplainRule{Row: rowRoute, Action: "収穫を分流して台帳へ記録", Conditions: []ExplainCondition{
		condition("sections_missing", hasSections, "sections.json を読めます", run.RunID, "runner の成果抽出を完了する"),
		condition("no_unrouted_harvest", pending > 0, "未分流の収穫があります", fmt.Sprintf("未分流: %d 件", pending), "新しい収穫が記録されるのを待つ"),
	}}
}

func (s *session) pendingHarvestCount(run Run, detail *RunDetail) int {
	if detail == nil || detail.Sections == nil || s.ledger == nil {
		return 0
	}
	pending := 0
	for _, harvest := range harvestSections {
		for _, item := range harvestItems(detail.Sections.Sections[harvest.section]) {
			if !s.ledger.routed(run.RunID, harvest.section, itemKey(item)) {
				pending++
			}
		}
	}
	return pending
}

func (s *session) returnRule(change Change, entry worktreeEntry) ExplainRule {
	terminal := change.Status == "merged" || change.Status == "abandoned"
	return ExplainRule{Row: rowReturn, Action: "forge return " + entry.path, Conditions: []ExplainCondition{
		condition("change_terminal", terminal, "Change が merged または abandoned です", "status: "+change.Status, "Change を完了または取り下げる"),
		condition("leased_worktree_missing", isLeasedWorktreePath(entry.path), "貸与 worktree が残っています", entry.path, "返却済みなら対応不要"),
		condition("worktree_branch_missing", strings.TrimSpace(entry.branch) != "", "worktree の branch を解決できます", entry.branch, "branch を確認する"),
	}}
}

func ruleVerdict(rules []ExplainRule) string {
	for _, rule := range rules {
		if conditionsMet(rule.Conditions) && !rule.Human {
			return VerdictCanAdvance
		}
	}
	for _, rule := range rules {
		if rule.Human {
			return VerdictWaitingHuman
		}
		for _, item := range rule.Conditions {
			if !item.Met && (strings.HasPrefix(item.Code, "review_missing") || item.Code == "approval_missing") {
				return VerdictWaitingHuman
			}
		}
	}
	return VerdictBlockedByConditions
}

// Explain は照合表の述語を read-only に評価する。
func Explain(state *State, ref string) (ExplainResult, error) {
	ref = strings.TrimSpace(ref)
	s := &session{state: state, tools: state.tools, out: io.Discard}
	if ledger, err := loadLedger(state.cfg); err == nil {
		s.ledger = ledger
	}
	result := ExplainResult{Ref: ref, Rules: []ExplainRule{}, Warnings: state.tools.warnings}
	rows := state.join()
	globalRunning := len(runningRuns(state.Runs))
	perProject := map[string]int{}
	for _, row := range rows {
		perProject[row.Request.Project] += len(runningRuns(row.Runs))
	}
	for _, row := range rows {
		if row.Request.ID != ref {
			continue
		}
		result.Kind = "request"
		result.Stage = state.withStage(row).Stage.Stage
		if row.Request.Status == "done" || row.Request.Status == "cancelled" {
			result.Verdict = VerdictTerminal
			return result, nil
		}
		switch {
		case row.Request.Status == "draft":
			result.Rules = append(result.Rules, ExplainRule{Row: rowStart, Action: "cst approve " + ref, Human: true,
				Conditions: []ExplainCondition{condition("approval_missing", false, "実行承認が必要です", "status: draft", "cst approve "+ref)}})
		case row.Request.Status == "ready":
			result.Rules = append(result.Rules, s.startRule(row, globalRunning, perProject[row.Request.Project]))
		default:
			context := s.changeRule(row)
			result.Rules = append(result.Rules, context.rule)
			if len(mergedChanges(row.Changes)) > 0 {
				result.Rules = append(result.Rules, s.acceptRule(row))
			}
		}
		result.Verdict = ruleVerdict(result.Rules)
		return result, nil
	}
	if change, ok := state.changeByRef(ref); ok {
		result.Ref, result.Kind = change.Ref, "change"
		result.Stage = change.Status
		if change.Status == "merged" || change.Status == "abandoned" {
			result.Verdict = VerdictTerminal
			return result, nil
		}
		submit := s.submitRule(change)
		submit.Conditions = append(submit.Conditions, primaryCheckoutConditions(state, change)...)
		result.Rules = append(result.Rules, s.verifyRule(change), submit)
		result.Verdict = ruleVerdict(result.Rules)
		return result, nil
	}
	if run, ok := state.run(ref); ok {
		result.Kind, result.Stage = "run", run.Status
		if run.Status == "cancelled" {
			result.Verdict = VerdictTerminal
			return result, nil
		}
		if run.Status == "running" {
			result.Rules = append(result.Rules, ExplainRule{Row: rowChange, Action: "run の完了を待つ", Conditions: []ExplainCondition{
				condition("run_running", false, "run が完了しています", "status: running", "run の完了を待つ"),
			}})
		} else if run.Status == "invalid_output" {
			result.Rules = append(result.Rules, ExplainRule{Row: rowBlocked, Action: "inbox / runner resume", Human: true,
				Conditions: []ExplainCondition{condition("invalid_output", true, "run の出力形式が不正です",
					"status: invalid_output", "追加指示を送り成果を再出力する")}})
		} else if run.Status == "blocked" || run.Status == "failed" {
			result.Rules = append(result.Rules, s.blockedRule(run))
		} else {
			for _, row := range rows {
				for _, linked := range row.Runs {
					if linked.RunID == run.RunID {
						result.Rules = append(result.Rules, s.changeRule(row).rule)
						detail := state.runDetail(run.RunID)
						if detail != nil && detail.Sections != nil {
							result.Rules = append(result.Rules,
								s.routeRule(run, detail, s.pendingHarvestCount(run, detail)))
						}
					}
				}
			}
		}
		result.Verdict = ruleVerdict(result.Rules)
		return result, nil
	}
	return result, newError("explain", "参照がありません: %s", ref)
}

func WriteExplain(out io.Writer, result ExplainResult) {
	fmt.Fprintf(out, "%s (%s)  %s\nverdict: %s\n", result.Ref, result.Kind, result.Stage, result.Verdict)
	for _, rule := range result.Rules {
		fmt.Fprintf(out, "\n[%d] %s\n", rule.Row, rule.Action)
		for _, item := range rule.Conditions {
			mark := "✓"
			if !item.Met {
				mark = "✗"
			}
			fmt.Fprintf(out, "  %s %s: %s\n", mark, item.Code, item.Text)
			if item.Evidence != "" {
				fmt.Fprintf(out, "    根拠: %s\n", item.Evidence)
			}
			if !item.Met && item.Remedy != "" {
				fmt.Fprintf(out, "    解除: %s\n", item.Remedy)
			}
		}
	}
	for _, warning := range result.Warnings {
		fmt.Fprintf(out, "警告: %s\n", warning)
	}
}
