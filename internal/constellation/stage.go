package constellation

// C6.6: 統合ステージ写像(design-c66 §1)。
// 内部の複合状態(依頼の status × Change の状態 × run の状態 × 水準ごとの submit 規則)を
// 安定した英語コードへ畳む。導出はここ(= conductor の結合モデル = サーバ側)に閉じ、
// UI は返されたコードをそのまま出す(フロントはロジックゼロ)。

import "strings"

// ステージ(design-c66 §1)。進行の 7 段と、横断の 2 つ(stuck / cancelled)。
const (
	StageBacklog   = "backlog"   // 起票中(実行の許可待ち・backlog)
	StageWaiting   = "waiting"   // 実行待ち
	StageRunning   = "running"   // 実行中
	StageVerifying = "verifying" // 検証中(Change open・verify 未 / 実行中)
	StageReview    = "review"    // 人間の確認待ち(取り込み待ち / 受入待ち)
	StageMerged    = "merged"    // 取り込み済み
	StageDone      = "done"      // 完了
	StageStuck     = "stuck"     // 詰まり(横断)
	StageCancelled = "cancelled" // 中止(横断)
)

// stageOrder は進行の順序(プログレス表示 ●●●○○ の基準)。横断ステージは含まない。
var stageOrder = []string{
	StageBacklog, StageWaiting, StageRunning, StageVerifying, StageReview, StageMerged, StageDone,
}

// crossStageOrder は進行順を持たない横断ステージ。
var crossStageOrder = []string{StageStuck, StageCancelled}

// stageCodes は API が選択肢として返す安定コード。呼び出し側が変更できない写しを返す。
func stageCodes() []string {
	codes := make([]string, 0, len(stageOrder)+len(crossStageOrder))
	codes = append(codes, stageOrder...)
	codes = append(codes, crossStageOrder...)
	return codes
}

// StageInfo は 1 依頼のステージ(status / requests 系の応答に付加する)。
type StageInfo struct {
	// Stage は写像後のステージ(上の定数)。
	Stage string `json:"stage"`
	// Note は進行中タブに出す一言(「検証中: verify の実行を待っています」など)。
	Note string `json:"note,omitempty"`
	// Index / Total はプログレス表示の位置(横断ステージでも「どこまで進んだか」を示す)。
	Index int `json:"index"`
	Total int `json:"total"`
	// Blocked は詰まり(赤バッジで最上部に出す)。
	Blocked bool `json:"blocked"`
}

// stageInput はステージ導出の入力(内部状態の組合せ)。
// 導出を純粋関数にしてテーブルテストできるようにするための境界。
type stageInput struct {
	// Status は依頼の status(draft / ready / in_progress / done / cancelled)。
	Status string
	// Backlog は候補として置かれた依頼(判断待ちではない)。
	Backlog bool
	// Stuck は blocked / failed な run、または「成果なし succeeded」。
	Stuck bool
	// Running は running な run がある。
	Running bool
	// OpenChanges / MergedChanges は紐づく Change の状態別件数。
	OpenChanges   int
	MergedChanges int
	// AwaitingSubmit は open Change が水準の条件を満たし、人間のレビュー / 取り込みを待っている。
	AwaitingSubmit bool
	// AwaitingAccept は merged Change があるが自動受入の条件を満たさない(人間の受入待ち)。
	AwaitingAccept bool
}

// deriveStage は内部状態の組合せから人間向けステージを決める(design-c63 §2 の写像表)。
//
//	中止               … status == cancelled
//	完了               … status == done
//	詰まり             … blocked / failed な run・成果なし succeeded(横断。終わった依頼には出さない)
//	あなたの確認待ち   … 取り込み待ち(open Change の人間レビュー)/ 受入待ち(merged だが自動受入不可)
//	取り込み済み       … merged Change だけが残る
//	検証中             … open Change がある
//	実行中             … running な run がある / status == in_progress
//	実行待ち           … status == ready
//	起票中             … それ以外(draft / backlog)
//
// progress は横断ステージ(詰まり / 中止)のときも「どこまで進んだか」を示す進行段。
func deriveStage(in stageInput) (stage, progress string) {
	progress = progressStage(in)
	switch {
	case in.Status == "cancelled":
		return StageCancelled, progress
	case in.Status == "done":
		return StageDone, progress
	case in.Stuck:
		return StageStuck, progress
	}
	return progress, progress
}

