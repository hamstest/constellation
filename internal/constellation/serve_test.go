package constellation

// e2e(C6): serve の 5 系列(design-c6 §e2e)。
//  1. 全 API が CLI 動詞と同一結果を返す(読みの一致・HTTP だけで approve → submit → accept の一周・保留は 409)
//  2. SSE: 状態変更後の poll tick でイベントが届く(併せて inbox 新項目の通知コマンド委譲)
//  3. autopilot: on で reconcile が回り依頼が自動で進む / off では進まない
//  4. `GET /` が UI を返し、UI が参照する API がすべて実在する(HTML/JS の静的検証)
//  5. 127.0.0.1 以外へのバインド拒否(ループバックなら実バイナリで起動して応答する)
//
// 既存 e2e と同じ流儀(TestMain がビルドした実バイナリ・一時 home)で、httptest 上に serve を載せる。

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// --- serve の一時環境 -------------------------------------------------------

type serveFixture struct {
	*fixture
	server *server
	http   *httptest.Server
}

func newServeFixture(t *testing.T, f *fixture) *serveFixture {
	t.Helper()
	cfg, err := LoadConfig(f.home)
	if err != nil {
		t.Fatalf("config を読めません: %v", err)
	}
	s := newServer(cfg, io.Discard)
	httpServer := httptest.NewServer(s.handler())
	t.Cleanup(httpServer.Close)
	return &serveFixture{fixture: f, server: s, http: httpServer}
}

