package constellation

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"constellation/internal/tracker"
)

func TestServeAPIBoardSeenIsServerSideAndIdempotent(t *testing.T) {
	f := newFixture(t, "exit 0")
	sf := newServeFixture(t, f)

	var first, second boardSeenResult
	decodeJSON(t, sf.mustPost("/api/board/seen", map[string]any{"id": "T-000001"}), &first)
	decodeJSON(t, sf.mustPost("/api/board/seen", map[string]any{"id": " T-000001 "}), &second)
	if !first.OK || !second.OK || !reflect.DeepEqual(second.Seen, []string{"T-000001"}) {
		t.Fatalf("board seen が冪等ではありません: first=%+v second=%+v", first, second)
	}

	path := filepath.Join(f.home, "state", "board-seen.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("board-seen.json がありません: %v", err)
	}
	var ledger struct {
		IDs []string `json:"ids"`
	}
	if json.Unmarshal(raw, &ledger) != nil || !reflect.DeepEqual(ledger.IDs, []string{"T-000001"}) {
		t.Fatalf("board-seen.json の内容: %s", raw)
	}

	var status StatusResult
	decodeJSON(t, sf.mustGet("/api/status"), &status)
	if !reflect.DeepEqual(status.BoardSeen, []string{"T-000001"}) {
		t.Fatalf("status に確認状態が同期されていません: %+v", status.BoardSeen)
	}
	if code, body := sf.post("/api/board/seen", map[string]any{}); code != http.StatusBadRequest {
		t.Fatalf("id 無しは 400 のはず: %d %s", code, body)
	}
	if code, _ := sf.get("/api/board/seen"); code != http.StatusMethodNotAllowed {
		t.Fatalf("board seen の GET は 405 のはず: %d", code)
	}
}

func TestServeAPIBoardSeenAcceptsIdempotentBatchAndRejectsMixedInput(t *testing.T) {
	f := newFixture(t, "exit 0")
	sf := newServeFixture(t, f)

	var first, second boardSeenResult
	decodeJSON(t, sf.mustPost("/api/board/seen", map[string]any{
		"ids": []string{" T-000003 ", "T-000002", "T-000003"},
	}), &first)
	decodeJSON(t, sf.mustPost("/api/board/seen", map[string]any{
		"ids": []string{"T-000002", "T-000003"},
	}), &second)
	if !first.OK || !second.OK || !reflect.DeepEqual(first.IDs, []string{"T-000002", "T-000003"}) ||
		!reflect.DeepEqual(second.Seen, []string{"T-000002", "T-000003"}) {
		t.Fatalf("一括 board seen が冪等ではありません: first=%+v second=%+v", first, second)
	}

	for _, payload := range []map[string]any{
		{},
		{"ids": []string{}},
		{"ids": []string{"T-000004", " "}},
		{"id": "T-000004", "ids": []string{"T-000005"}},
	} {
		if code, body := sf.post("/api/board/seen", payload); code != http.StatusBadRequest {
			t.Fatalf("不正な board seen 入力が 400 ではありません: payload=%+v code=%d body=%s", payload, code, body)
		}
	}

	var status StatusResult
	decodeJSON(t, sf.mustGet("/api/status"), &status)
	if !reflect.DeepEqual(status.BoardSeen, []string{"T-000002", "T-000003"}) {
		t.Fatalf("不正入力で board seen が部分保存されました: %+v", status.BoardSeen)
	}
}

