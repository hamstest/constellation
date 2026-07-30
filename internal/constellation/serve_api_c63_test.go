package constellation

// e2e(C6.3): 人間中心 UI のためのサーバ側追加(design-c63 §実装ノート)。
//  1. status / requests / request の応答にステージが付き、golden fixture の内部状態が設計の写像どおりに畳まれる
//  2. API のコードとサーバ生成文が表示契約どおりである
//  3. ホーム(inbox)の各項目が日本語の文 + 根拠バッジ + 主ボタンの動詞を持つ
//
// 既存 serve e2e と同じ流儀(TestMain がビルドした実バイナリ・一時 home・httptest 上の serve)。

import (
	"net/http"
	"strings"
	"testing"
)

// --- 1. ステージ付加 ---------------------------------------------------------

func TestServeAPIStageOnStatusAndRequests(t *testing.T) {
	f := goldenFixture(t)
	sf := newServeFixture(t, f)

	var status StatusResult
	decodeJSON(t, sf.mustGet("/api/status"), &status)
	stages := map[string]StageInfo{}
	for _, row := range status.Rows {
		stages[row.Request.ID] = row.Stage
	}

	// golden fixture の 10 依頼は照合表の 7 行を 1 度ずつ通る。その内部状態がどの人間向け
	// ステージへ畳まれるか(design-c63 §2 の写像)を依頼ごとに確かめる。
	want := map[string]string{
		"T-000001": StageWaiting,   // approve 済み・まだ走っていない
		"T-000002": StageBacklog,   // 実行の許可待ち
		"T-000003": StageWaiting,   // 設定不足だが status は ready
		"T-000004": StageRunning,   // run succeeded・回収前
		"T-000005": StageVerifying, // open Change・verify 未実行
		"T-000006": StageVerifying, // open Change・verify green(C 級は自動 submit へ)
		"T-000007": StageMerged,    // merged・自動受入できる
		"T-000008": StageReview,    // merged・A 級なので人間の受入待ち
		"T-000009": StageStuck,     // blocked な run
		"T-000010": StageReview,    // open Change・A 級・verify green → 取り込みの判断待ち
	}
	for id, expected := range want {
		got, ok := stages[id]
		if !ok {
			t.Fatalf("%s のステージがありません", id)
		}
		if got.Stage != expected {
			t.Fatalf("%s のステージ: %s(want %s / note %q)", id, got.Stage, expected, got.Note)
		}
		if got.Total != len(stageOrder) {
			t.Fatalf("%s のステージ進行: %+v", id, got)
		}
		if got.Note == "" {
			t.Fatalf("%s のステージに一言がありません: %+v", id, got)
		}
	}
	if !stages["T-000009"].Blocked {
		t.Fatalf("詰まりのフラグが立っていません: %+v", stages["T-000009"])
	}
	if stages["T-000005"].Blocked {
		t.Fatalf("詰まっていない依頼に詰まりのフラグが立っています: %+v", stages["T-000005"])
	}
	// 詰まりでも「どこまで進んだか」は残る(T-000009 は run が走った後なので実行中の段)。
	if stages["T-000009"].Index != stageIndex(StageRunning) {
		t.Fatalf("詰まりの進行段: %+v", stages["T-000009"])
	}

	// 一覧(記録タブ)は Request の写しを変えず、別立ての stages でステージを返す。
	var requests requestsResult
	decodeJSON(t, sf.mustGet("/api/requests"), &requests)
	if len(requests.Stages) != len(requests.Requests) {
		t.Fatalf("ステージの件数が依頼と一致しません: %d / %d", len(requests.Stages), len(requests.Requests))
	}
	if requests.Stages["T-000010"].Stage != StageReview {
		t.Fatalf("一覧のステージ: %+v", requests.Stages["T-000010"])
	}

	// 依頼詳細はステージと「いま出せる操作」を返す(UI はこれを人間語のボタンに写すだけ)。
	var detail requestResult
	decodeJSON(t, sf.mustGet("/api/request?id=T-000010"), &detail)
	if detail.Stage.Stage != StageReview {
		t.Fatalf("依頼詳細のステージ: %+v", detail.Stage)
	}
	if !containsString(detail.Actions, "accept") || !containsString(detail.Actions, "cancel") {
		t.Fatalf("依頼詳細の操作: %+v", detail.Actions)
	}
	var draft requestResult
	decodeJSON(t, sf.mustGet("/api/request?id=T-000002"), &draft)
	if !containsString(draft.Actions, "approve") {
		t.Fatalf("draft の操作に approve がありません: %+v", draft.Actions)
	}

	// show(依頼 / Change / run のどれから来ても)同じステージが付く。
	var shown ShowResult
	decodeJSON(t, sf.mustGet("/api/show?ref=T-000009"), &shown)
	if shown.Request == nil || shown.Request.Stage.Stage != StageStuck {
		t.Fatalf("show のステージ: %+v", shown.Request)
	}
	decodeJSON(t, sf.mustGet("/api/show?ref=demo:CH-000005"), &shown)
	if shown.Request == nil || shown.Request.Stage.Stage != StageReview {
		t.Fatalf("Change から辿った依頼のステージ: %+v", shown.Request)
	}
}