func (sf *serveFixture) get(path string) (int, []byte) {
	sf.t.Helper()
	response, err := sf.http.Client().Get(sf.http.URL + path)
	if err != nil {
		sf.t.Fatalf("GET %s に失敗しました: %v", path, err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		sf.t.Fatalf("GET %s の応答を読めません: %v", path, err)
	}
	return response.StatusCode, body
}

func (sf *serveFixture) post(path string, payload any) (int, []byte) {
	sf.t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		sf.t.Fatalf("リクエストを JSON にできません: %v", err)
	}
	response, err := sf.http.Client().Post(sf.http.URL+path, "application/json", strings.NewReader(string(raw)))
	if err != nil {
		sf.t.Fatalf("POST %s に失敗しました: %v", path, err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		sf.t.Fatalf("POST %s の応答を読めません: %v", path, err)
	}
	return response.StatusCode, body
}

func (sf *serveFixture) mustGet(path string) []byte {
	sf.t.Helper()
	code, body := sf.get(path)
	if code != http.StatusOK {
		sf.t.Fatalf("GET %s が %d を返しました: %s", path, code, body)
	}
	return body
}

func (sf *serveFixture) mustPost(path string, payload any) []byte {
	sf.t.Helper()
	code, body := sf.post(path, payload)
	if code != http.StatusOK {
		sf.t.Fatalf("POST %s が %d を返しました: %s", path, code, body)
	}
	return body
}

func decodeJSON(t *testing.T, raw []byte, value any) {
	t.Helper()
	if err := json.Unmarshal(raw, value); err != nil {
		t.Fatalf("JSON を読めません: %v\n%s", err, raw)
	}
}

// runLoop はポーリングループを起動し、テスト終了時に 1 パスの完了を待って止める。
func (sf *serveFixture) runLoop(t *testing.T, interval time.Duration) {
	t.Helper()
	sf.server.refresh() // 基準を先に取る(以後の変化だけが SSE / 通知になる)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		sf.server.loop(ctx, interval)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
}

// --- 系列 1: API が CLI 動詞と 1:1 --------------------------------------------

func TestServeAPIMatchesCLIVerbs(t *testing.T) {
	f := goldenFixture(t)
	sf := newServeFixture(t, f)

	// 読み: CLI の --json と同一の本体を返す。
	var inboxHTTP, inboxCLI InboxResult
	decodeJSON(t, sf.mustGet("/api/inbox"), &inboxHTTP)
	decodeJSON(t, []byte(f.mustCst("inbox", "--json")), &inboxCLI)
	if !reflect.DeepEqual(inboxHTTP, inboxCLI) {
		t.Fatalf("inbox が CLI と一致しません\nHTTP: %+v\nCLI:  %+v", inboxHTTP, inboxCLI)
	}
	var statusHTTP, statusCLI StatusResult
	decodeJSON(t, sf.mustGet("/api/status"), &statusHTTP)
	decodeJSON(t, []byte(f.mustCst("status", "--json")), &statusCLI)
	if !reflect.DeepEqual(statusHTTP, statusCLI) {
		t.Fatalf("status が CLI と一致しません")
	}
	var filtered StatusResult
	decodeJSON(t, sf.mustGet("/api/status?project=demo"), &filtered)
	for _, row := range filtered.Rows {
		if row.Request.Project != "demo" {
			t.Fatalf("project の絞り込みが効いていません: %+v", row.Request)
		}
	}
	var metricsHTTP, metricsCLI MetricsResult
	decodeJSON(t, sf.mustGet("/api/metrics"), &metricsHTTP)
	decodeJSON(t, []byte(f.mustCst("metrics", "--json")), &metricsCLI)
	if !reflect.DeepEqual(metricsHTTP, metricsCLI) {
		t.Fatalf("metrics が CLI と一致しません")
	}
	var showHTTP, showCLI ShowResult
	decodeJSON(t, sf.mustGet("/api/show?ref=T-000007"), &showHTTP)
	decodeJSON(t, []byte(f.mustCst("show", "T-000007", "--json")), &showCLI)
	if !reflect.DeepEqual(showHTTP, showCLI) {
		t.Fatalf("show が CLI と一致しません")
	}
	if code, body := sf.get("/api/show?ref=T-9999"); code != http.StatusNotFound {
		t.Fatalf("存在しない参照は 404 のはず: %d %s", code, body)
	}

	// diff(Change 詳細用): forge change diff のテキストがそのまま返る。
	var diff diffResult
	decodeJSON(t, sf.mustGet("/api/diff?ref=demo:CH-000001"), &diff)
	if !strings.Contains(diff.Diff, "+work") {
		t.Fatalf("diff テキストが取れていません: %q", diff.Diff)
	}

	// reconcile(dry-run)も CLI と同一の予定アクション列。
	var planned reconcileResult
	decodeJSON(t, sf.mustPost("/api/reconcile", map[string]any{"dry_run": true}), &planned)
	if planned.Output != f.mustCst("reconcile", "--dry-run") {
		t.Fatalf("reconcile --dry-run が CLI と一致しません\nHTTP:\n%s", planned.Output)
	}
	if planned.Planned == 0 {
		t.Fatalf("予定アクションが 0 件です")
	}

	// 書き: approve → inbox が提示した review → submit → accept の一周を HTTP だけで行う。
	sf.mustPost("/api/approve", map[string]any{"id": "T-000002"})
	if f.requestJSON("T-000002").Status != "ready" {
		t.Fatalf("HTTP の approve が効いていません")
	}
	var reviewAction *InboxItem
	for index := range inboxHTTP.Items {
		if inboxHTTP.Items[index].Ref == "repo:CH-000005" {
			reviewAction = &inboxHTTP.Items[index]
			break
		}
	}
	if reviewAction == nil || reviewAction.Action != "review" ||
		reviewAction.ReviewKind != "operator" {
		t.Fatalf("inbox が次の必須 review を提示していません: %+v", reviewAction)
	}
	sf.mustPost("/api/"+reviewAction.Action, map[string]any{
		"ref": reviewAction.Ref, "verdict": "pass", "by": "tester", "kind": reviewAction.ReviewKind,
	})

	var afterReview InboxResult
	decodeJSON(t, sf.mustGet("/api/inbox"), &afterReview)
	var submitAction *InboxItem
	for index := range afterReview.Items {
		if afterReview.Items[index].Ref == reviewAction.Ref {
			submitAction = &afterReview.Items[index]
			break
		}
	}
	if submitAction == nil || submitAction.Action != "submit" || submitAction.ReviewKind != "" {
		t.Fatalf("全必須 review 後に submit が提示されません: %+v", submitAction)
	}
	sf.mustPost("/api/"+submitAction.Action, map[string]any{"ref": submitAction.Ref})
	merged := false
	for _, change := range f.changesJSON() {
		if change.ID == "CH-000005" && change.Status == "merged" {
			merged = true
		}
	}
	if !merged {
		t.Fatalf("HTTP の submit が効いていません")
	}
	sf.mustPost("/api/accept", map[string]any{"id": "T-000010"})
	if f.requestJSON("T-000010").Status != "done" {
		t.Fatalf("HTTP の accept が効いていません")
	}

	// resolve: choice 未指定なら選択肢を返す(CLI と同じ振る舞い)。
	var resolved ResolveResult
	decodeJSON(t, sf.mustPost("/api/resolve", map[string]any{"ref": "run-20260101000003-0003"}), &resolved)
	if len(resolved.Choices) != 2 {
		t.Fatalf("選択肢: %+v", resolved)
	}

	// cancel も 1:1。
	sf.mustPost("/api/cancel", map[string]any{"ref": "T-000009"})
	if f.requestJSON("T-000009").Status != "cancelled" {
		t.Fatalf("HTTP の cancel が効いていません")
	}

	// 保留(exit 2 相当)は 409、エラーは 500。
	f.write(filepath.Join(f.repo, "dirty.txt"), "dirty\n")
	f.sh(f.repo, "git", "add", "-A")
	code, body := sf.post("/api/submit", map[string]any{"ref": "demo:CH-000001"})
	if code != http.StatusConflict {
		t.Fatalf("前提不成立の submit は 409 のはず: %d %s", code, body)
	}
	var failure actionResult
	decodeJSON(t, body, &failure)
	if failure.Ok || failure.Error == "" {
		t.Fatalf("409 の本体: %+v", failure)
	}
	if code, body := sf.post("/api/approve", map[string]any{"id": "T-9999"}); code != http.StatusNotFound {
		t.Fatalf("存在しない依頼の approve は 404 のはず: %d %s", code, body)
	}
	if code, body := sf.post("/api/approve", nil); code != http.StatusBadRequest {
		t.Fatalf("引数の無い approve は 400 のはず: %d %s", code, body)
	}
}

// --- 系列 2: SSE(ポーリングによる変化検知)と通知 ----------------------------

func sseEvents(t *testing.T, body io.Reader) chan sseMessage {
	t.Helper()
	events := make(chan sseMessage, 64)
	go func() {
		defer close(events)
		reader := bufio.NewReader(body)
		current := sseMessage{}
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				return
			}
			line = strings.TrimRight(line, "\r\n")
			switch {
			case strings.HasPrefix(line, "event: "):
				current.event = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				current.data = strings.TrimPrefix(line, "data: ")
			case line == "":
				if current.event != "" {
					select {
					case events <- current:
					default:
					}
				}
				current = sseMessage{}
			}
		}
	}()
	return events
}

func waitSSE(t *testing.T, events chan sseMessage, name string, timeout time.Duration) sseMessage {
	t.Helper()
	deadline := time.After(timeout)
	for {
		select {
		case event, ok := <-events:
			if !ok {
				t.Fatalf("SSE が切断されました(%s を待っていました)", name)
			}
			if event.event == name {
				return event
			}
		case <-deadline:
			t.Fatalf("SSE イベント %s が届きません", name)
		}
	}
}

// writeConfigWithNotify は notify_command 付きの config を書く(e2e の writeConfig と同じ形)。
func (f *fixture) writeConfigWithNotify(notify string) {
	f.t.Helper()
	f.write(filepath.Join(f.home, "config.json"), mustJSON(map[string]any{
		"tracker_home":   f.tracker,
		"runner_home":    f.home,
		"repos":          map[string]string{"demo": f.repo},
		"profiles":       map[string]any{"demo": map[string]string{"default": "auto"}},
		"wip":            map[string]int{"global": 3, "per_project": 2},
		"notify_command": notify,
		"bins": map[string]any{
			"forge":  forgeBinary,
			"track":  trackBinary,
			"know":   knowBinary,
			"runner": runnerBinary,
		},
	}))
}

