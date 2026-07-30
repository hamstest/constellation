package constellation

import (
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
)

// inbox の分類(照合表の裏面 = 自動で進められないもの)。
const (
	KindApproveWait   = "approve_wait"         // 実行承認待ち(draft)
	KindSubmitWait    = "submit_wait"          // submit 待ち(open Change の水準条件充足)
	KindBlocked       = "blocked"              // blocked / failed な run(選択肢付き)
	KindAcceptWait    = "accept_wait"          // 受入待ち(merged 後)
	KindAttention     = "attention"            // 宙ぶらりんリンク・設定不足
	KindPartial       = "partial_progress"     // lease 済み・run 未作成
	KindNoOutcome     = "no_outcome_succeeded" // 成果なし succeeded(worktree 変更ゼロ・sections 全欠落)
	KindInvalidOutput = "invalid_output"       // 構造出力不正かつ Markdown セクション全欠落
	KindReviewStuck   = "review_stuck"         // agent review が上限まで needs_fix
	KindReviewUnable  = "review_fix_unable"    // 元 run/session を解決できず resume 不能
)

// InboxItem は判断待ちの 1 件。Command は「次に打つべきコマンド」。
//
// C6.3(design-c63 §4): ホームは「日本語の文 + 主ボタン + 判断の根拠」で構成する。
// 文も根拠バッジもここ(サーバ側)で作る — UI は受け取った文字列を並べるだけ。
type InboxItem struct {
	Kind    string   `json:"kind"`
	Ref     string   `json:"ref"`
	Project string   `json:"project,omitempty"`
	Title   string   `json:"title"`
	Detail  string   `json:"detail,omitempty"`
	Choices []string `json:"choices,omitempty"`
	Command string   `json:"command"`

	// Sentence は「あなたが何を判断するのか」の日本語の文(ホームの見出し)。
	Sentence string `json:"sentence"`
	// Evidence は判断の根拠バッジ(検証 OK・レビュー済み・水準 など)。
	Evidence []string `json:"evidence,omitempty"`
	// Action は主ボタンへそのまま表示する内部動詞。空なら閲覧のみ。
	Action string `json:"action,omitempty"`
	// ReviewKind は Action=review のとき記録する review kind。
	ReviewKind string `json:"review_kind,omitempty"`
	// DiffRef はその場で差分を展開できる Change 参照(あれば)。
	DiffRef string `json:"diff_ref,omitempty"`
	// RequestRef は依頼詳細への導線(依頼に紐づく項目のみ)。
	RequestRef string `json:"request_ref,omitempty"`
	// RunRef は実行の詳細への導線(run に紐づく項目のみ)。
	RunRef string `json:"run_ref,omitempty"`
}

// InboxResult は `cst inbox --json` の出力。
type InboxResult struct {
	Items    []InboxItem `json:"items"`
	Warnings []string    `json:"warnings"`
}

var kindLabels = map[string]string{
	KindApproveWait:   "実行承認待ち",
	KindSubmitWait:    "submit 待ち",
	KindBlocked:       "blocked",
	KindAcceptWait:    "受入待ち",
	KindAttention:     "要確認(宙ぶらりん・設定不足)",
	KindPartial:       "部分進行",
	KindNoOutcome:     "成果なし succeeded",
	KindInvalidOutput: "出力不正",
	KindReviewStuck:   "レビュー膠着",
	KindReviewUnable:  "レビュー修正不能",
}

var kindOrder = []string{
	KindBlocked, KindReviewStuck, KindReviewUnable, KindPartial, KindApproveWait,
	KindSubmitWait, KindAcceptWait, KindAttention, KindNoOutcome, KindInvalidOutput,
}

// sectionsAllMissing は run の出力セクションが 1 つも抽出できていないか(sections.json はあるが空)。
func sectionsAllMissing(detail *RunDetail) bool {
	if detail == nil || detail.Sections == nil {
		return false
	}
	return len(detail.Sections.Sections) == 0
}

var choicePattern = regexp.MustCompile(`^\s*(?:[-*・]|\d+[.)])\s*(.+?)\s*$`)

// blockedChoices は blocked の detail から選択肢を取り出す(出力契約でエージェントに 2〜3+推奨を求めている)。
func blockedChoices(detail string) []string {
	choices := []string{}
	for _, line := range strings.Split(strings.ReplaceAll(detail, "\r\n", "\n"), "\n") {
		if match := choicePattern.FindStringSubmatch(line); match != nil {
			choices = append(choices, match[1])
		}
	}
	return choices
}