func TestServeAPIBoardSeenSerializesWithStaleProjection(t *testing.T) {
	f := newFixture(t, "exit 0")
	sf := newServeFixture(t, f)
	sf.server.refresh()
	events := sf.server.subscribe()
	t.Cleanup(func() { sf.server.unsubscribe(events) })

	projectionRead := make(chan struct{})
	releaseProjection := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseProjection) }) }
	t.Cleanup(release)
	sf.server.afterProjectionRead = func() {
		close(projectionRead)
		<-releaseProjection
	}
	refreshDone := make(chan struct{})
	go func() {
		sf.server.refresh()
		close(refreshDone)
	}()
	<-projectionRead

	type postResult struct {
		code int
		body []byte
		err  error
	}
	postDone := make(chan postResult, 1)
	go func() {
		response, err := sf.http.Client().Post(sf.http.URL+"/api/board/seen", "application/json",
			strings.NewReader(`{"id":"T-000001"}`))
		if err != nil {
			postDone <- postResult{err: err}
			return
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		postDone <- postResult{code: response.StatusCode, body: body, err: err}
	}()

	deadline := time.Now().Add(2 * time.Second)
	for sf.server.write.TryLock() {
		sf.server.write.Unlock()
		if time.Now().After(deadline) {
			t.Fatal("board seen POST が write lock へ到達しません")
		}
		time.Sleep(time.Millisecond)
	}
	select {
	case result := <-postDone:
		t.Fatalf("古い投影の公開前に board seen POST が完了しました: %+v", result)
	default:
	}

	release()
	<-refreshDone
	sf.server.afterProjectionRead = nil
	result := <-postDone
	if result.err != nil || result.code != http.StatusOK {
		t.Fatalf("board seen POST に失敗しました: code=%d body=%s err=%v", result.code, result.body, result.err)
	}

	cache := sf.server.cachedProjection(false)
	if !reflect.DeepEqual(cache.status.BoardSeen, []string{"T-000001"}) {
		t.Fatalf("古い投影が最新の確認状態を上書きしました: %+v", cache.status.BoardSeen)
	}
	sf.server.mu.Lock()
	statusHash := sf.server.hashes["status"]
	sf.server.mu.Unlock()
	if want := hashOf(cache.status); statusHash != want {
		t.Fatalf("status hash が最新の確認状態と一致しません: got=%s want=%s", statusHash, want)
	}

	timer := time.NewTimer(100 * time.Millisecond)
	defer timer.Stop()
	for {
		select {
		case event := <-events:
			if event.event == "change" {
				t.Fatalf("board seen の競合で汎用 change が発生しました: %+v", event)
			}
		case <-timer.C:
			return
		}
	}
}

func TestServeRefreshSerializesStateReadAndPublishWithMutation(t *testing.T) {
	f := newFixture(t, "exit 0")
	f.track("new", "--title", "projection ordering", "--project", "demo", "--level", "C")
	sf := newServeFixture(t, f)
	sf.server.refresh()

	stateRead := make(chan struct{})
	releaseRefresh := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseRefresh) }) }
	t.Cleanup(release)
	sf.server.afterRefreshRead = func() {
		close(stateRead)
		<-releaseRefresh
	}

	refreshDone := make(chan struct{})
	go func() {
		sf.server.refresh()
		close(refreshDone)
	}()
	<-stateRead

	type postResult struct {
		code int
		body []byte
		err  error
	}
	postDone := make(chan postResult, 1)
	go func() {
		response, err := sf.http.Client().Post(sf.http.URL+"/api/approve", "application/json",
			strings.NewReader(`{"id":"T-000001"}`))
		if err != nil {
			postDone <- postResult{err: err}
			return
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		postDone <- postResult{code: response.StatusCode, body: body, err: err}
	}()

	deadline := time.Now().Add(5 * time.Second)
	for {
		request, err := tracker.LoadRequest(f.tracker, "T-000001")
		if err == nil && request.Status == "ready" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("approve が tracker 更新へ到達しません: request=%+v err=%v", request, err)
		}
		time.Sleep(time.Millisecond)
	}

	release()
	select {
	case <-refreshDone:
	case <-time.After(5 * time.Second):
		t.Fatal("poll refresh が完了しません")
	}
	sf.server.afterRefreshRead = nil

	var result postResult
	select {
	case result = <-postDone:
	case <-time.After(5 * time.Second):
		t.Fatal("approve POST が完了しません")
	}
	if result.err != nil || result.code != http.StatusOK {
		t.Fatalf("approve POST に失敗しました: code=%d body=%s err=%v", result.code, result.body, result.err)
	}

	cache := sf.server.cachedProjection(false)
	request, ok := cache.state.request("T-000001")
	if !ok || request.Status != "ready" {
		t.Fatalf("poll が書込み後の投影を旧 State へ退行させました: %+v", request)
	}
	sf.server.mu.Lock()
	statusHash := sf.server.hashes["status"]
	sf.server.mu.Unlock()
	if want := hashOf(cache.status); statusHash != want {
		t.Fatalf("status hash が最新投影と一致しません: got=%s want=%s", statusHash, want)
	}
}