// progressStage は横断ステージを除いた進行段(cancelled / 詰まりでも「どこまで進んだか」を出す)。
func progressStage(in stageInput) string {
	switch {
	case in.Status == "done":
		return StageDone
	case in.AwaitingSubmit || in.AwaitingAccept:
		return StageReview
	case in.MergedChanges > 0 && in.OpenChanges == 0:
		return StageMerged
	case in.OpenChanges > 0:
		return StageVerifying
	case in.Running || in.Status == "in_progress":
		return StageRunning
	case in.Status == "ready":
		return StageWaiting
	default:
		return StageBacklog
	}
}

func stageIndex(stage string) int {
	for index, name := range stageOrder {
		if name == stage {
			return index
		}
	}
	return 0
}

// --- 結合状態からの導出 -----------------------------------------------------

// submitWaiting は open Change が「次の operator/human 確認待ち」または
// 人間の関与が必要な規則の最終 submit 待ちか(inbox 分類 b と同じ規則)。
func (s *State) submitWaiting(change Change) bool {
	if change.Status != "open" {
		return false
	}
	rule := s.submitRuleFor(change.Repo, change.Level)
	if rule.Verify && !change.verifyGreen() {
		return false
	}
	switch rule.nextRequiredKind(change) {
	case "operator", "human":
		return true
	case "agent":
		return false
	default:
		return rule.requiresHumanAction()
	}
}

// noOutcomeRuns は「成果なし succeeded」な run(inbox 分類 f とステージの詰まり判定で共有する)。
// worktree の git 読みを含むので State ごとに 1 度だけ計算して覚える。
func (s *State) noOutcomeRuns() map[string]bool {
	if s.noOutcome != nil {
		return s.noOutcome
	}
	found := map[string]bool{}
	s.noOutcome = found

	defaultBranchOf := map[string]string{}
	terminalLinkedRuns := s.terminalLinkedRuns()
	for _, row := range s.join() {
		for _, run := range row.Runs {
			if row.RepoLabel != "" {
				defaultBranchOf[run.RunID] = s.Repos[row.RepoLabel].DefaultBranch
			}
		}
	}
	for _, run := range s.Runs {
		if run.Status != "succeeded" || terminalLinkedRuns[run.RunID] {
			continue
		}
		detail := s.runDetail(run.RunID)
		if !sectionsAllMissing(detail) {
			continue
		}
		workspace := ""
		if detail != nil {
			workspace = detail.Manifest.Workspace
		}
		if workspace == "" {
			continue // workspace の記録が無いものは判定できない(tolerant に見送る)
		}
		if _, dirty, ahead, ok := workspaceState(workspace, defaultBranchOf[run.RunID]); ok && (dirty || ahead > 0) {
			continue // 回収すべき成果がある(照合表 行 2 の担当)
		}
		found[run.RunID] = true
	}
	return found
}

func (s *State) terminalLinkedRuns() map[string]bool {
	terminalLinkedRuns := map[string]bool{}
	for _, request := range s.Requests {
		if request.Status != "done" && request.Status != "cancelled" {
			continue
		}
		for _, runID := range request.Links.Runs {
			terminalLinkedRuns[strings.TrimSpace(runID)] = true
		}
	}
	for _, run := range s.Runs {
		task := taskOf(run.Task)
		if task == "" {
			continue
		}
		if request, ok := s.request(task); ok && (request.Status == "done" || request.Status == "cancelled") {
			terminalLinkedRuns[run.RunID] = true
		}
	}
	return terminalLinkedRuns
}