// resolveChoices は resolve が提示する選択肢。詰まりの記述が無い run(failed)には既定を出す。
func resolveChoices(detail string) []string {
	if choices := blockedChoices(detail); len(choices) > 0 {
		return choices
	}
	return []string{"そのまま再開する"}
}

// Inbox は判断待ちを導出する。照合表と同じ結合状態モデルから、
// 「自動で進められないもの」だけを分類して並べる。
func Inbox(state *State) InboxResult {
	result := InboxResult{Items: []InboxItem{}}
	rows := state.join()
	worktrees := newWorktreeSnapshotCache()

	for _, row := range rows {
		request := row.Request
		if request.Status == "ready" && len(row.Runs) == 0 && row.RepoPath != "" {
			registered, listErr := worktrees.list(row.RepoPath)
			if workspace, found := findRequestLeaseIn(registered, request.ID); listErr == nil && found {
				result.Items = append(result.Items, InboxItem{
					Kind: KindPartial, Ref: request.ID, Project: request.Project, Title: request.Title,
					Detail: "貸与 worktree はありますが run がありません: " + workspace,
					Command: "cst reconcile --once  (中止する場合: forge -C " +
						quoteArg(row.RepoPath) + " return " + quoteArg(workspace) + ")",
					Sentence:   quoteRequest(request) + " は作業場所の貸与後に中断しています。再開または返却してください。",
					Evidence:   []string{"貸与済み worktree", "対応する run なし"},
					RequestRef: request.ID,
				})
			}
		}
		// (a) 実行承認待ち: draft(backlog は判断待ちではない)
		if request.Status == "draft" && !request.Backlog {
			result.Items = append(result.Items, InboxItem{
				Kind:       KindApproveWait,
				Ref:        request.ID,
				Project:    request.Project,
				Title:      request.Title,
				Detail:     "水準 " + request.Level,
				Command:    "cst approve " + request.ID,
				Sentence:   quoteRequest(request) + " の実行を許可しますか?",
				Evidence:   approveEvidence(row),
				Action:     "approve",
				RequestRef: request.ID,
			})
		}
		// (d) 受入待ち: merged Change を持つ in_progress の依頼(自動受入の条件を満たさないもの)
		if request.Status == "in_progress" && len(mergedChanges(row.Changes)) > 0 {
			if ok, reason := state.autoAcceptable(row); !ok {
				merged := mergedChanges(row.Changes)
				refs := changeRefs(merged)
				result.Items = append(result.Items, InboxItem{
					Kind:       KindAcceptWait,
					Ref:        request.ID,
					Project:    request.Project,
					Title:      request.Title,
					Detail:     "merged: " + strings.Join(refs, ", "),
					Command:    "cst accept " + request.ID,
					Sentence:   quoteRequest(request) + " を受け入れて完了にしますか?",
					Evidence:   acceptEvidence(request, merged, reason),
					Action:     "accept",
					DiffRef:    firstRef(refs),
					RequestRef: request.ID,
				})
			}
		}
		// (e) 宙ぶらりんリンク・設定不足
		for _, dangling := range row.Dangling {
			result.Items = append(result.Items, InboxItem{
				Kind:       KindAttention,
				Ref:        request.ID,
				Project:    request.Project,
				Title:      request.Title,
				Detail:     "参照先が見つかりません: " + dangling,
				Command:    "track show " + request.ID,
				Sentence:   quoteRequest(request) + " の参照先が見つかりません。確認してください。",
				Evidence:   []string{"参照先が見つかりません: " + dangling},
				RequestRef: request.ID,
			})
		}
		if request.Status != "done" && request.Status != "cancelled" && !request.Backlog {
			for _, missing := range row.Missing {
				result.Items = append(result.Items, InboxItem{
					Kind:       KindAttention,
					Ref:        request.ID,
					Project:    request.Project,
					Title:      request.Title,
					Detail:     "設定不足: " + missing,
					Command:    "設定を追加してください: " + state.cfg.Path,
					Sentence:   quoteRequest(request) + " は設定が足りないため進みません。設定を確認してください。",
					Evidence:   []string{"設定不足: " + missing},
					RequestRef: request.ID,
				})
			}
		}
	}

	// (b) submit 待ち: agent → operator → human の順序で、次の確認だけを提示する。
	for _, change := range state.Changes {
		if !state.submitWaiting(change) {
			continue
		}
		rule := state.submitRuleFor(change.Repo, change.Level)
		nextKind := rule.nextRequiredKind(change)
		detail := "水準 " + change.Level
		if rule.Verify {
			detail += " / verify green"
		} else {
			detail += " / verify 不要"
		}
		if nextKind == "" {
			detail += " / 必須 review pass"
		} else {
			detail += " / 次の確認待ち(kind: " + nextKind + ")"
		}
		if agent := change.currentAgentReview(); agent != nil && agent.Notes != nil {
			detail += "\nagent 所見:\n" + strings.TrimSpace(*agent.Notes)
		}
		if nextKind != "" {
			detail += "\nreview: cst review " + change.Ref +
				" --verdict pass --by <name> --kind " + nextKind
		}
		command := "cst submit " + change.Ref
		sentence := quoteChange(state, change) + " の変更を取り込みますか?"
		action := "submit"
		if nextKind != "" {
			command = "cst review " + change.Ref +
				" --verdict pass --by <name> --kind " + nextKind
			sentence = quoteChange(state, change) + " の " + nextKind + " review を記録しますか?"
			action = "review"
		}
		item := InboxItem{
			Kind:       KindSubmitWait,
			Ref:        change.Ref,
			Project:    change.Repo,
			Title:      change.Title,
			Detail:     detail,
			Command:    command,
			Sentence:   sentence,
			Evidence:   changeEvidence(change, rule),
			Action:     action,
			ReviewKind: nextKind,
			DiffRef:    change.Ref,
		}
		if task := taskOf(change.Task); task != "" {
			item.RequestRef = task
		}
		result.Items = append(result.Items, item)
	}

	// (h/i) review loop escalation. Both classifications are derived from
	// forge reviews and Request links; no additional state ledger is used.
	for _, change := range state.Changes {
		review := change.currentAgentReview()
		if change.Status != "open" || review == nil || review.Verdict != "needs_fix" {
			continue
		}
		if change.agentReviewCount() >= state.cfg.AgentReviewMaxRounds {
			detail := allAgentReviewNotes(change)
			result.Items = append(result.Items, InboxItem{
				Kind: KindReviewStuck, Ref: change.Ref, Project: change.Repo, Title: change.Title,
				Detail: detail, Command: "cst show " + change.Ref + "  (修正をやり直す: cst rerun <run-id>)",
				Sentence: "Agent レビューが上限に達しました。全所見と差分を確認してください。",
				Evidence: []string{"agent review " + itoa(change.agentReviewCount()) + " 回", "上限 " + itoa(state.cfg.AgentReviewMaxRounds) + " 回"},
				DiffRef:  change.Ref, RequestRef: taskOf(change.Task),
			})
			continue
		}
		implementation, detail := state.implementationRun(change, rows)
		resumable := implementation != nil && detail != nil
		if resumable {
			sessionID := detail.Status.SessionID
			if sessionID == nil {
				sessionID = detail.Manifest.SessionID
			}
			resumable = sessionID != nil && strings.TrimSpace(*sessionID) != ""
		}
		if !resumable {
			runID := "<元run-id>"
			if implementation != nil {
				runID = implementation.RunID
			}
			result.Items = append(result.Items, InboxItem{
				Kind: KindReviewUnable, Ref: change.Ref, Project: change.Repo, Title: change.Title,
				Detail:  "元の実装 run または session id が見つからず resume できません。\n" + allAgentReviewNotes(change),
				Command: "cst rerun " + runID, Sentence: "レビュー修正を元セッションへ追送できません。再実行してください。",
				Evidence: []string{"agent verdict: needs_fix", "resume session なし"},
				DiffRef:  change.Ref, RequestRef: taskOf(change.Task), RunRef: runID,
			})
		}
	}

	// (c) blocked / failed な run(選択肢付き)
	for _, run := range state.Runs {
		if run.Status != "blocked" && run.Status != "failed" {
			continue
		}
		detail := ""
		if info := state.runDetail(run.RunID); info != nil && info.Status.Blocked != nil {
			detail = info.Status.Blocked.Detail
		}
		choices := resolveChoices(detail)
		title := taskOf(run.Task)
		if title == "" {
			title = run.Profile
		}
		item := InboxItem{
			Kind:    KindBlocked,
			Ref:     run.RunID,
			Title:   title,
			Detail:  strings.TrimSpace(firstLine(detail)),
			Choices: choices,
			Command: "cst resolve " + run.RunID + " --choice 1",
			Action:  "resolve",
			RunRef:  run.RunID,
			Evidence: []string{
				"実行の状態: " + run.Status,
				"選択肢 " + itoa(len(choices)) + " 件",
			},
		}
		if item.Detail == "" {
			item.Detail = run.Status
		}
		if task := taskOf(run.Task); task != "" {
			if request, ok := state.request(task); ok {
				item.Project = request.Project
				item.RequestRef = request.ID
				item.Sentence = quoteRequest(request) + " の実行が詰まっています。どう進めますか?"
			}
		}
		if item.Sentence == "" {
			item.Sentence = "実行 " + run.RunID + " が詰まっています。どう進めますか?"
		}
		result.Items = append(result.Items, item)
	}

	// (g) 出力不正: invalid_output。終端 Request に紐づく run は成果なし succeeded と同様に除外する。
	terminalRuns := state.terminalLinkedRuns()
	for _, run := range state.Runs {
		if run.Status != "invalid_output" || terminalRuns[run.RunID] {
			continue
		}
		requestRef := taskOf(run.Task)
		var request *Request
		if requestRef != "" {
			if found, ok := state.request(requestRef); ok {
				request = &found
				if found.Status == "done" || found.Status == "cancelled" {
					continue
				}
			}
		}
		title := requestRef
		if title == "" {
			title = run.Profile
		}
		item := InboxItem{
			Kind: KindInvalidOutput, Ref: run.RunID, Title: title,
			Detail:  "構造化成果が不正で、Markdown の出力セクションも全て欠落しています",
			Command: "runner --home " + state.cfg.RunnerHome + " resume " + run.RunID + " --input <指示.md>",
			Action:  "resume", RunRef: run.RunID,
			Evidence: []string{"実行の状態: invalid_output", "成果の schema 検証に失敗"},
		}
		if request != nil {
			item.Project = request.Project
			item.RequestRef = request.ID
			item.Sentence = quoteRequest(*request) + " の出力形式が不正です。追加の指示を送りますか?"
		} else {
			item.Sentence = "実行 " + run.RunID + " の出力形式が不正です。追加の指示を送りますか?"
		}
		result.Items = append(result.Items, item)
	}

	// (f) 成果なし succeeded: run succeeded・対応 worktree に変更なし(または worktree 消滅)・sections 全欠落。
	// reconcile はこの状態を勝手に進めない(人間判断)。次の一手として runner resume の導線を添える。
	// 判定そのものは stage.go の noOutcomeRuns()(ステージの「詰まり」と共有する)。
	noOutcome := state.noOutcomeRuns()
	for _, run := range state.Runs {
		if !noOutcome[run.RunID] {
			continue
		}
		title := taskOf(run.Task)
		if title == "" {
			title = run.Profile
		}
		item := InboxItem{
			Kind:    KindNoOutcome,
			Ref:     run.RunID,
			Title:   title,
			Detail:  "succeeded だが worktree に変更が無く(または worktree 消滅)、出力セクションも全て欠落しています",
			Command: "runner --home " + state.cfg.RunnerHome + " resume " + run.RunID + " --input <指示.md>",
			Action:  "resume",
			RunRef:  run.RunID,
			Evidence: []string{
				"作業場所に変更がありません",
				"出力セクションが全て欠落しています",
			},
		}
		if task := taskOf(run.Task); task != "" {
			if request, ok := state.request(task); ok {
				item.Project = request.Project
				item.RequestRef = request.ID
				item.Sentence = quoteRequest(request) + " の実行は成果なしで終わりました。追加の指示を送りますか?"
			}
		}
		if item.Sentence == "" {
			item.Sentence = "実行 " + run.RunID + " は成果なしで終わりました。追加の指示を送りますか?"
		}
		result.Items = append(result.Items, item)
	}

	result.Warnings = state.tools.warnings
	if result.Warnings == nil {
		result.Warnings = []string{}
	}
	return result
}