func TestServeAPIKnowledgeCandidatesArePagedAndAggregated(t *testing.T) {
	f := newFixture(t, "exit 0")
	f.fabricateRun(fakeRun{
		id: "run-20260101000010-0010", status: "succeeded",
		sections: map[string]string{
			"次への注意":  "次は timeout を確認する",
			"発見した問題": "- 設定の説明が不足している",
			"発見したバグ": "なし",
		},
	})
	f.fabricateRun(fakeRun{
		id: "run-20260101000011-0011", status: "succeeded",
		sections: map[string]string{
			"次への注意":  "なし",
			"発見した問題": "なし",
			"発見したバグ": "- 完了カードが再表示される",
		},
	})
	searchMiss := `{"tool":"search_knowledge","input":{"query":"sticky detail","project":"demo"},"result":{"results":[]}}`
	searchHit := `{"tool":"search_knowledge","input":{"query":"known","project":"demo"},"result":{"results":[{"name":"known"}]}}`
	f.write(filepath.Join(f.home, "runs", "run-20260101000010-0010", "mcp.jsonl"),
		searchMiss+"\n"+searchHit+"\n")
	f.write(filepath.Join(f.home, "runs", "run-20260101000011-0011", "mcp.jsonl"),
		searchMiss+"\n")
	sf := newServeFixture(t, f)

	var first knowledgeCandidatesResult
	decodeJSON(t, sf.mustGet("/api/knowledge/candidates?page=1&page_size=2"), &first)
	if first.Page != 1 || first.PageSize != 2 || first.Total != 4 || len(first.Candidates) != 2 {
		t.Fatalf("候補 API のページング: %+v", first)
	}
	var second knowledgeCandidatesResult
	decodeJSON(t, sf.mustGet("/api/knowledge/candidates?page=2&page_size=2"), &second)
	all := append(append([]knowledgeCandidate{}, first.Candidates...), second.Candidates...)
	if len(all) != 4 {
		t.Fatalf("候補の全件をページングできません: %+v", all)
	}
	foundMiss := false
	sections := map[string]bool{}
	for _, candidate := range all {
		if candidate.Kind == "search_miss" {
			foundMiss = candidate.Query == "sticky detail" && candidate.Project == "demo" &&
				candidate.Count == 2 && len(candidate.SourceRuns) == 2
		}
		if candidate.Kind == "harvest" {
			sections[candidate.Section] = strings.TrimSpace(candidate.Text) != ""
		}
	}
	if !foundMiss {
		t.Fatalf("空振り検索が集約されていません: %+v", all)
	}
	for _, section := range []string{"次への注意", "発見した問題", "発見したバグ"} {
		if !sections[section] {
			t.Fatalf("収穫セクション %s がありません: %+v", section, all)
		}
	}
	for _, path := range []string{
		"/api/knowledge/candidates?page=0",
		"/api/knowledge/candidates?page_size=101",
	} {
		if code, body := sf.get(path); code != http.StatusUnprocessableEntity {
			t.Fatalf("%s は 422 のはず: %d %s", path, code, body)
		}
	}
}

func TestServeAPIKnowledgeCandidatesMaxPageIsEmpty(t *testing.T) {
	f := newFixture(t, "exit 0")
	f.fabricateRun(fakeRun{
		id: "run-20260101000010-0010", status: "succeeded",
		sections: map[string]string{
			"発見した問題": "- 最大ページの回帰テスト用候補",
		},
	})
	sf := newServeFixture(t, f)
	maxInt := int(^uint(0) >> 1)
	var result knowledgeCandidatesResult
	decodeJSON(t, sf.mustGet("/api/knowledge/candidates?page="+strconv.Itoa(maxInt)), &result)
	if result.Page != maxInt || result.Total == 0 || len(result.Candidates) != 0 {
		t.Fatalf("最大 page は panic せず空ページのはず: %+v", result)
	}
}

func TestServeAPIUsesRawStableStageCodesAndHasNoVocabularyRoute(t *testing.T) {
	sf := newServeFixture(t, goldenFixture(t))
	raw := sf.mustGet("/api/status")
	var status StatusResult
	decodeJSON(t, raw, &status)
	want := []string{"backlog", "waiting", "running", "verifying", "review", "merged", "done", "stuck", "cancelled"}
	if !reflect.DeepEqual(status.StageCodes, want) {
		t.Fatalf("stage_codes=%v, want %v", status.StageCodes, want)
	}
	for _, row := range status.Rows {
		if !containsString(want, row.Stage.Stage) {
			t.Fatalf("不安定な stage code です: %+v", row.Stage)
		}
	}
	if strings.Contains(string(raw), `"label"`) {
		t.Fatalf("stage 応答に対訳 label が残っています: %s", raw)
	}
	if code, _ := sf.get("/api/vocabulary"); code != http.StatusNotFound {
		t.Fatalf("廃止した vocabulary API は 404 のはず: %d", code)
	}
}