var (
	notifyOnce    sync.Once
	notifyBinary  string
	notifyBuildEr error
)

// buildNotifyHelper は通知コマンドの受け口(testdata/notify)をこのテストのためだけにビルドする。
func buildNotifyHelper(t *testing.T) string {
	t.Helper()
	notifyOnce.Do(func() {
		moduleRoot, err := filepath.Abs(filepath.Join("..", ".."))
		if err != nil {
			notifyBuildEr = err
			return
		}
		suffix := ""
		if runtime.GOOS == "windows" {
			suffix = ".exe"
		}
		path := filepath.Join(filepath.Dir(helperBinary), "notify"+suffix)
		command := exec.Command("go", "build", "-o", path, "./internal/constellation/testdata/notify")
		command.Dir = moduleRoot
		if output, err := command.CombinedOutput(); err != nil {
			notifyBuildEr = fmt.Errorf("%v\n%s", err, output)
			return
		}
		notifyBinary = path
	})
	if notifyBuildEr != nil {
		t.Fatalf("notify ヘルパをビルドできません: %v", notifyBuildEr)
	}
	return notifyBinary
}

func TestServeSSENotifiesOnPollTick(t *testing.T) {
	f := newFixture(t, "exit 0")
	notifyFile := filepath.Join(f.home, "notified.jsonl")
	t.Setenv("CST_NOTIFY_FILE", notifyFile)
	f.writeConfigWithNotify(buildNotifyHelper(t))

	sf := newServeFixture(t, f)
	sf.runLoop(t, 100*time.Millisecond)

	response, err := sf.http.Client().Get(sf.http.URL + "/api/events")
	if err != nil {
		t.Fatalf("SSE に接続できません: %v", err)
	}
	defer response.Body.Close()
	if got := response.Header.Get("Content-Type"); !strings.HasPrefix(got, "text/event-stream") {
		t.Fatalf("SSE の Content-Type: %s", got)
	}
	events := sseEvents(t, response.Body)
	waitSSE(t, events, "ready", 10*time.Second)

	// 状態を CLI 側で変える(serve はドメイン状態を持たないので、外からの変化も拾える)。
	f.track("new", "--title", "SSE の検証", "--project", "demo", "--level", "C")

	event := waitSSE(t, events, "change", 20*time.Second)
	var payload struct {
		Areas []string `json:"areas"`
	}
	decodeJSON(t, []byte(event.data), &payload)
	if !containsString(payload.Areas, "inbox") || !containsString(payload.Areas, "status") {
		t.Fatalf("変化した領域のヒントがありません: %s", event.data)
	}

	// inbox の新項目は notify_command へ委譲される(1 引数 = 項目の要約 JSON)。
	deadline := time.Now().Add(20 * time.Second)
	line := ""
	for time.Now().Before(deadline) {
		raw, err := os.ReadFile(notifyFile)
		if err == nil && strings.TrimSpace(string(raw)) != "" {
			line = strings.TrimSpace(strings.Split(strings.TrimSpace(string(raw)), "\n")[0])
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if line == "" {
		t.Fatalf("通知コマンドが起動されていません: %s", notifyFile)
	}
	var notified InboxItem
	decodeJSON(t, []byte(line), &notified)
	if notified.Ref != "T-000001" || notified.Kind != KindApproveWait {
		t.Fatalf("通知の内容: %+v", notified)
	}

	// 変化が無いあいだは鳴らない(ハッシュ比較で抑止している)。
	select {
	case event := <-events:
		if event.event == "change" {
			t.Fatalf("変化していないのに change が届きました: %s", event.data)
		}
	case <-time.After(700 * time.Millisecond):
	}
}

// --- 系列 2b: 書き込み直後の即時反映(I-0029)と GET の投影キャッシュ ---------
//
// POST(approve 等)成功時は次のポーリング周期を待たず、投影キャッシュを同期的に作り直して
// SSE を即時発火する。GET(inbox/status/metrics)はその投影キャッシュから即答し、
// 未計算のとき・`?fresh=1` のときだけドメイン CLI を再 exec する。

// POST の成功直後、ポーリング周期(ここでは意図的に長く取る)を待たずに SSE change が届くこと。
func TestServeWriteRefreshesImmediately(t *testing.T) {
	f := goldenFixture(t)
	sf := newServeFixture(t, f)
	// poll_interval を長く取り、SSE が周期起動ではなく POST 直後の同期更新で届くことを区別する。
	sf.runLoop(t, 10*time.Second)

	response, err := sf.http.Client().Get(sf.http.URL + "/api/events")
	if err != nil {
		t.Fatalf("SSE に接続できません: %v", err)
	}
	defer response.Body.Close()
	events := sseEvents(t, response.Body)
	waitSSE(t, events, "ready", 10*time.Second)

	start := time.Now()
	sf.mustPost("/api/approve", map[string]any{"id": "T-000002"})
	// poll_interval(10 秒)より十分短いタイムアウトで届けば、周期起動ではなく即時反映によるもの。
	event := waitSSE(t, events, "change", 3*time.Second)
	if elapsed := time.Since(start); elapsed >= 3*time.Second {
		t.Fatalf("SSE の到達が遅すぎます(ポーリング周期待ちの疑い): %s", elapsed)
	}
	var payload struct {
		Areas []string `json:"areas"`
	}
	decodeJSON(t, []byte(event.data), &payload)
	if !containsString(payload.Areas, "inbox") {
		t.Fatalf("approve による inbox の変化が届いていません: %s", event.data)
	}
}

// GET(inbox/status/metrics)は投影キャッシュから応答し、2 回目以降の GET では再計算が
// 走らない(内部カウンタで検証)。`?fresh=1` は強制的に再計算する。
func TestServeGETRespondsFromCache(t *testing.T) {
	f := goldenFixture(t)
	sf := newServeFixture(t, f)

	response, err := sf.http.Client().Get(sf.http.URL + "/api/inbox")
	if err != nil {
		t.Fatalf("GET /api/inbox に失敗しました: %v", err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/inbox が %d を返しました", response.StatusCode)
	}
	if age := response.Header.Get("X-State-Age-Ms"); age == "" {
		t.Fatalf("X-State-Age-Ms ヘッダがありません")
	}
	first := sf.server.projectionComputeCount()
	if first != 1 {
		t.Fatalf("最初の GET でちょうど 1 回だけ計算されるはずです: %d", first)
	}

	// 同じ投影を何度読んでも再計算は走らない。
	for i := 0; i < 3; i++ {
		sf.mustGet("/api/inbox")
		sf.mustGet("/api/status")
		sf.mustGet("/api/status?project=demo")
		sf.mustGet("/api/metrics")
	}
	if got := sf.server.projectionComputeCount(); got != first {
		t.Fatalf("キャッシュ済みの GET で再計算が走りました: %d -> %d", first, got)
	}

	// ?fresh=1 は強制的に再計算する。
	sf.mustGet("/api/inbox?fresh=1")
	if got := sf.server.projectionComputeCount(); got != first+1 {
		t.Fatalf("fresh=1 で再計算されていません: %d -> %d", first, got)
	}

	// 書き込み成功後は投影キャッシュが作り直され、以後の GET は新しい計算結果を再利用する(再計算は増えない)。
	afterFresh := sf.server.projectionComputeCount()
	sf.mustPost("/api/approve", map[string]any{"id": "T-000002"})
	afterWrite := sf.server.projectionComputeCount()
	if afterWrite != afterFresh+1 {
		t.Fatalf("書き込み成功で投影キャッシュが 1 回だけ作り直されるはずです: %d -> %d", afterFresh, afterWrite)
	}
	var inboxHTTP InboxResult
	decodeJSON(t, sf.mustGet("/api/inbox"), &inboxHTTP)
	if got := sf.server.projectionComputeCount(); got != afterWrite {
		t.Fatalf("書き込み後の GET で再計算が走りました: %d -> %d", afterWrite, got)
	}
	if f.requestJSON("T-000002").Status != "ready" {
		t.Fatalf("HTTP の approve が効いていません")
	}
}

// --- 系列 3: autopilot ------------------------------------------------------

func TestServeMetricsUsesIndependentTTLCache(t *testing.T) {
	f := goldenFixture(t)
	sf := newServeFixture(t, f)

	sf.mustGet("/api/metrics")
	sf.server.metrics.Lock()
	first := sf.server.metricCache.computedAt
	sf.server.metrics.Unlock()
	if first.IsZero() {
		t.Fatal("metrics cache was not populated")
	}

	sf.server.refresh()
	sf.mustGet("/api/metrics")
	sf.server.metrics.Lock()
	second := sf.server.metricCache.computedAt
	sf.server.metricCache.computedAt = time.Now().Add(-metricsCacheTTL - time.Second)
	sf.server.metrics.Unlock()
	if !second.Equal(first) {
		t.Fatalf("projection refresh invalidated metrics TTL cache: %s -> %s", first, second)
	}

	sf.mustGet("/api/metrics")
	sf.server.metrics.Lock()
	third := sf.server.metricCache.computedAt
	sf.server.metrics.Unlock()
	if !third.After(second) {
		t.Fatalf("expired metrics cache was not recomputed: %s -> %s", second, third)
	}
}

func TestServeMetricsRecomputesAfterProjectionRecovery(t *testing.T) {
	cfg := Config{TrackerHome: filepath.Join(t.TempDir(), "tracker")}
	server := newServer(cfg, nil)
	setProjection := func(state *State, err error) {
		server.mu.Lock()
		server.cache = projectionCache{computedAt: time.Now(), state: state, err: err}
		server.mu.Unlock()
	}

	failedState := &State{cfg: cfg, tools: newTools(cfg)}
	setProjection(failedState, errors.New("tracker unavailable"))
	failed := httptest.NewRecorder()
	server.handler().ServeHTTP(failed, httptest.NewRequest(http.MethodGet, "/api/metrics", nil))
	if failed.Code == http.StatusOK {
		t.Fatalf("failed projection returned success: %s", failed.Body.String())
	}
	server.metrics.Lock()
	failedCachedAt := server.metricCache.computedAt
	server.metrics.Unlock()
	if !failedCachedAt.IsZero() {
		t.Fatalf("metrics from a failed projection were cached at %s", failedCachedAt)
	}

	recoveredState := &State{
		cfg: cfg, tools: newTools(cfg),
		Requests: []Request{{ID: "T-000001", Kind: "request", Status: "ready"}},
	}
	setProjection(recoveredState, nil)
	recovered := httptest.NewRecorder()
	server.handler().ServeHTTP(recovered, httptest.NewRequest(http.MethodGet, "/api/metrics", nil))
	if recovered.Code != http.StatusOK {
		t.Fatalf("recovered projection returned %d: %s", recovered.Code, recovered.Body.String())
	}
	var result MetricsResult
	decodeJSON(t, recovered.Body.Bytes(), &result)
	if result.Total.Count != 1 || len(result.Requests) != 1 || result.Requests[0].ID != "T-000001" {
		t.Fatalf("recovered metrics reused the failed result: %+v", result)
	}
}

func TestServeStaticAssetsSupportConditionalGET(t *testing.T) {
	server := newServer(Config{}, nil)
	handler := server.handler()

	first := httptest.NewRecorder()
	handler.ServeHTTP(first, httptest.NewRequest(http.MethodGet, "/app.js", nil))
	if first.Code != http.StatusOK {
		t.Fatalf("initial static GET: %d", first.Code)
	}
	etag := first.Header().Get("ETag")
	if etag == "" {
		t.Fatal("static response has no ETag")
	}
	if cacheControl := first.Header().Get("Cache-Control"); cacheControl != "no-cache" {
		t.Fatalf("Cache-Control=%q, want no-cache", cacheControl)
	}

	request := httptest.NewRequest(http.MethodGet, "/app.js", nil)
	request.Header.Set("If-None-Match", etag)
	conditional := httptest.NewRecorder()
	handler.ServeHTTP(conditional, request)
	if conditional.Code != http.StatusNotModified {
		t.Fatalf("conditional static GET: %d", conditional.Code)
	}
	if conditional.Body.Len() != 0 {
		t.Fatalf("304 response contained %d bytes", conditional.Body.Len())
	}
	if got := conditional.Header().Get("ETag"); got != etag {
		t.Fatalf("304 ETag=%q, want %q", got, etag)
	}
}

func TestServeAutopilotTickPerformsOneFullReload(t *testing.T) {
	home := t.TempDir()
	server := newServer(Config{
		Home: home, Path: filepath.Join(home, "config.json"),
		TrackerHome: filepath.Join(home, "tracker"),
		RunnerHome:  filepath.Join(home, "runner"),
	}, nil)
	server.refresh()
	server.setAutopilotHuman(true)

	loads := 0
	server.afterProjectionRead = func() { loads++ }
	server.tick()
	if loads != 1 {
		t.Fatalf("autopilot tick performed %d full reloads, want 1", loads)
	}
}

func TestServeReconcileReloadsStateBeforeMutation(t *testing.T) {
	f := newFixture(t, "exit 0")
	f.track("new", "--title", "cancel before reconcile", "--project", "demo", "--level", "C")
	f.track("approve", "T-000001")
	sf := newServeFixture(t, f)

	sf.server.refresh()
	f.track("cancel", "T-000001")

	var result reconcileResult
	decodeJSON(t, sf.mustPost("/api/reconcile", map[string]any{"dry_run": false}), &result)
	if result.Planned != 0 || result.Executed != 0 || result.Failed != 0 {
		t.Fatalf("reconcile used its stale ready projection: %+v", result)
	}
	if runs := f.runsJSON(); len(runs) != 0 {
		t.Fatalf("reconcile created a run for an externally cancelled request: %+v", runs)
	}
	if leases := countLeasedWorktrees(t, f.repo); leases != 0 {
		t.Fatalf("reconcile created %d worktree leases for an externally cancelled request", leases)
	}
}

func TestServeAutopilotReloadsStateBeforeMutation(t *testing.T) {
	f := newFixture(t, "exit 0")
	f.track("new", "--title", "cancel before autopilot", "--project", "demo", "--level", "C")
	f.track("approve", "T-000001")
	sf := newServeFixture(t, f)

	sf.server.refresh()
	f.track("cancel", "T-000001")
	sf.server.setAutopilotHuman(true)
	sf.server.tick()

	if runs := f.runsJSON(); len(runs) != 0 {
		t.Fatalf("autopilot created a run for an externally cancelled request: %+v", runs)
	}
	if leases := countLeasedWorktrees(t, f.repo); leases != 0 {
		t.Fatalf("autopilot created %d worktree leases for an externally cancelled request", leases)
	}
}

func TestServeAutopilotRunsReconcile(t *testing.T) {
	f := newFixture(t, verifyChecksWorked())
	f.track("new", "--title", "worked.txt を追加する", "--project", "demo", "--level", "C")
	contract := filepath.Join(f.home, "contract.md")
	f.write(contract, "## 目的\nworked.txt を作る\n\n## 受入条件\nworked.txt が存在すること\n\n## 検証方法\nforge の verify\n")
	f.track("edit", "T-000001", "--body", contract)

	sf := newServeFixture(t, f)

	// config 既定は off。
	var state autopilotState
	decodeJSON(t, sf.mustGet("/api/autopilot"), &state)
	if state.On {
		t.Fatalf("autopilot の既定は off のはずです")
	}

	sf.mustPost("/api/approve", map[string]any{"id": "T-000001"})
	sf.runLoop(t, 300*time.Millisecond)

	// off のあいだは何も進まない。
	time.Sleep(1500 * time.Millisecond)
	if runs := f.runsJSON(); len(runs) != 0 {
		t.Fatalf("autopilot off なのに run が始まっています: %+v", runs)
	}
	if status := f.requestJSON("T-000001").Status; status != "ready" {
		t.Fatalf("autopilot off なのに依頼が進んでいます: %s", status)
	}

	// on にすると poll 周期ごとに reconcile 1 パスが回り、依頼が done まで進む。
	decodeJSON(t, sf.mustPost("/api/autopilot", map[string]any{"on": true}), &state)
	if !state.On {
		t.Fatalf("autopilot を on にできません")
	}
	deadline := time.Now().Add(180 * time.Second)
	done := false
	for time.Now().Before(deadline) {
		if f.requestJSON("T-000001").Status == "done" {
			done = true
			break
		}
		time.Sleep(300 * time.Millisecond)
	}
	if !done {
		t.Fatalf("autopilot で依頼が done になりません:\n%s", f.mustCst("status"))
	}

	changes := f.changesJSON()
	if len(changes) != 1 || changes[0].Status != "merged" {
		t.Fatalf("Change: %+v", changes)
	}
	if _, err := os.Stat(filepath.Join(f.repo, "worked.txt")); err != nil {
		t.Fatalf("成果物が default branch に入っていません: %v", err)
	}

	// off に戻せる(実行時切替)。
	decodeJSON(t, sf.mustPost("/api/autopilot", map[string]any{"on": false}), &state)
	if state.On {
		t.Fatalf("autopilot を off にできません")
	}
	decodeJSON(t, sf.mustGet("/api/autopilot"), &state)
	if state.On {
		t.Fatalf("off が保持されていません")
	}
	// off にした後は新しい依頼を作っても進まない。
	f.track("new", "--title", "止まっていること", "--project", "demo", "--level", "C")
	f.mustCst("approve", "T-000002")
	time.Sleep(1500 * time.Millisecond)
	if status := f.requestJSON("T-000002").Status; status != "ready" {
		t.Fatalf("off にしたのに進んでいます: %s", status)
	}
}

// --- 系列 4: 同梱 UI の静的検証 ----------------------------------------------

func TestServeWebUIIsSelfContained(t *testing.T) {
	server, httpServer := newSecurityTestServer(t)
	get := func(path string) (int, []byte) {
		response, err := httpServer.Client().Get(httpServer.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		return response.StatusCode, readHTTPResponse(t, response)
	}
	mustGet := func(path string) []byte {
		code, body := get(path)
		if code != http.StatusOK {
			t.Fatalf("GET %s: %d %s", path, code, body)
		}
		return body
	}

	index := string(mustGet("/"))
	// C6.5 の Preact ナビと固定コンテンツ枠の mount point がある。
	for _, fragment := range []string{
		"<title>constellation</title>",
		`id="navigation-root"`, `id="header-root"`, `id="system-health"`, `id="view"`,
		"/app.js", "/style.css",
	} {
		if !strings.Contains(index, fragment) {
			t.Fatalf("UI に %q がありません", fragment)
		}
	}
	// 旧ナビ(C6.2 の Inbox / Board、C6.3 の ホーム / 進行中 / 記録 / 道具箱)は残っていないこと。
	for _, gone := range []string{
		`href="#/inbox"`, `href="#/board"`, `href="#/change`,
		`href="#/home"`, `href="#/flow"`, `href="#/archive"`, `href="#/toolbox"`,
	} {
		if strings.Contains(index, gone) {
			t.Fatalf("ナビに %q が残っています", gone)
		}
	}
	// 同梱物はすべて取得できること(C6.2 で app.js を views/*.js へ分割したので列挙で拾う)。
	assets := map[string]string{"/": index}
	if err := fs.WalkDir(webuiFS, "webui", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		served := strings.TrimPrefix(path, "webui")
		if served == "/index.html" {
			return nil
		}
		assets[served] = string(mustGet(served))
		return nil
	}); err != nil {
		t.Fatalf("同梱物を列挙できません: %v", err)
	}
	// index.html または要求時ロードされる ESM が全ての JS を参照していること。
	references := index
	for path, body := range assets {
		if strings.HasSuffix(path, ".js") && !strings.HasPrefix(path, "/vendor/") {
			references += body
		}
	}
	for path := range assets {
		if !strings.HasSuffix(path, ".js") {
			continue
		}
		referenced := strings.Contains(index, `src="`+path+`"`) || strings.Contains(references, path)
		if strings.HasPrefix(path, "/vendor/") {
			referenced = referenced || strings.Contains(references, "../vendor/"+filepath.Base(path))
		}
		if !referenced {
			t.Fatalf("UI が %s を読み込んでいません", path)
		}
	}

	// 外部 CDN 参照を持たない(完全自己完結)。
	external := regexp.MustCompile(`(?i)(https?:)?//[a-z0-9.-]+\.[a-z]{2,}/`)
	for path, body := range assets {
		if strings.HasPrefix(path, "/vendor/") {
			continue // バージョン固定済みの vendored distribution は内容を変更・再検査しない。
		}
		if match := external.FindString(body); match != "" {
			t.Fatalf("%s が外部を参照しています: %s", path, match)
		}
	}
	// default-src 'self' で拒否される inline script/style を持たない。
	inlineScript := false
	for _, tag := range regexp.MustCompile(`(?is)<script[^>]*>`).FindAllString(index, -1) {
		inlineScript = inlineScript || !strings.Contains(strings.ToLower(tag), " src=")
	}
	if inlineScript || strings.Contains(strings.ToLower(index), "<style") ||
		regexp.MustCompile(`(?i)\sstyle=`).FindString(index) != "" {
		t.Fatalf("index.html に CSP で拒否される inline script/style があります")
	}
	for path, body := range assets {
		if strings.HasPrefix(path, "/vendor/") {
			continue
		}
		if strings.HasSuffix(path, ".js") && strings.Contains(body, ".style.") {
			t.Fatalf("%s が CSP で拒否される inline style を設定しています", path)
		}
	}

	// UI が呼ぶ API がすべて実在すること(承認ボタンの POST 先を含む)。
	mux := server.mux()
	pattern := regexp.MustCompile(`['"]/api/[a-z_-]+(?:/[a-z_-]+)?`)
	found := map[string]bool{}
	for path, body := range assets {
		for _, match := range pattern.FindAllString(body, -1) {
			api := strings.TrimLeft(match, `'"`)
			found[api] = true
			routed := false
			for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodPut} {
				if _, matched := mux.Handler(httptest.NewRequest(method, api, nil)); matched != "" &&
					matched != "GET /" && !strings.HasSuffix(matched, " /api/") {
					routed = true
				}
			}
			if !routed {
				t.Fatalf("%s が実在しない API を呼んでいます: %s", path, api)
			}
		}
	}
	for _, want := range []string{
		"/api/inbox", "/api/status", "/api/diff", "/api/events",
		"/api/approve", "/api/submit", "/api/accept", "/api/resolve", "/api/review",
		"/api/cancel",
		"/api/request", "/api/board/seen",
		// 各領域が自分の読みと書きを持つ。
		"/api/knowledge/entries", "/api/knowledge/entry", "/api/knowledge/select",
		"/api/knowledge/search", "/api/knowledge/candidates",
		"/api/runs", "/api/run", "/api/run/tail", "/api/run/cancel", "/api/run/resume",
		"/api/profiles", "/api/profile", "/api/profile/new",
		"/api/repo", "/api/repo-config", "/api/repo/return", "/api/request/new", "/api/request/edit",
		"/api/config", "/api/profile-options", "/api/metrics",
		"/api/terminal/sessions", "/api/terminal/ws",
	} {
		if !found[want] {
			t.Fatalf("UI から %s が呼ばれていません", want)
		}
	}

	bundle := ""
	for _, body := range assets {
		bundle += body
	}
	// 各領域の描画と、共有のレイアウト部品がそろっていること。
	for _, fragment := range []string{
		"renderTasks", "renderKnowledgeArea", "renderAgents", "renderRepos", "renderSettings", "renderTerminalArea",
		"dataTable", "masterDetail", "innerTabs", "openModal", "lazyGet",
		"renderDiff", "stageBar", "stageBadge", "evidenceChips", "cliDetails",
		"mountNavigation", "preact-standalone.module.js", "BOARD_STAGE_KEYS", "paintTaskDependencies",
		"function pager(", "function emptyState(", "function skeletonState(",
		"detail.next_attention", "次への注意",
		"groupedProfileOptions", "profile_scope", "result.shared", "result.projects", "<optgroup",
		"/api/board/seen", "/api/knowledge/candidates", "field-help",
	} {
		if !strings.Contains(bundle, fragment) {
			t.Fatalf("UI に %s がありません", fragment)
		}
	}
	// C6.3 の縦積み描画関数は残っていないこと(情報構造の作り直しであって、載せ替えではない)。
	for _, gone := range []string{
		"renderHome", "renderFlow", "renderArchive", "renderToolbox", "renderRequestDetail",
		"homeCard", "flowCard", "archiveCard", "changeRow", "runRow",
	} {
		if strings.Contains(bundle, gone) {
			t.Fatalf("UI に旧構成の描画関数 %s が残っています", gone)
		}
	}
	// C6.6: vocabulary API と対訳表を WebUI に残さない。
	for _, gone := range []string{
		"/api/vocabulary", "loadVocabulary", "VOCABULARY", "KIND_LABELS", "function term(",
	} {
		if strings.Contains(bundle, gone) {
			t.Fatalf("UI に廃止した語彙対応 %q が残っています", gone)
		}
	}
	// C6.5: serve のループ/API は残るが、WebUI に運転操作を露出しない。
	for _, gone := range []string{
		`"/api/autopilot"`, `'/api/autopilot'`, `"/api/reconcile"`, `'/api/reconcile'`,
		`id="autopilot"`, `id="reconcile-dry"`, `id="reconcile-run"`,
		"この先の予定を見る", "自動で 1 手進める", "自動運転・全体操作",
	} {
		if strings.Contains(bundle, gone) {
			t.Fatalf("WebUI に撤去対象の運転操作 %q が残っています", gone)
		}
	}
	// 共通 helper は core.js に一実装ずつとし、ビュー側へ複製しない。
	for _, helper := range []string{"pager", "emptyState", "skeletonState", "stageBadge", "uniqueValues"} {
		declaration := "function " + helper + "("
		if strings.Count(bundle, declaration) != 1 ||
			!strings.Contains(assets["/core.js"], declaration) {
			t.Fatalf("共通 helper %s が core.js の一実装になっていません", helper)
		}
	}
	// 各項目に CLI 併記の折りたたみがあること。
	if !strings.Contains(bundle, "<summary>cli") {
		t.Fatalf("UI に CLI 併記の折りたたみがありません")
	}
	// 未知のパスは 404(UI のフォールバックで隠さない)。
	if code, _ := get("/no-such-page"); code != http.StatusNotFound {
		t.Fatalf("未知のパスは 404 のはず: %d", code)
	}
}

// --- 系列 4b: C6.4 のレイアウト規約(静的検証) --------------------------------
//
// design-c64 §共通レイアウト規約 を UI の実体で確かめる。
//  1. 一覧はすべてテーブル部品(core.js の dataTable)経由で描く。ビューが <table> を直書きしない
//  2. 長文(diff / 実行ログ / 知識の本文 / 契約本文)は初期ロードで取らず、要求時ロード(lazyGet)で取る

// webuiAssets は同梱 UI のファイルを「served パス → 中身」で返す。
func webuiAssets(t *testing.T) map[string]string {
	t.Helper()
	assets := map[string]string{}
	if err := fs.WalkDir(webuiFS, "webui", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		raw, err := fs.ReadFile(webuiFS, path)
		if err != nil {
			return err
		}
		assets[strings.TrimPrefix(path, "webui")] = string(raw)
		return nil
	}); err != nil {
		t.Fatalf("同梱物を読めません: %v", err)
	}
	return assets
}

func TestServeWebUIUsesLayoutComponents(t *testing.T) {
	assets := webuiAssets(t)

	// 1. 一覧を持つ領域はテーブル部品経由。タスクの kanban / DAG は目的別表示なので除く。
	for _, view := range []string{
		"/views/tasks.js", "/views/knowledge.js", "/views/agents.js",
		"/views/repos.js",
	} {
		body, ok := assets[view]
		if !ok {
			t.Fatalf("%s がありません", view)
		}
		if !strings.Contains(body, "dataTable(") {
			t.Fatalf("%s の一覧がテーブル部品(dataTable)を通っていません", view)
		}
	}
	// 表の組み立てはテーブル部品(core.js)の中だけ。ビューは列定義を渡すだけにする。
	for path, body := range assets {
		if !strings.HasPrefix(path, "/views/") {
			continue
		}
		if path == "/views/terminal.js" {
			if !strings.Contains(body, "preact-standalone.module.js") || !strings.Contains(body, "<table") {
				t.Fatalf("terminal view が Preact の宣言的なセッション表を使っていません")
			}
			continue
		}
		if strings.Contains(body, "<table") {
			t.Fatalf("%s が <table> を直書きしています(core.js のテーブル部品を使うこと)", path)
		}
	}
	for _, view := range []string{"/shell.js", "/views/tasks.js"} {
		body := assets[view]
		if !strings.Contains(body, "preact-standalone.module.js") {
			t.Fatalf("%s が Preact+htm を使っていません", view)
		}
	}
	repos := assets["/views/repos.js"]
	for _, legacyKey := range []string{"review" + "_kinds", "human" + "_review"} {
		if strings.Contains(repos, legacyKey) {
			t.Fatalf("repos view still contains legacy submit rule key %q", legacyKey)
		}
	}
	tasks := assets["/views/tasks.js"]
	for _, fragment := range []string{
		`data-task-tab=${tab.key}`, `data-kanban-stage=${stage}`,
		"request.links", "depends_on", "depended_on_by", "paintTaskDependencies",
		"data-board-seen", "data-board-stage-filter",
	} {
		if !strings.Contains(tasks, fragment) {
			t.Fatalf("タスク管理に %q がありません", fragment)
		}
	}
	for _, gone := range []string{"taskGraph", "task-graph", "data-graph-node", "依存グラフ"} {
		if strings.Contains(tasks, gone) {
			t.Fatalf("全体依存グラフ %q が残っています", gone)
		}
	}
	if strings.Contains(assets["/core.js"], "さらに表示") {
		t.Fatal("共通一覧に無限伸長の「さらに表示」が残っています")
	}

	// 2. 要求時ロード: 長文を返す読みは lazyGet(選択 / 展開したときの入口)からのみ呼ぶ。
	deferred := []string{
		"'/api/diff?ref=",             // 差分
		"'/api/run/tail?id=",          // 実行ログの tail
		"'/api/run?id=",               // manifest / セクション
		"'/api/knowledge/entry?name=", // 知識の本文
		"'/api/request?id=",           // 契約本文
	}
	for path, body := range assets {
		for _, line := range strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n") {
			for _, marker := range deferred {
				if !strings.Contains(line, marker) {
					continue
				}
				if !strings.Contains(line, "lazyGet(") {
					t.Fatalf("%s が %s を初期ロードで呼んでいます(lazyGet を通すこと): %s",
						path, strings.Trim(marker, "'"), strings.TrimSpace(line))
				}
			}
		}
	}
	// lazyGet が実在し、要求時ロードの入口として core.js にあること。
	if !strings.Contains(assets["/core.js"], "async function lazyGet(") {
		t.Fatalf("core.js に要求時ロードの入口(lazyGet)がありません")
	}
	// /api/status の通常応答には契約本文があるため、一覧は本文を除く summary を明示して読む。
	for _, view := range []string{"/views/tasks.js", "/views/repos.js"} {
		if !strings.Contains(assets[view], "/api/status?summary=1") {
			t.Fatalf("%s が契約本文を含む /api/status を初期ロードしています(summary=1 を使うこと)", view)
		}
	}
}

