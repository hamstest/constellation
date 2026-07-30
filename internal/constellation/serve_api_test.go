package constellation

// e2e(C6.2): コンポーネント別ビューの API(design-c62 §e2e)。
//  A. 読み取り 3 ビュー(実行 / 知識 / 依頼)が CLI・ライブラリと同一内容を返す。tail は末尾 N 行
//  B. 操作(Issue 起票→close / 依頼起票→本文編集 / run cancel・resume / worktree 返却)の HTTP 一周
//  C. 選択式設定編集(profile / config / repo 設定)の PUT 往復と、不正値の 400
//
// 既存 serve e2e と同じ流儀(TestMain がビルドした実バイナリ・一時 home・httptest 上の serve)。

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"constellation/internal/forge"
	"constellation/internal/runner"
	"constellation/internal/store"
)

// --- 補助 -------------------------------------------------------------------

func (sf *serveFixture) put(path string, payload any) (int, []byte) {
	sf.t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		sf.t.Fatalf("リクエストを JSON にできません: %v", err)
	}
	request, err := http.NewRequest(http.MethodPut, sf.http.URL+path, strings.NewReader(string(raw)))
	if err != nil {
		sf.t.Fatalf("PUT %s を作れません: %v", path, err)
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := sf.http.Client().Do(request)
	if err != nil {
		sf.t.Fatalf("PUT %s に失敗しました: %v", path, err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		sf.t.Fatalf("PUT %s の応答を読めません: %v", path, err)
	}
	return response.StatusCode, body
}

func (sf *serveFixture) mustPut(path string, payload any) []byte {
	sf.t.Helper()
	code, body := sf.put(path, payload)
	if code != http.StatusOK {
		sf.t.Fatalf("PUT %s が %d を返しました: %s", path, code, body)
	}
	return body
}

// wantBadRequest はパース不能・必須引数欠落が 400 + 理由になることを確かめる。
func wantBadRequest(t *testing.T, code int, body []byte, what string) {
	t.Helper()
	if code != http.StatusBadRequest {
		t.Fatalf("%s は 400 のはず: %d %s", what, code, body)
	}
	var failure actionResult
	decodeJSON(t, body, &failure)
	if strings.TrimSpace(failure.Error) == "" {
		t.Fatalf("%s の 400 に理由がありません: %s", what, body)
	}
}

func wantUnprocessable(t *testing.T, code int, body []byte, what string) {
	t.Helper()
	if code != http.StatusUnprocessableEntity {
		t.Fatalf("%s は 422 のはず: %d %s", what, code, body)
	}
	var failure actionResult
	decodeJSON(t, body, &failure)
	if failure.Code != "invalid_value" || strings.TrimSpace(failure.Error) == "" {
		t.Fatalf("%s の 422 に code/理由がありません: %s", what, body)
	}
}

// fabricateRunningRun は「いま走っている」run 記録を作る(started_at が新しいので
// runner の孤児判定に落ちない)。cancel / resume の HTTP 一周に使う。
func (f *fixture) fabricateRunningRun(runID, task string) {
	f.t.Helper()
	dir := filepath.Join(f.home, "runs", runID)
	now := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	f.write(filepath.Join(dir, "manifest.json"), mustJSON(map[string]any{
		"run_id": runID, "created_at": now, "profile": "auto", "adapter": "command",
		"argv": []string{"helper"}, "workspace": f.home, "task": task,
		"output_contract": []string{"要約"}, "warnings": []string{}, "resumes": []any{},
	}))
	f.write(filepath.Join(dir, "status.json"), mustJSON(map[string]any{
		"status": "running", "started_at": now, "attempts": 1, "resumes": []any{},
	}))
}

// writeStore は知識ストア(git リポジトリ)を `<home>/store` に組み立てる。
// cst は config.store 未設定なら KNOW_STORE > `<home>/store` の順で解決する。
func (f *fixture) writeStore() string {
	f.t.Helper()
	f.t.Setenv("KNOW_STORE", "")
	path := filepath.Join(f.home, "store")
	entry := func(name, kind, scope, inject, tags, description, body string) {
		f.write(filepath.Join(path, "entries", name, store.EntryFileName), strings.Join([]string{
			"---",
			"name: " + name,
			"kind: " + kind,
			"scope: " + scope,
			"inject: " + inject,
			"tags: [" + tags + "]",
			"description: " + description,
			"---",
			"",
			body,
			"",
		}, "\n"))
	}
	entry("go-style", "rule", "global", "always", "go, style", "Go の書き方", "# Go の書き方\n本文。")
	entry("forge-submit", "skill", "project:demo", "", "forge", "forge の submit 規則", "# submit\n本文。")
	f.write(filepath.Join(path, "entries", "go-style", "example.txt"), "添付の例\n")
	f.sh(path, "git", "init", "-b", "main")
	f.sh(path, "git", "config", "user.name", "tester")
	f.sh(path, "git", "config", "user.email", "tester@example.com")
	f.sh(path, "git", "add", "-A")
	f.sh(path, "git", "commit", "-m", "store")
	return path
}

// --- 系列 A: 読み取り 3 ビュー ------------------------------------------------

func TestServeAPIExplain(t *testing.T) {
	f := newFixture(t, "exit 0")
	f.track("new", "--title", "説明対象", "--project", "demo", "--level", "C")
	f.track("approve", "T-000001")
	sf := newServeFixture(t, f)

	var result ExplainResult
	decodeJSON(t, sf.mustGet("/api/explain?ref=T-000001"), &result)
	if result.Kind != "request" || result.Verdict != VerdictCanAdvance || len(result.Rules) == 0 {
		t.Fatalf("explain=%+v", result)
	}
	if code, body := sf.get("/api/explain"); code != http.StatusBadRequest {
		t.Fatalf("ref 欠落は 400 のはず: %d %s", code, body)
	}
}

func TestServeAPIRunViewReads(t *testing.T) {
	f := goldenFixture(t)
	sf := newServeFixture(t, f)

	// 一覧は runner list --json(= ライブラリの ListRuns)と同一。
	var runs runsResult
	decodeJSON(t, sf.mustGet("/api/runs"), &runs)
	if !reflect.DeepEqual(runs.Runs, f.runsJSON()) {
		t.Fatalf("runs が runner list と一致しません\nHTTP: %+v\nCLI: %+v", runs.Runs, f.runsJSON())
	}

	// 詳細は runner show --json と同一(manifest / status / sections)。
	const blockedRun = "run-20260101000003-0003"
	var detailHTTP, detailCLI runner.ShowResult
	decodeJSON(t, sf.mustGet("/api/run?id="+blockedRun), &detailHTTP)
	decodeJSON(t, []byte(f.mustRun(runnerBinary, "--home", f.home, "show", blockedRun, "--json")), &detailCLI)
	if !reflect.DeepEqual(detailHTTP, detailCLI) {
		t.Fatalf("run の詳細が runner show と一致しません")
	}
	if detailHTTP.Status.Blocked == nil || !strings.Contains(detailHTTP.Status.Blocked.Detail, "選択肢A") {
		t.Fatalf("blocked が入っていません: %+v", detailHTTP.Status)
	}
	if detailHTTP.Sections != nil {
		t.Fatalf("この run に sections は無いはずです")
	}
	var withSections runner.ShowResult
	decodeJSON(t, sf.mustGet("/api/run?id=run-20260101000004-0004"), &withSections)
	if withSections.Sections == nil {
		t.Fatalf("sections が返っていません")
	}

	// tail は末尾 N 行(stdout / stderr を切り替えられる)。
	f.write(filepath.Join(f.home, "runs", blockedRun, "output.log"), "1 行目\n2 行目\n3 行目\n4 行目\n5 行目\n")
	f.write(filepath.Join(f.home, "runs", blockedRun, "stderr.log"), "err1\nerr2\n")
	var tail runTailResult
	decodeJSON(t, sf.mustGet("/api/run/tail?id="+blockedRun+"&lines=2"), &tail)
	if tail.Text != "4 行目\n5 行目" {
		t.Fatalf("tail が末尾 2 行ではありません: %q", tail.Text)
	}
	decodeJSON(t, sf.mustGet("/api/run/tail?id="+blockedRun+"&stream=err"), &tail)
	if tail.Text != "err1\nerr2" {
		t.Fatalf("stderr の tail: %q", tail.Text)
	}
	// 引数の誤りは 400(HTTP 層の失敗)。
	if code, body := sf.get("/api/run/tail?id=" + blockedRun + "&stream=both"); code != http.StatusUnprocessableEntity {
		t.Fatalf("未知の stream は 422 のはず: %d %s", code, body)
	}
	if code, body := sf.get("/api/run/tail?id=" + blockedRun + "&lines=0"); code != http.StatusUnprocessableEntity {
		t.Fatalf("lines=0 は 422 のはず: %d %s", code, body)
	}
	if code, _ := sf.get("/api/run?id=run-20260101000099-9999"); code != http.StatusNotFound {
		t.Fatalf("存在しない run は 404 のはず: %d", code)
	}
}

func TestServeAPIKnowledgeViewReads(t *testing.T) {
	f := newFixture(t, "exit 0")
	storePath := f.writeStore()
	sf := newServeFixture(t, f)

	// 一覧はライブラリ(store.ListEntries)と同一内容。語彙はサーバが集計して返す。
	var entries knowledgeEntriesResult
	decodeJSON(t, sf.mustGet("/api/knowledge/entries"), &entries)
	if entries.Warning != "" {
		t.Fatalf("知識ストアを読めません: %s", entries.Warning)
	}
	library, err := store.ListEntries(storePath)
	if err != nil {
		t.Fatalf("store を読めません: %v", err)
	}
	if len(entries.Entries) != len(library) || len(library) != 2 {
		t.Fatalf("エントリ数: HTTP %d / ライブラリ %d", len(entries.Entries), len(library))
	}
	for index, entry := range library {
		if !reflect.DeepEqual(entries.Entries[index], toKnowledgeEntry(entry)) {
			t.Fatalf("エントリがライブラリと一致しません: %+v", entries.Entries[index])
		}
	}
	if !reflect.DeepEqual(entries.Tags, []string{"forge", "go", "style"}) {
		t.Fatalf("タグの語彙: %+v", entries.Tags)
	}
	if !reflect.DeepEqual(entries.Injects, []string{"always"}) {
		t.Fatalf("inject の語彙: %+v", entries.Injects)
	}

	// 詳細は本文+添付一覧。
	var entry knowledgeEntryResult
	decodeJSON(t, sf.mustGet("/api/knowledge/entry?name=go-style"), &entry)
	if !strings.Contains(entry.Body, "# Go の書き方") {
		t.Fatalf("本文: %q", entry.Body)
	}
	if len(entry.Attachments) != 1 || entry.Attachments[0].Name != "example.txt" {
		t.Fatalf("添付一覧: %+v", entry.Attachments)
	}
	if code, _ := sf.get("/api/knowledge/entry?name=no-such-entry"); code != http.StatusNotFound {
		t.Fatalf("存在しないエントリは 404 のはず: %d", code)
	}
	if code, body := sf.get("/api/knowledge/entry?name=../escape"); code != http.StatusUnprocessableEntity {
		t.Fatalf("store の外を指す名前は 422 のはず: %d %s", code, body)
	}

	// 注入プレビューは `know select` と同一の manifest。
	var preview, cli store.SelectManifest
	decodeJSON(t, sf.mustGet("/api/knowledge/select?query=submit&project=demo"), &preview)
	decodeJSON(t, []byte(f.mustRun(knowBinary, "--store", storePath, "select", "--query", "submit", "--project", "demo")), &cli)
	if !reflect.DeepEqual(preview, cli) {
		t.Fatalf("注入プレビューが know select と一致しません\nHTTP: %+v\nCLI: %+v", preview, cli)
	}
	modes := map[string]string{}
	for _, item := range preview.Entries {
		modes[item.Name] = item.Mode
	}
	if modes["go-style"] != "full" {
		t.Fatalf("inject=always は全文(full)のはず: %+v", preview.Entries)
	}
	sources := map[string]string{}
	for _, item := range preview.Entries {
		sources[item.Name] = item.Source
		if item.Source == "search" && (item.Score == nil || *item.Score <= 0) {
			t.Fatalf("検索選出に正の score がありません: %+v", item)
		}
	}
	if sources["go-style"] != "always" || sources["forge-submit"] != "search" ||
		preview.Missing == nil || len(preview.Missing) != 0 {
		t.Fatalf("新 select manifest 形状ではありません: %+v", preview)
	}

	var searchResults []store.SearchResult
	decodeJSON(t, sf.mustGet("/api/knowledge/search?query=submit&project=demo"), &searchResults)
	librarySearch, err := store.SearchEntries(storePath, store.SearchOptions{Query: "submit", Project: "demo"})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(searchResults, librarySearch) || len(searchResults) == 0 {
		t.Fatalf("search API が store と一致しません: HTTP=%+v store=%+v", searchResults, librarySearch)
	}

	// 知識は読み取りのみ(編集の API を生やさない)。
	for _, pattern := range sf.server.apiPaths() {
		if strings.Contains(pattern, "/api/knowledge") && !strings.HasPrefix(pattern, "GET ") {
			t.Fatalf("知識に書き込み API があります: %s", pattern)
		}
	}
}

func TestServeAPIRequestViewReads(t *testing.T) {
	f := goldenFixture(t)
	f.fabricateRun(fakeRun{
		id: "run-20260101000010-0010", status: "succeeded", task: "T-000007",
		sections: map[string]string{"次への注意": "古い注意"},
	})
	f.fabricateRun(fakeRun{
		id: "run-20260101000011-0011", status: "succeeded", task: "T-000007",
		sections: map[string]string{"次への注意": "後続では設定値を再確認する"},
	})
	sf := newServeFixture(t, f)

	// backlog / done を含む全量が返り、CLI(track show)と同じ本体を持つ。
	var all requestsResult
	decodeJSON(t, sf.mustGet("/api/requests"), &all)
	if len(all.Requests) != 10 {
		t.Fatalf("依頼の全量: %d", len(all.Requests))
	}
	if !reflect.DeepEqual(all.Statuses, requestStatuses) || !reflect.DeepEqual(all.Levels, requestLevels) ||
		!reflect.DeepEqual(all.Kinds, requestKinds) {
		t.Fatalf("語彙が返っていません: %+v / %+v / %+v", all.Statuses, all.Levels, all.Kinds)
	}
	if !reflect.DeepEqual(all.Projects, []string{"demo"}) {
		t.Fatalf("project の候補: %+v", all.Projects)
	}
	for _, request := range all.Requests {
		if request.ID == "T-000007" && !reflect.DeepEqual(request, f.requestJSON("T-000007")) {
			t.Fatalf("依頼が track show と一致しません: %+v", request)
		}
	}

	// フィルタ(status / project / kind)。
	var filtered requestsResult
	decodeJSON(t, sf.mustGet("/api/requests?status=draft"), &filtered)
	for _, request := range filtered.Requests {
		if request.Status != "draft" {
			t.Fatalf("status の絞り込みが効いていません: %+v", request)
		}
	}
	if len(filtered.Requests) == 0 {
		t.Fatalf("draft の依頼がありません")
	}
	decodeJSON(t, sf.mustGet("/api/requests?project=unknown"), &filtered)
	if len(filtered.Requests) != 1 || filtered.Requests[0].ID != "T-000003" {
		t.Fatalf("project の絞り込み: %+v", filtered.Requests)
	}
	if code, body := sf.get("/api/requests?status=nope"); code != http.StatusUnprocessableEntity {
		t.Fatalf("未知の status は 422 のはず: %d %s", code, body)
	}
	decodeJSON(t, sf.mustGet("/api/requests?kind=request"), &filtered)
	for _, request := range filtered.Requests {
		if request.Kind != "request" {
			t.Fatalf("kind の絞り込みが効いていません: %+v", request)
		}
	}

	// 詳細は frontmatter + 契約本文 + 結合先。
	var detail requestResult
	decodeJSON(t, sf.mustGet("/api/request?id=T-000007"), &detail)
	if !reflect.DeepEqual(detail.Request, f.requestJSON("T-000007")) {
		t.Fatalf("依頼の詳細が track show と一致しません")
	}
	if !strings.Contains(detail.Request.Body, "受入条件") {
		t.Fatalf("契約本文が入っていません: %q", detail.Request.Body)
	}
	if len(detail.Changes) == 0 {
		t.Fatalf("結合先の Change が入っていません: %+v", detail)
	}
	if detail.Repo != "demo" {
		t.Fatalf("repo の解決: %+v", detail)
	}
	if detail.NextAttention != "後続では設定値を再確認する" {
		t.Fatalf("最新 succeeded run の次への注意が返っていません: %q", detail.NextAttention)
	}
	if code, _ := sf.get("/api/request?id=T-9999"); code != http.StatusNotFound {
		t.Fatalf("存在しない依頼は 404 のはず: %d", code)
	}
}

// --- 系列 B: 操作の HTTP 一周 -------------------------------------------------

func TestServeAPIIssueAndRequestOperations(t *testing.T) {
	f := newFixture(t, "exit 0")
	sf := newServeFixture(t, f)

	// Issue / Bug も単一 backlog API から tracker に起票する。
	var created actionResult
	decodeJSON(t, sf.mustPost("/api/request/new", map[string]any{
		"project": "demo", "kind": "issue", "title": "HTTP から起票", "body": "本文", "backlog": true,
	}), &created)
	if !strings.Contains(created.Output, "I-000001") {
		t.Fatalf("Issue の起票: %+v", created)
	}
	if got := f.requestJSON("I-000001"); got.Kind != "issue" || !got.Backlog || got.Project != "demo" {
		t.Fatalf("tracker Issue: %+v", got)
	}
	sf.mustPost("/api/request/new", map[string]any{
		"project": "demo", "kind": "bug", "title": "HTTP から Bug", "backlog": true,
	})
	if got := f.requestJSON("B-000001"); got.Kind != "bug" {
		t.Fatalf("tracker Bug: %+v", got)
	}
	code, body := sf.post("/api/request/new", map[string]any{"project": "demo", "kind": "task", "title": "x"})
	wantUnprocessable(t, code, body, "未知の kind")

	// 依頼の起票 → 本文編集。雛形はサーバが返す。
	var template requestTemplateResult
	decodeJSON(t, sf.mustGet("/api/request/template"), &template)
	if !strings.Contains(template.Body, "受入条件") || len(template.Levels) != 4 || !reflect.DeepEqual(template.Kinds, requestKinds) {
		t.Fatalf("契約テンプレート: %+v", template)
	}
	sf.mustPost("/api/request/new", map[string]any{
		"title": "HTTP からの依頼", "project": "demo", "level": "C", "body": template.Body,
	})
	if got := f.requestJSON("T-000001"); got.Title != "HTTP からの依頼" || got.Level != "C" {
		t.Fatalf("起票の内容: %+v", got)
	}
	sf.mustPost("/api/request/edit", map[string]any{"id": "T-000001", "body": "## 目的\n編集した本文\n"})
	if got := f.requestJSON("T-000001"); !strings.Contains(got.Body, "編集した本文") {
		t.Fatalf("本文の編集が効いていません: %q", got.Body)
	}
	// frontmatter は動詞側の責務(本文編集では変わらない)。
	if got := f.requestJSON("T-000001"); got.Status != "draft" || got.Level != "C" {
		t.Fatalf("本文編集が frontmatter を変えました: %+v", got)
	}
	code, body = sf.post("/api/request/new", map[string]any{"title": ""})
	wantBadRequest(t, code, body, "title 無しの起票")
	code, body = sf.post("/api/request/new", map[string]any{"title": "x", "level": "Z"})
	wantUnprocessable(t, code, body, "未知の水準")
}

func TestServeAPIRunOperations(t *testing.T) {
	f := newFixture(t, "exit 0")
	f.track("new", "--title", "実行の操作", "--project", "demo", "--level", "C")
	f.fabricateRunningRun("run-20260101000010-0010", "T-000001")
	sf := newServeFixture(t, f)

	// resume: 自由文の追送を書き出して runner resume へ中継する。
	// この fixture の run は session id を持たないので runner は拒否する(中継の失敗がそのまま出る)。
	code, body := sf.post("/api/run/resume", map[string]any{
		"id": "run-20260101000010-0010", "input": "この方針で続けてください",
	})
	if code == http.StatusOK {
		t.Fatalf("session id の無い run が resume できてしまいました: %s", body)
	}
	written, err := os.ReadFile(filepath.Join(f.home, "state", "resume", "run-20260101000010-0010.md"))
	if err != nil || !strings.Contains(string(written), "この方針で続けてください") {
		t.Fatalf("追送が書き出されていません: %v %s", err, written)
	}
	code, body = sf.post("/api/run/resume", map[string]any{"id": "run-20260101000010-0010", "input": "  "})
	wantBadRequest(t, code, body, "空の追送")

	// cancel: HTTP から running な run を止められる。
	sf.mustPost("/api/run/cancel", map[string]any{"id": "run-20260101000010-0010"})
	detail, err := runner.ShowRun(f.home, "run-20260101000010-0010")
	if err != nil || detail.Status.Status != "cancelled" {
		t.Fatalf("cancel が効いていません: %+v %v", detail.Status, err)
	}
	// 既に終わっている run の cancel は保留(409)。
	if code, body := sf.post("/api/run/cancel", map[string]any{"id": "run-20260101000010-0010"}); code != http.StatusConflict {
		t.Fatalf("running でない run の cancel は 409 のはず: %d %s", code, body)
	}
}

func TestServeAPIRerunRefreshesRequestRunLinks(t *testing.T) {
	f := newFixture(t, "exit 0")
	f.write(filepath.Join(f.home, "profiles", "auto.json"), mustJSON(map[string]any{
		"adapter":       "command",
		"command":       []string{helperBinary, "quiet", "{workspace}"},
		"env_allowlist": []string{},
		"mcp_servers":   map[string]any{},
		"knowledge":     nil,
	}))
	f.track("new", "--title", "rerun projection", "--project", "demo", "--level", "C")
	f.mustCst("approve", "T-000001")
	f.mustCst("reconcile", "--once")
	f.waitForRuns(30 * time.Second)
	original := f.runsJSON()[0]
	sf := newServeFixture(t, f)

	var rerun RerunResult
	decodeJSON(t, sf.mustPost("/api/run/rerun", map[string]any{"id": original.RunID}), &rerun)
	if rerun.RunID == "" || rerun.RunID == original.RunID {
		t.Fatalf("rerun response is invalid: %+v", rerun)
	}

	projected, ok := sf.server.cachedProjection(false).state.request("T-000001")
	if !ok || !containsString(projected.Links.Runs, rerun.RunID) {
		t.Fatalf("cached request projection has stale run links: %+v", projected.Links.Runs)
	}
}

func TestServeAPIRepoWorktreeOperations(t *testing.T) {
	f := goldenFixture(t)
	sf := newServeFixture(t, f)

	var repo repoResult
	decodeJSON(t, sf.mustGet("/api/repo?name=demo"), &repo)
	if repo.Config == nil || repo.Config.DefaultBranch != "main" {
		t.Fatalf("forge 設定が返っていません: %+v", repo.Config)
	}
	if repo.Changes.Total != 5 || repo.Changes.Merged != 2 {
		t.Fatalf("Change の件数: %+v", repo.Changes)
	}
	if len(repo.Worktrees) == 0 {
		t.Fatalf("貸与中の worktree が返っていません")
	}
	target := leasedWorktree{}
	for _, worktree := range repo.Worktrees {
		if worktree.Branch == "c-0004" {
			target = worktree
		}
	}
	if target.Dir == "" || target.Change == "" {
		t.Fatalf("Change に紐づく worktree が見つかりません: %+v", repo.Worktrees)
	}

	sf.mustPost("/api/repo/return", map[string]any{"name": "demo", "dir": target.Dir})
	if _, err := os.Stat(target.Dir); err == nil {
		t.Fatalf("worktree が返却されていません: %s", target.Dir)
	}
	var after repoResult
	decodeJSON(t, sf.mustGet("/api/repo?name=demo"), &after)
	for _, worktree := range after.Worktrees {
		if worktree.Dir == target.Dir {
			t.Fatalf("返却後も一覧に残っています: %+v", worktree)
		}
	}
	if code, _ := sf.get("/api/repo?name=no-such-repo"); code != http.StatusNotFound {
		t.Fatalf("未登録のリポジトリは 404 のはず: %d", code)
	}
}

// --- 系列 C: 選択式の設定編集 ------------------------------------------------

func TestServeAPIRepoKeepsFirstChangeForDuplicateBranch(t *testing.T) {
	f := goldenFixture(t)
	sf := newServeFixture(t, f)

	var before repoResult
	decodeJSON(t, sf.mustGet("/api/repo?name=demo"), &before)
	first := leasedWorktree{}
	for _, worktree := range before.Worktrees {
		if worktree.Branch == "c-0006" {
			first = worktree
			break
		}
	}
	if first.Change == "" {
		t.Fatalf("fixture has no Change for c-0006: %+v", before.Worktrees)
	}

	duplicate, err := forge.CreateChange(f.repo, forge.CreateChangeOptions{Branch: "c-0006"})
	if err != nil {
		t.Fatalf("create duplicate-branch Change: %v", err)
	}
	if duplicate.ID == strings.TrimPrefix(first.Change, "repo:") {
		t.Fatalf("duplicate Change unexpectedly equals the original: %s", duplicate.ID)
	}

	var after repoResult
	decodeJSON(t, sf.mustGet("/api/repo?name=demo"), &after)
	got := leasedWorktree{}
	for _, worktree := range after.Worktrees {
		if worktree.Branch == "c-0006" {
			got = worktree
			break
		}
	}
	if got.Change != first.Change || got.Status != first.Status {
		t.Fatalf("duplicate branch changed first-match mapping: before=%+v after=%+v", first, got)
	}
	if after.Changes.Total != before.Changes.Total+1 {
		t.Fatalf("duplicate Change was not counted: before=%+v after=%+v", before.Changes, after.Changes)
	}
}

func TestServeAPIRepoToleratesWorktreeListFailure(t *testing.T) {
	f := goldenFixture(t)
	sf := newServeFixture(t, f)

	sf.server.registeredWorktrees = func(string) ([]forge.RegisteredWorktree, error) {
		return nil, errors.New("worktree list failed")
	}

	raw := sf.mustGet("/api/repo?name=demo")
	var repo repoResult
	decodeJSON(t, raw, &repo)
	if repo.Changes.Total != 5 {
		t.Fatalf("repo response lost Change counts: %+v", repo.Changes)
	}
	if len(repo.Worktrees) != 0 || !strings.Contains(string(raw), `"worktrees":[]`) {
		t.Fatalf("worktree list failure was not returned as an empty array: %s", raw)
	}
}

func TestServeAPIRepoDoesNotDependOnTrackerState(t *testing.T) {
	f := goldenFixture(t)
	sf := newServeFixture(t, f)
	if err := os.Rename(f.tracker, f.tracker+"-offline"); err != nil {
		t.Fatal(err)
	}

	var repo repoResult
	decodeJSON(t, sf.mustGet("/api/repo?name=demo"), &repo)
	if repo.Config == nil || repo.Name != "demo" || repo.Changes.Total != 5 {
		t.Fatalf("lightweight repo response is incomplete: %+v", repo)
	}
}

func TestServeAPIProfileSettings(t *testing.T) {
	f := newFixture(t, "exit 0")
	sf := newServeFixture(t, f)

	// 語彙はサーバが返す(UI は写しを持たない)。
	var options profileOptions
	decodeJSON(t, sf.mustGet("/api/profile-options"), &options)
	if !reflect.DeepEqual(options.Adapters, []string{"claude", "codex", "command"}) {
		t.Fatalf("adapter の語彙: %+v", options.Adapters)
	}
	if len(options.Models["claude"]) == 0 || len(options.Models["codex"]) == 0 {
		t.Fatalf("adapter 別のモデル候補がありません: %+v", options.Models)
	}
	for _, want := range []string{"low", "medium", "high", "xhigh", "max"} {
		if !containsString(options.Efforts, want) {
			t.Fatalf("effort の語彙に %s がありません: %+v", want, options.Efforts)
		}
	}
	for _, want := range []string{"acceptEdits", "bypassPermissions", "default"} {
		if !containsString(options.PermissionModes, want) {
			t.Fatalf("permission_mode の語彙に %s がありません: %+v", want, options.PermissionModes)
		}
	}
	if !reflect.DeepEqual(options.Profiles, []string{"auto"}) || !reflect.DeepEqual(options.Projects, []string{"demo"}) {
		t.Fatalf("実在の候補: %+v / %+v", options.Profiles, options.Projects)
	}

	var listed profilesResult
	decodeJSON(t, sf.mustGet("/api/profiles"), &listed)
	if len(listed.Shared) != 1 || !listed.Shared[0].Valid || listed.Shared[0].Adapter != "command" ||
		len(listed.Projects) != 0 {
		t.Fatalf("プロファイル一覧: %+v", listed)
	}

	// 往復: GET → 変更 → PUT → ファイル反映 → GET 一致。
	var current profileResult
	decodeJSON(t, sf.mustGet("/api/profile?name=auto"), &current)
	if current.Resolved.Adapter != "command" {
		t.Fatalf("解決結果: %+v", current.Resolved)
	}
	updated := map[string]any{}
	for key, value := range current.Raw {
		updated[key] = value
	}
	updated["extra_args"] = []string{"--verbose"}
	updated["write_deny"] = []string{"docs/**"}
	var saved profileResult
	decodeJSON(t, sf.mustPut("/api/profile?name=auto", updated), &saved)
	if !reflect.DeepEqual(saved.Resolved.ExtraArgs, []string{"--verbose"}) {
		t.Fatalf("保存の結果: %+v", saved.Resolved)
	}
	onDisk, err := os.ReadFile(filepath.Join(f.home, "profiles", "auto.json"))
	if err != nil || !strings.Contains(string(onDisk), "--verbose") {
		t.Fatalf("ファイルへ反映されていません: %v %s", err, onDisk)
	}
	var reread profileResult
	decodeJSON(t, sf.mustGet("/api/profile?name=auto"), &reread)
	if !reflect.DeepEqual(reread.Raw, saved.Raw) {
		t.Fatalf("GET が保存内容と一致しません\n%+v\n%+v", reread.Raw, saved.Raw)
	}
	// ライブラリ側(runner)から見ても同じ。
	fromRunner, err := runner.LoadProfile(f.home, "auto")
	if err != nil || !reflect.DeepEqual(fromRunner.WriteDeny, []string{"docs/**"}) {
		t.Fatalf("runner から読めません: %+v %v", fromRunner, err)
	}

	// 不正値は 400 + 理由。ファイルは書き換えない。
	broken := map[string]any{"adapter": "nope"}
	code, body := sf.put("/api/profile?name=auto", broken)
	wantUnprocessable(t, code, body, "未知の adapter")
	if again, _ := os.ReadFile(filepath.Join(f.home, "profiles", "auto.json")); !strings.Contains(string(again), "--verbose") {
		t.Fatalf("400 なのにファイルが書き換わりました: %s", again)
	}
	code, body = sf.put("/api/profile?name=auto", map[string]any{"adapter": "command"})
	wantUnprocessable(t, code, body, "command 無しの adapter=command")
	code, body = sf.put("/api/profile?name=auto", map[string]any{"adapter": "claude"})
	wantUnprocessable(t, code, body, "model 無しの adapter=claude")
	code, body = sf.put("/api/profile?name=no-such", map[string]any{"adapter": "claude", "model": "sonnet"})
	if code != http.StatusNotFound {
		t.Fatalf("存在しないプロファイルの PUT は 404 のはず: %d %s", code, body)
	}

	// 新規作成。既存名は 400。
	sf.mustPost("/api/profile/new", map[string]any{
		"name": "review", "profile": map[string]any{"adapter": "claude", "model": "sonnet", "effort": "high"},
	})
	if _, err := runner.LoadProfile(f.home, "review"); err != nil {
		t.Fatalf("新規プロファイルを読めません: %v", err)
	}

	// project 固有は修飾名で API 往復し、同じ基底名でも project ごとに別ファイルになる。
	sf.mustPost("/api/profile/new", map[string]any{
		"name": "demo/designer", "profile": map[string]any{"adapter": "claude", "model": "sonnet"},
	})
	sf.mustPost("/api/profile/new", map[string]any{
		"name": "other/designer", "profile": map[string]any{"adapter": "claude", "model": "opus"},
	})
	var scoped profileResult
	decodeJSON(t, sf.mustGet("/api/profile?name=demo%2Fdesigner"), &scoped)
	if scoped.Name != "demo/designer" || scoped.Resolved.Model == nil || *scoped.Resolved.Model != "sonnet" {
		t.Fatalf("修飾名 GET: %+v", scoped)
	}
	scoped.Raw["effort"] = "high"
	var scopedSaved profileResult
	decodeJSON(t, sf.mustPut("/api/profile?name=demo%2Fdesigner", scoped.Raw), &scopedSaved)
	if scopedSaved.Resolved.Effort == nil || *scopedSaved.Resolved.Effort != "high" {
		t.Fatalf("修飾名 PUT: %+v", scopedSaved)
	}
	if _, err := os.Stat(filepath.Join(f.home, "profiles", "demo", "designer.json")); err != nil {
		t.Fatalf("project サブディレクトリへ保存されていません: %v", err)
	}
	demoProfile, demoErr := runner.LoadProfile(f.home, "demo/designer")
	otherProfile, otherErr := runner.LoadProfile(f.home, "other/designer")
	if demoErr != nil || otherErr != nil || demoProfile.Model == nil || otherProfile.Model == nil ||
		*demoProfile.Model == *otherProfile.Model {
		t.Fatalf("同名 project profile が分離されていません: demo=%+v/%v other=%+v/%v",
			demoProfile, demoErr, otherProfile, otherErr)
	}
	var grouped profilesResult
	decodeJSON(t, sf.mustGet("/api/profiles"), &grouped)
	if len(grouped.Shared) != 2 || len(grouped.Projects["demo"]) != 1 ||
		len(grouped.Projects["other"]) != 1 {
		t.Fatalf("共有/project 別の一覧構造が不正です: %+v", grouped)
	}

	code, body = sf.post("/api/profile/new", map[string]any{
		"name": "review", "profile": map[string]any{"adapter": "claude", "model": "sonnet"},
	})
	if code != http.StatusConflict {
		t.Fatalf("重複するプロファイル名は 409 のはず: %d %s", code, body)
	}
	code, body = sf.post("/api/profile/new", map[string]any{
		"name": "../escape", "profile": map[string]any{"adapter": "claude", "model": "sonnet"},
	})
	wantUnprocessable(t, code, body, "不正なプロファイル名")
}

func TestServeAPIConfigSettings(t *testing.T) {
	f := newFixture(t, "exit 0")
	sf := newServeFixture(t, f)
	sf.mustPost("/api/profile/new", map[string]any{
		"name": "demo/auto", "profile": map[string]any{"adapter": "command", "command": []string{helperBinary, "work", "{workspace}"}},
	})

	var view configView
	decodeJSON(t, sf.mustGet("/api/config"), &view)
	if view.WIP.Global != 3 || view.Repos["demo"] != f.repo {
		t.Fatalf("config の読み: %+v", view)
	}
	if !reflect.DeepEqual(view.AvailableProfile, []string{"auto", "demo/auto"}) {
		t.Fatalf("実在プロファイルの候補: %+v", view.AvailableProfile)
	}

	// 往復: 編集可能な範囲だけを差し替え、他のキー(bins 等)は保つ。
	var saved configView
	decodeJSON(t, sf.mustPut("/api/config", map[string]any{
		"repos":                              map[string]string{"demo": f.repo},
		"profiles":                           map[string]any{"demo": map[string]string{"default": "demo/auto"}},
		"wip":                                map[string]int{"global": 5, "per_project": 4},
		"autopilot_max_consecutive_failures": 5,
		"serve":                              map[string]any{"addr": "127.0.0.1:9999", "poll_interval": 1.5, "autopilot": true},
	}), &saved)
	if saved.WIP.Global != 5 || saved.AutopilotMaxConsecutiveFailures != 5 ||
		saved.Serve.Addr != "127.0.0.1:9999" || !saved.Serve.Autopilot {
		t.Fatalf("保存の結果: %+v", saved)
	}
	if saved.Profiles["demo"]["default"] != "demo/auto" {
		t.Fatalf("修飾 profile 名が config に保存されていません: %+v", saved.Profiles)
	}
	if saved.Bins["forge"] != forgeBinary {
		t.Fatalf("このフォームが扱わないキーが失われました: %+v", saved.Bins)
	}
	backupRaw, err := os.ReadFile(filepath.Join(f.home, "config.json.bak"))
	if err != nil {
		t.Fatalf("直前世代の backup がありません: %v", err)
	}
	var backup map[string]any
	decodeJSON(t, backupRaw, &backup)
	backupWIP, _ := backup["wip"].(map[string]any)
	if backupWIP["global"] != float64(3) {
		t.Fatalf("backup が保存直前世代ではありません: %+v", backup)
	}
	// ファイル(正本)へ反映され、読み直しでも同じ。
	reloaded, err := LoadConfig(f.home)
	if err != nil || reloaded.WIP.PerProject != 4 || reloaded.Serve.PollInterval != 1.5 {
		t.Fatalf("ファイルへ反映されていません: %+v %v", reloaded, err)
	}
	var reread configView
	decodeJSON(t, sf.mustGet("/api/config"), &reread)
	if !reflect.DeepEqual(reread.WIP, saved.WIP) || !reflect.DeepEqual(reread.Serve, saved.Serve) {
		t.Fatalf("GET が保存内容と一致しません: %+v / %+v", reread, saved)
	}

	// JSON として正しい不正値は 422 + 理由(profiles に実在しないプロファイル名 / wip / addr)。
	code, body := sf.put("/api/config", map[string]any{
		"profiles": map[string]any{"demo": map[string]string{"default": "no-such-profile"}},
	})
	wantUnprocessable(t, code, body, "存在しないプロファイル名")
	if !strings.Contains(string(body), "no-such-profile") {
		t.Fatalf("422 の理由に名前がありません: %s", body)
	}
	code, body = sf.put("/api/config", map[string]any{
		"profiles": map[string]any{"other": map[string]string{"default": "demo/auto"}},
	})
	wantUnprocessable(t, code, body, "別 project の固有プロファイル")
	code, body = sf.put("/api/config", map[string]any{"wip": map[string]int{"global": 0, "per_project": 1}})
	wantUnprocessable(t, code, body, "wip が 0")
	code, body = sf.put("/api/config", map[string]any{"serve": map[string]any{"addr": "0.0.0.0:9700"}})
	wantUnprocessable(t, code, body, "ループバック以外へのバインド")
	code, body = sf.put("/api/config", map[string]any{"repos": map[string]string{"demo": ""}})
	wantUnprocessable(t, code, body, "パスが空の repos")

	// 422 のあいだ、ファイルは変わっていない。
	if after, err := LoadConfig(f.home); err != nil || after.WIP.Global != 5 {
		t.Fatalf("422 なのに config が書き換わりました: %+v %v", after, err)
	}
}

func TestServeAPIRepoConfigSettings(t *testing.T) {
	f := newFixture(t, "exit 0")
	sf := newServeFixture(t, f)

	var view repoConfigResult
	decodeJSON(t, sf.mustGet("/api/repo-config?name=demo"), &view)
	if view.Config.DefaultBranch != "main" || !reflect.DeepEqual(view.Levels, forge.LEVELS) {
		t.Fatalf("repo 設定の読み: %+v", view)
	}
	if !reflect.DeepEqual(view.ReadOnly, []string{"name", "default_branch"}) {
		t.Fatalf("表示のみの項目: %+v", view.ReadOnly)
	}

	// 往復: submit_rules(require/verify のチェック表)・verify・collect_exclude。
	rules := map[string]any{
		"S": map[string]any{"require": []string{"human", "operator", "agent"}, "verify": true},
		"A": map[string]any{"require": []string{"operator", "agent"}, "verify": true},
		"B": map[string]any{"require": []string{"agent"}, "verify": true},
		"C": map[string]any{"require": []string{}, "verify": false},
	}
	var saved repoConfigResult
	decodeJSON(t, sf.mustPut("/api/repo-config?name=demo", map[string]any{
		"verify":          "exit 0",
		"collect_exclude": []string{"tmp/**"},
		"submit_rules":    rules,
	}), &saved)
	if saved.Config.SubmitRules.C.Verify || !saved.Config.SubmitRules.B.Verify {
		t.Fatalf("submit_rules の保存: %+v", saved.Config.SubmitRules)
	}
	onDisk, err := forge.LoadConfig(f.repo)
	if err != nil || len(onDisk.SubmitRules.C.Require) != 0 ||
		!reflect.DeepEqual(onDisk.SubmitRules.S.Require, []string{"human", "operator", "agent"}) ||
		!reflect.DeepEqual(onDisk.CollectExclude, []string{"tmp/**"}) {
		t.Fatalf("ファイルへ反映されていません: %+v %v", onDisk, err)
	}
	if onDisk.Verify == nil || *onDisk.Verify != "exit 0" {
		t.Fatalf("verify の保存: %+v", onDisk.Verify)
	}
	var reread repoConfigResult
	decodeJSON(t, sf.mustGet("/api/repo-config?name=demo"), &reread)
	if !reflect.DeepEqual(reread.Config, saved.Config) {
		t.Fatalf("GET が保存内容と一致しません")
	}

	// 不正値は 400(forge 側の検証がそのまま理由になる)。
	code, body := sf.put("/api/repo-config?name=demo", map[string]any{
		"submit_rules": map[string]any{
			"S": map[string]any{"require": []string{"human"}, "verify": true},
			"A": map[string]any{"require": []string{"operator"}, "verify": true},
			"B": map[string]any{"require": []string{"agent"}, "verify": true},
		},
	})
	wantUnprocessable(t, code, body, "水準の欠けた submit_rules")
	code, body = sf.put("/api/repo-config?name=demo", map[string]any{
		"submit_rules": map[string]any{
			"S": map[string]any{"require": "human", "verify": true},
			"A": map[string]any{"require": []string{"operator"}, "verify": true},
			"B": map[string]any{"require": []string{"agent"}, "verify": true},
			"C": map[string]any{"require": []string{}, "verify": true},
		},
	})
	wantUnprocessable(t, code, body, "型の違う submit_rules")

	// 400 のあいだ、リポジトリ設定は変わっていない。
	if after, err := forge.LoadConfig(f.repo); err != nil || after.SubmitRules.C.Verify {
		t.Fatalf("400 なのに repo 設定が書き換わりました: %+v %v", after, err)
	}
	// verify を空文字で送ると「未設定(null)」に戻る。
	sf.mustPut("/api/repo-config?name=demo", map[string]any{"verify": ""})
	if cleared, err := forge.LoadConfig(f.repo); err != nil || cleared.Verify != nil {
		t.Fatalf("verify を未設定に戻せません: %+v %v", cleared, err)
	}
}