// 中止した依頼は横断ステージ「中止」になる(承認系の一周のあとで確かめる)。
func TestServeAPIStageAfterCancelAndAccept(t *testing.T) {
	f := goldenFixture(t)
	sf := newServeFixture(t, f)

	sf.mustPost("/api/cancel", map[string]any{"ref": "T-000009"})
	sf.mustPost("/api/accept", map[string]any{"id": "T-000008"})

	var status StatusResult
	decodeJSON(t, sf.mustGet("/api/status?fresh=1"), &status)
	stages := map[string]StageInfo{}
	for _, row := range status.Rows {
		stages[row.Request.ID] = row.Stage
	}
	if stages["T-000009"].Stage != StageCancelled {
		t.Fatalf("中止した依頼のステージ: %+v", stages["T-000009"])
	}
	if stages["T-000009"].Blocked {
		t.Fatalf("中止した依頼が詰まりのままです: %+v", stages["T-000009"])
	}
	if stages["T-000008"].Stage != StageDone {
		t.Fatalf("受け入れた依頼のステージ: %+v", stages["T-000008"])
	}
}

// --- 2. ホーム項目(日本語の文 + 根拠バッジ) --------------------------------

func TestServeAPIHomeItemsAreHumanSentences(t *testing.T) {
	f := goldenFixture(t)
	sf := newServeFixture(t, f)

	var inbox InboxResult
	decodeJSON(t, sf.mustGet("/api/inbox"), &inbox)
	if len(inbox.Items) == 0 {
		t.Fatalf("判断待ちがありません")
	}

	byRef := map[string]InboxItem{}
	for _, item := range inbox.Items {
		// すべての項目に日本語の文と CLI 併記が付く(design-c63 §4)。
		if strings.TrimSpace(item.Sentence) == "" {
			t.Fatalf("日本語の文が無い項目: %+v", item)
		}
		if !strings.ContainsAny(item.Sentence, "。?") {
			t.Fatalf("文になっていない項目: %q", item.Sentence)
		}
		if strings.TrimSpace(item.Command) == "" {
			t.Fatalf("CLI 併記が無い項目: %+v", item)
		}
		byRef[item.Kind+"/"+item.Ref] = item
	}

	// 次の必須確認: review 操作 + kind + 根拠(検証 OK / 次の必須 kind)+ その場で開ける差分。
	submit := byRef[KindSubmitWait+"/repo:CH-000005"]
	if submit.Ref == "" {
		t.Fatalf("取り込みの判断待ちがありません: %+v", inbox.Items)
	}
	if !strings.Contains(submit.Sentence, "operator review を記録しますか?") ||
		!strings.Contains(submit.Sentence, "T-000010") {
		t.Fatalf("review の文: %q", submit.Sentence)
	}
	if submit.Action != "review" || submit.ReviewKind != "operator" ||
		submit.DiffRef != "repo:CH-000005" {
		t.Fatalf("review の主ボタン・kind・差分: %+v", submit)
	}
	for _, want := range []string{"検証 OK", "必須 review 未記録(kind: operator)", "保護水準 A"} {
		if !containsString(submit.Evidence, want) {
			t.Fatalf("根拠バッジに %q がありません: %+v", want, submit.Evidence)
		}
	}
	if submit.RequestRef != "T-000010" {
		t.Fatalf("依頼への導線: %+v", submit)
	}

	// 実行の許可: 「許可しますか?」+ 水準と対象と契約の根拠。
	approve := byRef[KindApproveWait+"/T-000002"]
	if !strings.Contains(approve.Sentence, "実行を許可しますか?") || approve.Action != "approve" {
		t.Fatalf("実行の許可: %+v", approve)
	}
	if !containsString(approve.Evidence, "保護水準 B") || !containsString(approve.Evidence, "対象 demo") {
		t.Fatalf("実行の許可の根拠: %+v", approve.Evidence)
	}

	// 受入の判断: 「受け入れて完了にしますか?」+ 取り込み済みの変更と自動受入できない理由。
	accept := byRef[KindAcceptWait+"/T-000008"]
	if !strings.Contains(accept.Sentence, "受け入れて完了にしますか?") || accept.Action != "accept" {
		t.Fatalf("受入の判断: %+v", accept)
	}
	if accept.DiffRef == "" {
		t.Fatalf("受入の判断に差分の参照がありません: %+v", accept)
	}
	joined := strings.Join(accept.Evidence, " / ")
	if !strings.Contains(joined, "取り込み済み repo:CH-000004") || !strings.Contains(joined, "自動では受け入れません") {
		t.Fatalf("受入の根拠: %+v", accept.Evidence)
	}

	// 詰まり: 「どう進めますか?」+ 選択肢の件数、主ボタンは選択肢そのもの。
	blocked := byRef[KindBlocked+"/run-20260101000003-0003"]
	if !strings.Contains(blocked.Sentence, "詰まっています") || blocked.Action != "resolve" {
		t.Fatalf("詰まり: %+v", blocked)
	}
	if !containsString(blocked.Evidence, "選択肢 2 件") || blocked.RunRef == "" {
		t.Fatalf("詰まりの根拠: %+v", blocked)
	}

	// 要確認(設定不足)は理由がそのまま根拠になる。
	attention := byRef[KindAttention+"/T-000003"]
	if attention.Ref == "" || len(attention.Evidence) == 0 {
		t.Fatalf("要確認: %+v", attention)
	}

	// 判断はホームで完結できる: 主ボタンの動詞が実在する API へ写せること。
	for _, item := range inbox.Items {
		switch item.Action {
		case "", "resume":
		case "approve", "accept", "submit", "resolve", "review":
			if code, body := sf.get("/api/inbox"); code != http.StatusOK {
				t.Fatalf("inbox が読めません: %d %s", code, body)
			}
		default:
			t.Fatalf("未知の主ボタン: %+v", item)
		}
	}
}