func TestServeStatusSummaryOmitsRequestBodies(t *testing.T) {
	sf := newServeFixture(t, goldenFixture(t))

	var full StatusResult
	decodeJSON(t, sf.mustGet("/api/status"), &full)
	hasBody := false
	for _, row := range full.Rows {
		hasBody = hasBody || row.Request.Body != ""
	}
	if !hasBody {
		t.Fatalf("通常の /api/status に契約本文がなく、summary の検査条件を満たしません")
	}

	var summary StatusResult
	decodeJSON(t, sf.mustGet("/api/status?summary=1"), &summary)
	if len(summary.Rows) != len(full.Rows) {
		t.Fatalf("summary で行数が変わりました: full=%d summary=%d", len(full.Rows), len(summary.Rows))
	}
	for _, row := range summary.Rows {
		if row.Request.Body != "" {
			t.Fatalf("summary に %s の契約本文が含まれています", row.Request.ID)
		}
	}

	// summary の生成で投影キャッシュを書き換えていないこと。
	var after StatusResult
	decodeJSON(t, sf.mustGet("/api/status"), &after)
	afterHasBody := false
	for _, row := range after.Rows {
		afterHasBody = afterHasBody || row.Request.Body != ""
	}
	if !afterHasBody {
		t.Fatalf("summary が通常の /api/status の契約本文を消しました")
	}
}