// stageInputOf は 1 結合行から導出の入力を組み立てる。
func (s *State) stageInputOf(row Joined) stageInput {
	in := stageInput{Status: row.Request.Status, Backlog: row.Request.Backlog}
	noOutcome := s.noOutcomeRuns()
	for _, run := range row.Runs {
		switch run.Status {
		case "running":
			in.Running = true
		case "blocked", "failed", "invalid_output":
			in.Stuck = true
		}
		if noOutcome[run.RunID] {
			in.Stuck = true
		}
	}
	for _, change := range row.Changes {
		switch change.Status {
		case "open":
			in.OpenChanges++
			if s.submitWaiting(change) {
				in.AwaitingSubmit = true
			}
		case "merged":
			in.MergedChanges++
		}
	}
	if row.Request.Status == "in_progress" && in.MergedChanges > 0 {
		if ok, _ := s.autoAcceptable(row); !ok {
			in.AwaitingAccept = true
		}
	}
	return in
}

// stageOf は 1 依頼のステージ(表記と一言を含む)を導出する。
func (s *State) stageOf(row Joined) StageInfo {
	in := s.stageInputOf(row)
	stage, progress := deriveStage(in)
	return StageInfo{
		Stage:   stage,
		Note:    s.stageNote(row, stage, in),
		Index:   stageIndex(progress),
		Total:   len(stageOrder),
		Blocked: stage == StageStuck,
	}
}

// withStage はステージを付けた結合行を返す(応答用。join() 自体は軽いままにしておく)。
func (s *State) withStage(row Joined) Joined {
	row.Stage = s.stageOf(row)
	return row
}

// stageNote は「いま何が起きているか」の一言(design-c63 §2)。
func (s *State) stageNote(row Joined, stage string, in stageInput) string {
	switch stage {
	case StageCancelled:
		return "この依頼は中止しました"
	case StageDone:
		return "完了しました"
	case StageStuck:
		return s.stuckNote(row)
	case StageReview:
		if in.AwaitingSubmit {
			return "変更の取り込みを待っています(" + strings.Join(changeRefs(openChanges(row.Changes)), " / ") + ")"
		}
		return "受け入れを待っています(取り込み済み: " +
			strings.Join(changeRefs(mergedChanges(row.Changes)), " / ") + ")"
	case StageMerged:
		return "取り込み済みです(受入の処理を待っています)"
	case StageVerifying:
		return verifyingNote(openChanges(row.Changes))
	case StageRunning:
		if running := runningRuns(row.Runs); len(running) > 0 {
			return "実行中: " + running[0].RunID
		}
		if len(row.Runs) > 0 {
			return "実行が終わりました(成果の回収を待っています)"
		}
		return "作業中です"
	case StageWaiting:
		return "実行の順番を待っています"
	default:
		if row.Request.Backlog {
			return "候補として置かれています(実行の許可はまだです)"
		}
		return "実行の許可を待っています"
	}
}

// stuckNote は詰まりの理由(blocked の説明の 1 行目 / 成果なし)。
func (s *State) stuckNote(row Joined) string {
	noOutcome := s.noOutcomeRuns()
	for _, run := range row.Runs {
		if run.Status == "blocked" || run.Status == "failed" || run.Status == "invalid_output" {
			if detail := s.runDetail(run.RunID); detail != nil && detail.Status.Blocked != nil {
				if line := strings.TrimSpace(firstLine(detail.Status.Blocked.Detail)); line != "" {
					return truncate(line, 80)
				}
			}
			return "実行が " + run.Status + " で止まっています(" + run.RunID + ")"
		}
	}
	for _, run := range row.Runs {
		if noOutcome[run.RunID] {
			return "実行は終わりましたが成果がありません(" + run.RunID + ")"
		}
	}
	return "詰まっています"
}

// verifyingNote は検証中の一言(design-c63 の例「検証中: go test 実行中」に対応する位置)。
func verifyingNote(changes []Change) string {
	for _, change := range changes {
		switch {
		case !change.verifyRun():
			return "検証の実行を待っています(" + change.Ref + ")"
		case !change.verifyGreen():
			return "検証 NG です(" + change.Ref + ")"
		}
	}
	if len(changes) > 0 {
		return "検証 OK。取り込みの条件を確認しています(" + changes[0].Ref + ")"
	}
	return "検証中です"
}

func changeRefs(changes []Change) []string {
	refs := make([]string, 0, len(changes))
	for _, change := range changes {
		refs = append(refs, change.Ref)
	}
	return refs
}