// --- 日本語の文と根拠バッジ(design-c63 §4) ---------------------------------

func itoa(value int) string { return strconv.Itoa(value) }

// quoteRequest は「T-0005「タイトル」」の形(文の主語)。
func quoteRequest(request Request) string {
	if strings.TrimSpace(request.Title) == "" {
		return request.ID
	}
	return request.ID + "「" + truncate(request.Title, 40) + "」"
}

// quoteChange は Change の文の主語。依頼が分かるならそちらを優先する(人間の単位は依頼)。
func quoteChange(state *State, change Change) string {
	if task := taskOf(change.Task); task != "" {
		if request, ok := state.request(task); ok {
			return quoteRequest(request) + "(" + change.Ref + ")"
		}
	}
	if strings.TrimSpace(change.Title) == "" {
		return change.Ref
	}
	return change.Ref + "「" + truncate(change.Title, 40) + "」"
}

func firstRef(refs []string) string {
	if len(refs) == 0 {
		return ""
	}
	return refs[0]
}

// approveEvidence は「なぜいま実行を許可してよいか」の材料。
func approveEvidence(row Joined) []string {
	evidence := []string{"保護水準 " + row.Request.Level}
	if row.Request.Project != "" {
		evidence = append(evidence, "対象 "+row.Request.Project)
	}
	if row.Profile != "" {
		evidence = append(evidence, "実行プロファイル "+row.Profile)
	}
	if strings.Contains(row.Request.Body, "受入条件") {
		evidence = append(evidence, "契約に受入条件あり")
	} else {
		evidence = append(evidence, "契約に受入条件が書かれていません")
	}
	if len(row.Request.Links.DependsOn) > 0 {
		evidence = append(evidence, "先行する依頼 "+itoa(len(row.Request.Links.DependsOn))+" 件")
	}
	return evidence
}

