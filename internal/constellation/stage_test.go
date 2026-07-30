package constellation

// C6.3: ステージ導出のテーブルテスト(design-c63 §実装ノート)。
// 内部状態の組合せ → stage を網羅する。とくに「あなたの確認待ち」(取り込み待ち / 受入待ち)と
// 「詰まり」(blocked / failed / 成果なし。横断で、終わった依頼には出さない)を全パターン確かめる。

import "testing"

func TestDeriveStageTable(t *testing.T) {
	cases := []struct {
		name         string
		in           stageInput
		wantStage    string
		wantProgress string
	}{
		// --- 進行の 7 段 ---
		{"起票中(実行の許可待ち)", stageInput{Status: "draft"}, StageBacklog, StageBacklog},
		{"起票中(候補)", stageInput{Status: "draft", Backlog: true}, StageBacklog, StageBacklog},
		{"実行待ち", stageInput{Status: "ready"}, StageWaiting, StageWaiting},
		{"実行中(run running)", stageInput{Status: "in_progress", Running: true}, StageRunning, StageRunning},
		{"実行中(ready のまま run が走り出した)", stageInput{Status: "ready", Running: true}, StageRunning, StageRunning},
		{"実行中(run は終わり回収待ち)", stageInput{Status: "in_progress"}, StageRunning, StageRunning},
		{"検証中(open Change)", stageInput{Status: "in_progress", OpenChanges: 1}, StageVerifying, StageVerifying},
		{
			"検証中(merged と open が混在。open が残るあいだは検証中)",
			stageInput{Status: "in_progress", OpenChanges: 1, MergedChanges: 1},
			StageVerifying, StageVerifying,
		},
		{"取り込み済み", stageInput{Status: "in_progress", MergedChanges: 1}, StageMerged, StageMerged},
		{"完了", stageInput{Status: "done", MergedChanges: 1}, StageDone, StageDone},

		// --- あなたの確認待ち(submit / 受入待ち) ---
		{
			"確認待ち: 取り込み待ち(open Change の人間レビュー)",
			stageInput{Status: "in_progress", OpenChanges: 1, AwaitingSubmit: true},
			StageReview, StageReview,
		},
		{
			"確認待ち: 受入待ち(merged だが自動受入不可)",
			stageInput{Status: "in_progress", MergedChanges: 1, AwaitingAccept: true},
			StageReview, StageReview,
		},
		{
			"確認待ち: 取り込み待ちと受入待ちが同時(先に取り込みの判断)",
			stageInput{Status: "in_progress", OpenChanges: 1, MergedChanges: 1, AwaitingSubmit: true, AwaitingAccept: true},
			StageReview, StageReview,
		},
		{
			"確認待ち: run が走っていても人間の判断が先",
			stageInput{Status: "in_progress", Running: true, OpenChanges: 1, AwaitingSubmit: true},
			StageReview, StageReview,
		},

		// --- 詰まり(横断。進行段は保つ) ---
		{"詰まり: 起票直後", stageInput{Status: "draft", Stuck: true}, StageStuck, StageBacklog},
		{"詰まり: 実行待ち", stageInput{Status: "ready", Stuck: true}, StageStuck, StageWaiting},
		{"詰まり: 実行中(blocked / failed な run)", stageInput{Status: "in_progress", Running: true, Stuck: true}, StageStuck, StageRunning},
		{"詰まり: 成果なし succeeded(run は終わっている)", stageInput{Status: "in_progress", Stuck: true}, StageStuck, StageRunning},
		{"詰まり: 検証中", stageInput{Status: "in_progress", OpenChanges: 1, Stuck: true}, StageStuck, StageVerifying},
		{
			"詰まり: 確認待ちの依頼で別の run が詰まった",
			stageInput{Status: "in_progress", OpenChanges: 1, AwaitingSubmit: true, Stuck: true},
			StageStuck, StageReview,
		},
		{
			"詰まり: 取り込み済みの依頼で別の run が詰まった",
			stageInput{Status: "in_progress", MergedChanges: 1, Stuck: true},
			StageStuck, StageMerged,
		},
		{"詰まりは終わった依頼には出さない(完了)", stageInput{Status: "done", Stuck: true}, StageDone, StageDone},

		// --- 中止(横断。すべてに優先する) ---
		{"中止", stageInput{Status: "cancelled"}, StageCancelled, StageBacklog},
		{"中止: 詰まりより優先", stageInput{Status: "cancelled", Stuck: true}, StageCancelled, StageBacklog},
		{
			"中止: 進行段は残る(open Change のまま中止)",
			stageInput{Status: "cancelled", OpenChanges: 1},
			StageCancelled, StageVerifying,
		},
	}

	for _, item := range cases {
		t.Run(item.name, func(t *testing.T) {
			stage, progress := deriveStage(item.in)
			if stage != item.wantStage {
				t.Fatalf("stage が違います: %s(want %s)\n入力: %+v", stage, item.wantStage, item.in)
			}
			if progress != item.wantProgress {
				t.Fatalf("進行段が違います: %s(want %s)\n入力: %+v", progress, item.wantProgress, item.in)
			}
		})
	}
}

// 進行段はプログレス表示(●●●○○)の位置になるので、順序が設計どおりであること。
func TestStageOrderIsProgress(t *testing.T) {
	want := []string{
		StageBacklog, StageWaiting, StageRunning, StageVerifying, StageReview, StageMerged, StageDone,
	}
	if len(stageOrder) != len(want) {
		t.Fatalf("進行段の数: %d", len(stageOrder))
	}
	for index, stage := range want {
		if stageOrder[index] != stage {
			t.Fatalf("進行段 %d: %s(want %s)", index, stageOrder[index], stage)
		}
		if stageIndex(stage) != index {
			t.Fatalf("stageIndex(%s) = %d(want %d)", stage, stageIndex(stage), index)
		}
	}
	// 横断ステージは進行段に含めない(プログレスの段数を増やさない)。
	for _, stage := range crossStageOrder {
		if containsString(stageOrder, stage) {
			t.Fatalf("横断ステージ %s が進行段に混ざっています", stage)
		}
	}
	wantCodes := []string{
		"backlog", "waiting", "running", "verifying", "review", "merged", "done", "stuck", "cancelled",
	}
	gotCodes := stageCodes()
	if len(gotCodes) != len(wantCodes) {
		t.Fatalf("stageCodes() の件数 = %d(want %d)", len(gotCodes), len(wantCodes))
	}
	for index, want := range wantCodes {
		if gotCodes[index] != want {
			t.Fatalf("stageCodes()[%d] = %q(want %q)", index, gotCodes[index], want)
		}
	}
}