// --- 系列 5: ループバック以外へはバインドしない -------------------------------

func freePort(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("空きポートを取れません: %v", err)
	}
	defer listener.Close()
	_, port, err := net.SplitHostPort(listener.Addr().String())
	if err != nil {
		t.Fatalf("ポートを取れません: %v", err)
	}
	return port
}

func TestServeBindsLoopbackOnly(t *testing.T) {
	f := newFixture(t, "exit 0")

	for _, addr := range []string{"0.0.0.0:9700", "192.168.10.5:9700", "example.com:9700", ":9700"} {
		code, stdout, stderr := f.cst("serve", "--addr", addr)
		if code == 0 {
			t.Fatalf("%s へのバインドが拒否されていません: %s%s", addr, stdout, stderr)
		}
		if !strings.Contains(stderr, "バインドしません") {
			t.Fatalf("%s の拒否理由が不明です: %s", addr, stderr)
		}
	}
	// 拒否の判定は listen 前に行う(checkAddr 単体でも同じ)。
	for _, addr := range []string{"127.0.0.1:9700", "localhost:9700", "[::1]:9700"} {
		if err := checkAddr(addr); err != nil {
			t.Fatalf("%s は許可されるはずです: %v", addr, err)
		}
	}

	// ループバックなら実バイナリで起動して API と UI を返す。
	addr := "127.0.0.1:" + freePort(t)
	command := exec.Command(cstBinary, "--home", f.home, "serve", "--addr", addr)
	if err := command.Start(); err != nil {
		t.Fatalf("cst serve を起動できません: %v", err)
	}
	defer func() {
		_ = command.Process.Kill()
		_, _ = command.Process.Wait()
	}()

	client := &http.Client{Timeout: 5 * time.Second}
	deadline := time.Now().Add(30 * time.Second)
	var body []byte
	for time.Now().Before(deadline) {
		response, err := client.Get("http://" + addr + "/api/inbox")
		if err == nil {
			body, _ = io.ReadAll(response.Body)
			response.Body.Close()
			break
		}
		time.Sleep(150 * time.Millisecond)
	}
	var inbox InboxResult
	decodeJSON(t, body, &inbox)

	response, err := client.Get("http://" + addr + "/")
	if err != nil {
		t.Fatalf("UI を取得できません: %v", err)
	}
	defer response.Body.Close()
	page, _ := io.ReadAll(response.Body)
	if !strings.Contains(string(page), "constellation") {
		t.Fatalf("UI が返っていません: %s", page)
	}
}