// changeEvidence は「なぜいま取り込んでよいか」の材料(検証 OK・レビュー・提出版)。
func changeEvidence(change Change, rule SubmitRule) []string {
	evidence := []string{"保護水準 " + change.Level}
	if !rule.Verify {
		evidence = append(evidence, "検証 不要")
	} else {
		switch {
		case !change.verifyRun():
			evidence = append(evidence, "検証 未実行")
		case change.verifyGreen():
			evidence = append(evidence, "検証 OK")
		default:
			evidence = append(evidence, "検証 NG")
		}
	}
	evidence = append(evidence, submitRuleEvidence(change, rule)...)
	if ps := change.latestPs(); ps > 0 {
		evidence = append(evidence, "提出版 ps"+itoa(ps))
	}
	return evidence
}

func submitRuleEvidence(change Change, rule SubmitRule) []string {
	if len(rule.Require) == 0 {
		return []string{"必須 review なし"}
	}
	if missing := rule.missingKinds(change); len(missing) > 0 {
		return []string{"必須 review 未記録(kind: " + strings.Join(missing, " / ") + ")"}
	} else {
		return []string{"必須 review OK(kind: " + strings.Join(rule.Require, " / ") + ")"}
	}
}

func allAgentReviewNotes(change Change) string {
	parts := []string{}
	for _, review := range change.Reviews {
		if normalizedReviewKind(review.Kind) != "agent" {
			continue
		}
		text := fmt.Sprintf("ps%d %s by %s", review.Ps, review.Verdict, review.By)
		if review.Notes != nil && strings.TrimSpace(*review.Notes) != "" {
			text += "\n" + strings.TrimSpace(*review.Notes)
		}
		parts = append(parts, text)
	}
	return strings.Join(parts, "\n\n")
}