// 成果なし succeeded の項目も日本語の文 + 根拠 + 追送の導線を持つ。
func TestServeAPIHomeNoOutcomeItem(t *testing.T) {
	f := newFixture(t, "exit 0")
	dir := f.forge("lease") // 何も変更しない(回収すべき成果が無い)
	f.track("new", "--title", "成果の無い実行", "--project", "demo", "--level", "C")
	f.track("approve", "T-000001")
	f.track("start", "T-000001")
	f.fabricateRun(fakeRun{
		id: "run-20260101000005-0005", status: "succeeded", task: "T-000001",
		workspace: dir, sections: map[string]string{},
	})
	sf := newServeFixture(t, f)

	var inbox InboxResult
	decodeJSON(t, sf.mustGet("/api/inbox"), &inbox)
	found := InboxItem{}
	for _, item := range inbox.Items {
		if item.Kind == KindNoOutcome {
			found = item
		}
	}
	if found.Ref == "" {
		t.Fatalf("成果なしの項目がありません: %+v", inbox.Items)
	}
	if !strings.Contains(found.Sentence, "成果なしで終わりました") || found.Action != "resume" {
		t.Fatalf("成果なしの文: %+v", found)
	}
	if len(found.Evidence) == 0 || found.RunRef == "" {
		t.Fatalf("成果なしの根拠: %+v", found)
	}

	// 同じ判定がステージの「詰まり」にもなる(inbox とステージで規則を二重に持たない)。
	var status StatusResult
	decodeJSON(t, sf.mustGet("/api/status"), &status)
	for _, row := range status.Rows {
		if row.Request.ID == "T-000001" && row.Stage.Stage != StageStuck {
			t.Fatalf("成果なしがステージの詰まりになっていません: %+v", row.Stage)
		}
	}
}