// acceptEvidence は「なぜいま受け入れてよいか」の材料(取り込み済みの変更と自動受入に足りない条件)。
func acceptEvidence(request Request, merged []Change, reason string) []string {
	evidence := []string{"保護水準 " + request.Level}
	for _, change := range merged {
		mark := "検証 未実行"
		if change.verifyRun() {
			mark = "検証 NG"
			if change.verifyGreen() {
				mark = "検証 OK"
			}
		}
		evidence = append(evidence, "取り込み済み "+change.Ref+"("+mark+")")
	}
	if strings.TrimSpace(reason) != "" {
		evidence = append(evidence, "自動では受け入れません: "+reason)
	}
	return evidence
}

// WriteInbox は人間向けの inbox 表示。
func WriteInbox(out io.Writer, result InboxResult) {
	if len(result.Items) == 0 {
		fmt.Fprintln(out, "判断待ちはありません")
	}
	for _, kind := range kindOrder {
		items := []InboxItem{}
		for _, item := range result.Items {
			if item.Kind == kind {
				items = append(items, item)
			}
		}
		if len(items) == 0 {
			continue
		}
		fmt.Fprintf(out, "## %s(%d)\n", kindLabels[kind], len(items))
		for _, item := range items {
			project := ""
			if item.Project != "" {
				project = " [" + item.Project + "]"
			}
			fmt.Fprintf(out, "  %s%s %s\n", item.Ref, project, truncate(item.Title, 60))
			if item.Detail != "" {
				fmt.Fprintf(out, "    %s\n", truncate(item.Detail, 100))
			}
			for index, choice := range item.Choices {
				fmt.Fprintf(out, "    %d) %s\n", index+1, truncate(choice, 90))
			}
			fmt.Fprintf(out, "    → %s\n", item.Command)
		}
		fmt.Fprintln(out)
	}
	for _, warning := range result.Warnings {
		fmt.Fprintf(out, "警告: %s\n", warning)
	}
}
