//go:build browser

package constellation

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/cdproto/emulation"
	cdpruntime "github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

func findLocalBrowser() string {
	names := []string{"chrome", "google-chrome", "google-chrome-stable", "chromium", "chromium-browser"}
	if runtime.GOOS == "windows" {
		names = append([]string{"msedge.exe", "chrome.exe"}, names...)
	}
	for _, name := range names {
		if path, err := exec.LookPath(name); err == nil {
			return path
		}
	}

	var candidates []string
	add := func(root string, suffixes ...string) {
		if root == "" {
			return
		}
		for _, suffix := range suffixes {
			candidates = append(candidates, filepath.Join(root, suffix))
		}
	}
	add(os.Getenv("PROGRAMFILES"),
		filepath.Join("Google", "Chrome", "Application", "chrome.exe"),
		filepath.Join("Microsoft", "Edge", "Application", "msedge.exe"))
	add(os.Getenv("PROGRAMFILES(X86)"),
		filepath.Join("Google", "Chrome", "Application", "chrome.exe"),
		filepath.Join("Microsoft", "Edge", "Application", "msedge.exe"))
	add(os.Getenv("LOCALAPPDATA"),
		filepath.Join("Google", "Chrome", "Application", "chrome.exe"),
		filepath.Join("Microsoft", "Edge", "Application", "msedge.exe"))
	if runtime.GOOS == "darwin" {
		candidates = append(candidates,
			"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
			"/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge")
	}
	for _, path := range candidates {
		if info, err := os.Stat(path); err == nil && !info.IsDir() {
			return path
		}
	}
	return ""
}

func startBrowserFixture(t *testing.T) (string, string, func(string), func(string), func()) {
	t.Helper()
	f := newFixture(t, "exit 0")
	f.track("new", "--title", "ブラウザ対象 A", "--project", "demo", "--level", "C")
	f.track("new", "--title", "ブラウザ対象 B", "--project", "demo", "--level", "B")
	f.track("new", "--title", "ブラウザ完了対象", "--project", "demo", "--level", "C")
	f.track("approve", "T-000001")
	f.track("approve", "T-000003")
	f.track("start", "T-000003")
	f.track("accept", "T-000003")
	f.track("new", "--title", "一括確認対象 A", "--project", "demo", "--level", "C")
	f.track("new", "--title", "一括確認対象 B", "--project", "demo", "--level", "C")
	for _, id := range []string{"T-000004", "T-000005"} {
		f.track("approve", id)
		f.track("start", id)
		f.track("accept", id)
	}
	f.track("new", "--title", "他端末確認の回帰", "--project", "demo", "--level", "C")
	f.track("approve", "T-000006")
	f.track("start", "T-000006")
	f.track("accept", "T-000006")
	f.track("link", "T-000001", "--depends-on", "T-000002")
	f.track("link", "T-000002", "--depends-on", "T-000001")
	f.track("approve", "T-000002")
	f.track("start", "T-000002")
	reviewChange := f.leaseChange("T-000002", "B", true, false)
	// 1 ページ分の行を画面内スクロールできる件数にして、詳細 sticky を実測する。
	for index := 0; index < 22; index++ {
		f.track("new", "--title", fmt.Sprintf("ブラウザ一覧 %02d", index+1), "--project", "demo", "--level", "C")
		f.write(filepath.Join(f.home, "profiles", fmt.Sprintf("browser-scroll-%02d.json", index+1)), mustJSON(map[string]any{
			"adapter": "command", "command": []string{helperBinary, "work", "{workspace}"},
			"env_allowlist": []string{}, "mcp_servers": map[string]any{}, "knowledge": nil,
		}))
	}
	storePath := f.writeStore()
	f.write(filepath.Join(storePath, "entries", "candidates", "SKILL.md"), `---
name: candidates
kind: rule
scope: global
inject: always
tags: [regression]
description: 候補と同名の知識
---

# candidates の本文
回帰テスト用の本文。
`)

	for index := 0; index < 22; index++ {
		name := fmt.Sprintf("browser-scroll-%02d", index+1)
		f.write(filepath.Join(storePath, "entries", name, "SKILL.md"), fmt.Sprintf(`---
name: %s
kind: rule
scope: global
inject: always
tags: [regression]
description: browser scroll regression %02d
---

# browser scroll regression
%s`, name, index+1, strings.Repeat("detail scroll regression\n", 180)))
	}

	cfg, err := LoadConfig(f.home)
	if err != nil {
		t.Fatalf("browser fixture の config を読めません: %v", err)
	}
	s := newServer(cfg, io.Discard)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("browser fixture 用ポートを確保できません: %v", err)
	}
	s.listenAddr = listener.Addr().String()
	var failedAPIMu sync.RWMutex
	failedAPI := ""
	var delayedAPIMu sync.RWMutex
	delayedAPI := ""
	handler := s.handler()
	httpServer := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/knowledge/entries" {
				time.Sleep(50 * time.Millisecond)
			}
			delayedAPIMu.RLock()
			delay := r.URL.Path == delayedAPI
			delayedAPIMu.RUnlock()
			if delay {
				time.Sleep(250 * time.Millisecond)
			}
			failedAPIMu.RLock()
			fail := r.URL.Path == failedAPI
			failedAPIMu.RUnlock()
			if fail {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = io.WriteString(w, `{"code":"browser_fixture","error":"fixture API failure"}`)
				return
			}
			handler.ServeHTTP(w, r)
		}),
		ReadHeaderTimeout: serveReadHeaderTimeout,
	}
	go func() {
		if err := httpServer.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			t.Logf("browser fixture server: %v", err)
		}
	}()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpServer.Shutdown(ctx)
	})
	setFailedAPI := func(path string) {
		failedAPIMu.Lock()
		failedAPI = path
		failedAPIMu.Unlock()
	}
	setDelayedAPI := func(path string) {
		delayedAPIMu.Lock()
		delayedAPI = path
		delayedAPIMu.Unlock()
	}
	broadcastChange := func() {
		s.broadcast("change", map[string]any{"areas": []string{"tasks"}})
	}
	return "http://" + listener.Addr().String() + "/", reviewChange, setFailedAPI, setDelayedAPI, broadcastChange
}

func TestBrowserWebUIRegression(t *testing.T) {
	browserPath := findLocalBrowser()
	if browserPath == "" {
		t.Skip("ローカルの Chrome / Edge が見つかりません")
	}
	baseURL, reviewChange, setFailedAPI, setDelayedAPI, broadcastChange := startBrowserFixture(t)

	options := append(chromedp.DefaultExecAllocatorOptions[:],
		chromedp.ExecPath(browserPath),
		chromedp.Headless,
		chromedp.DisableGPU,
		chromedp.NoSandbox,
		chromedp.Flag("disable-dev-shm-usage", true),
	)
	allocator, cancelAllocator := chromedp.NewExecAllocator(context.Background(), options...)
	defer cancelAllocator()
	browser, cancelBrowser := chromedp.NewContext(allocator)
	defer cancelBrowser()
	ctx, cancel := context.WithTimeout(browser, 120*time.Second)
	defer cancel()

	var browserErrorsMu sync.Mutex
	var browserErrors []string
	chromedp.ListenTarget(browser, func(event any) {
		var message string
		switch event := event.(type) {
		case *cdpruntime.EventConsoleAPICalled:
			if event.Type == cdpruntime.APITypeError {
				message = "console.error:"
				for _, arg := range event.Args {
					text := arg.Description
					if text == "" {
						text = string(arg.Value)
					}
					message += fmt.Sprintf(" %s", text)
				}
			}
		case *cdpruntime.EventExceptionThrown:
			message = "exception: " + event.ExceptionDetails.Error()
		}
		if message != "" {
			browserErrorsMu.Lock()
			browserErrors = append(browserErrors, message)
			browserErrorsMu.Unlock()
		}
	})

	if err := chromedp.Run(ctx,
		emulation.SetDeviceMetricsOverride(1280, 900, 1, false),
		chromedp.Navigate(baseURL+"#/tasks"),
		chromedp.WaitVisible(`aside.sidebar`, chromedp.ByQuery),
		chromedp.WaitVisible(`[data-task-tab="backlog"]`, chromedp.ByQuery),
		chromedp.WaitVisible(`table.grid tbody tr[data-key]`, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("Chrome / Edge を起動して WebUI を開けません: %v", err)
	}

	var navCount int
	if err := chromedp.Run(ctx, chromedp.Evaluate(`document.querySelectorAll('.sidebar-nav a[data-view]').length`, &navCount)); err != nil {
		t.Fatal(err)
	}
	if navCount != 6 {
		t.Fatalf("管理領域ナビ=%d、want 6", navCount)
	}
	// status/config の遅い応答が、後から開いた画面を上書き・unmount しないこと。
	if err := chromedp.Run(ctx,
		chromedp.Navigate(baseURL+"#/knowledge"),
		chromedp.WaitVisible(`.sidebar-nav a[data-view="knowledge"].active`, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("could not prepare status race: %v", err)
	}
	setDelayedAPI("/api/status")
	if err := chromedp.Run(ctx,
		chromedp.Evaluate(`location.hash = '#/tasks'`, nil),
		chromedp.Sleep(50*time.Millisecond),
		chromedp.Evaluate(`location.hash = '#/terminal'`, nil),
		chromedp.Poll(`(() => {
			const view = document.querySelector('#view');
			return view && view.querySelector('[data-terminal-guidance], .terminal-area') !== null;
		})()`, nil),
		chromedp.Sleep(350*time.Millisecond),
		chromedp.Poll(`(() => {
			const view = document.querySelector('#view');
			return view && view.querySelector('[data-terminal-guidance], .terminal-area') !== null;
		})()`, nil),
	); err != nil {
		t.Fatalf("delayed status cleared the terminal view: %v", err)
	}
	setDelayedAPI("")
	if err := chromedp.Run(ctx,
		chromedp.Evaluate(`location.hash = '#/knowledge'`, nil),
		chromedp.WaitVisible(`.sidebar-nav a[data-view="knowledge"].active`, chromedp.ByQuery),
		chromedp.Evaluate(`window.ConstellationCore.invalidateReferenceCache('/api/config')`, nil),
	); err != nil {
		t.Fatalf("could not prepare config race: %v", err)
	}
	setDelayedAPI("/api/config")
	if err := chromedp.Run(ctx,
		chromedp.Evaluate(`location.hash = '#/terminal'`, nil),
		chromedp.Sleep(50*time.Millisecond),
		chromedp.Evaluate(`location.hash = '#/tasks'`, nil),
		chromedp.WaitVisible(`table.grid tbody tr[data-key]`, chromedp.ByQuery),
		chromedp.Sleep(350*time.Millisecond),
		chromedp.WaitVisible(`table.grid tbody tr[data-key]`, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("delayed config cleared the tasks view: %v", err)
	}
	setDelayedAPI("")
	var navLabels []string
	if err := chromedp.Run(ctx, chromedp.Evaluate(
		`Array.from(document.querySelectorAll('.sidebar-nav a[data-view]')).map((item) => item.querySelector('.nav-label').textContent)`,
		&navLabels)); err != nil {
		t.Fatal(err)
	}
	expectedLabels := []string{"タスク管理", "知識管理", "エージェント管理", "リポジトリ管理", "ターミナル", "設定"}
	if len(navLabels) != len(expectedLabels) {
		t.Fatalf("ナビ表記=%v", navLabels)
	}
	for index := range expectedLabels {
		if navLabels[index] != expectedLabels[index] {
			t.Fatalf("ナビ表記/順序=%v、want %v", navLabels, expectedLabels)
		}
	}
	// 全 6 領域を 3 周高速巡回し、切替前の非同期描画が破棄済み DOM を更新するレースと
	// 読込中表示の取り残しを検出する。knowledge の一覧応答には fixture 側で短い遅延を入れ、
	// 次の領域へ切り替えた後に旧応答が到着するタイミングを毎周作る。
	for round := 1; round <= 3; round++ {
		for _, area := range []string{"tasks", "knowledge", "agents", "repos", "terminal", "settings"} {
			selector := `.sidebar-nav a[data-view="` + area + `"]`
			areaCtx, cancelArea := context.WithTimeout(ctx, 8*time.Second)
			err := chromedp.Run(areaCtx,
				chromedp.Navigate(baseURL+"#/"+area),
				chromedp.WaitVisible(selector+`.active`, chromedp.ByQuery),
			)
			cancelArea()
			if err != nil {
				t.Fatalf("%d 周目の %s 領域へ切り替えられません: %v", round, area, err)
			}
		}
		if err := chromedp.Run(ctx,
			chromedp.Poll(`(() => {
				const view = document.querySelector('#view');
				return view && view.childElementCount > 0 &&
					view.querySelector('.skeleton-state') === null;
			})()`, nil),
			chromedp.Sleep(100*time.Millisecond),
		); err != nil {
			t.Fatalf("%d 周目の高速巡回後にスケルトンが解消しません: %v", round, err)
		}
		var pageErrors []string
		if err := chromedp.Run(ctx, chromedp.Evaluate(
			`Array.from(document.querySelectorAll('#view .error'))
				.filter((node) => node.textContent.trim() !== '' && getComputedStyle(node).display !== 'none')
				.map((node) => node.textContent.trim())`,
			&pageErrors)); err != nil {
			t.Fatalf("%d 周目の高速巡回後のエラー表示を確認できません: %v", round, err)
		}
		if len(pageErrors) > 0 {
			t.Fatalf("%d 周目の高速巡回後にエラーが表示されました: %v", round, pageErrors)
		}
	}

	// repo 設定は S/A/B/C × human/operator/agent/verify の 4×4 で表示し、
	// 保存・再取得・再描画のすべてで v3(require/verify)を維持する。
	var ruleHeaders []string
	var ruleRows int
	if err := chromedp.Run(ctx,
		chromedp.Navigate(baseURL+"#/repos/demo/config"),
		chromedp.WaitVisible(`#repo-config-form table.rules`, chromedp.ByQuery),
		chromedp.Evaluate(
			`Array.from(document.querySelectorAll('#repo-config-form table.rules thead th')).
				map((cell) => cell.textContent.trim())`, &ruleHeaders),
		chromedp.Evaluate(
			`document.querySelectorAll('#repo-config-form table.rules tbody tr').length`, &ruleRows),
	); err != nil {
		t.Fatalf("repo 設定の 4×4 マトリクスを開けません: %v", err)
	}
	if strings.Join(ruleHeaders, ",") != ",human,operator,agent,verify" || ruleRows != 4 {
		t.Fatalf("submit_rules matrix headers=%v rows=%d", ruleHeaders, ruleRows)
	}
	if err := chromedp.Run(ctx,
		chromedp.Evaluate(`window.confirm = () => true;
			document.querySelector('[data-rule="C.human"]').checked = true;
			document.querySelector('[data-rule="C.verify"]').checked = false`, nil),
		chromedp.Click(`#repo-config-save`, chromedp.ByQuery),
		chromedp.Poll(`(() => {
			const human = document.querySelector('[data-rule="C.human"]');
			const verify = document.querySelector('[data-rule="C.verify"]');
			return human && verify && human.checked && !verify.checked;
		})()`, nil),
	); err != nil {
		t.Fatalf("repo 設定の 4×4 マトリクスを保存できません: %v", err)
	}
	var v3Saved bool
	if err := chromedp.Run(ctx,
		chromedp.Evaluate(`window.__repoConfigV3 = undefined;
			fetch('/api/repo-config?name=demo').
			then((response) => response.json()).
			then((result) => {
				window.__repoConfigV3 = Object.values(result.config.submit_rules).every((rule) =>
					Array.isArray(rule.require) && typeof rule.verify === 'boolean' &&
					!Object.prototype.hasOwnProperty.call(rule, 'final') &&
					!Object.prototype.hasOwnProperty.call(rule, 'checks'));
			})`, nil),
		chromedp.Poll(`window.__repoConfigV3 !== undefined`, nil),
		chromedp.Evaluate(`window.__repoConfigV3`, &v3Saved),
		chromedp.Navigate(baseURL+"#/repos/demo/config"),
		chromedp.Poll(`(() => {
			const human = document.querySelector('[data-rule="C.human"]');
			const verify = document.querySelector('[data-rule="C.verify"]');
			return human && verify && human.checked && !verify.checked;
		})()`, nil),
	); err != nil {
		t.Fatalf("repo 設定の保存後再表示に失敗しました: %v", err)
	}
	if !v3Saved {
		t.Fatalf("repo 設定 API が v3 require/verify 以外を返しました")
	}

	browserErrorsMu.Lock()
	recordedBrowserErrors := append([]string(nil), browserErrors...)
	browserErrorsMu.Unlock()
	if len(recordedBrowserErrors) > 0 {
		t.Fatalf("全 6 領域の巡回中に console エラーが発生しました: %v", recordedBrowserErrors)
	}
	for _, failure := range []struct {
		area string
		api  string
	}{
		{area: "tasks", api: "/api/status"},
		{area: "terminal", api: "/api/config"},
	} {
		if failure.api == "/api/config" {
			if err := chromedp.Run(ctx,
				chromedp.Evaluate(`window.ConstellationCore.invalidateReferenceCache('/api/config')`, nil),
			); err != nil {
				t.Fatalf("設定キャッシュを無効化できません: %v", err)
			}
		}
		setFailedAPI(failure.api)
		failureCtx, cancelFailure := context.WithTimeout(ctx, 8*time.Second)
		err := chromedp.Run(failureCtx,
			chromedp.Navigate(baseURL+"#/"+failure.area),
			chromedp.Poll(`(() => {
				const view = document.querySelector('#view');
				const error = view && view.querySelector('.error');
				return error && error.textContent.trim() !== '' &&
					view.querySelector('.skeleton-state') === null;
			})()`, nil),
		)
		cancelFailure()
		setFailedAPI("")
		if err != nil {
			t.Fatalf("%s 領域が fetch 失敗時にエラー表示へ遷移しません: %v", failure.area, err)
		}
	}
	if err := chromedp.Run(ctx,
		chromedp.Navigate(baseURL+"#/tasks"),
		chromedp.WaitVisible(`table.grid tbody tr[data-key]`, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("タスク管理へ戻れません: %v", err)
	}

	// タスクの 2 ビューと、kanban の統合ステージ列。
	var kanbanColumns int
	if err := chromedp.Run(ctx,
		chromedp.Click(`[data-task-tab="board"]`, chromedp.ByQuery),
		chromedp.WaitVisible(`[data-task-board]`, chromedp.ByQuery),
		chromedp.Evaluate(`document.querySelectorAll('[data-kanban-stage]').length`, &kanbanColumns),
		chromedp.Click(`[data-task-tab="backlog"]`, chromedp.ByQuery),
		chromedp.WaitVisible(`table.grid tbody tr[data-key]`, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("タスク 2 ビューを切り替えられません: %v", err)
	}
	if kanbanColumns != 6 {
		t.Fatalf("kanban columns=%d, want 6", kanbanColumns)
	}

	// backlog 表示中の他端末相当 POST は BoardView が未 mount でも保持され、
	// board 切替時の status 再同期で確認済みカードを表示しない。
	if err := chromedp.Run(ctx,
		chromedp.Evaluate(`window.__boardSeenWhileBacklog = false;
			fetch('/api/board/seen', {
				method: 'POST',
				headers: { 'Content-Type': 'application/json' },
				body: JSON.stringify({ id: 'T-000006' })
			}).then((response) => {
				if (!response.ok) throw new Error('board seen while backlog failed');
				return response.json();
			}).then(() => { window.__boardSeenWhileBacklog = true; })`, nil),
		chromedp.Poll(`window.__boardSeenWhileBacklog === true`, nil),
		chromedp.Click(`[data-task-tab="board"]`, chromedp.ByQuery),
		chromedp.WaitVisible(`[data-task-board]`, chromedp.ByQuery),
		chromedp.Poll(`document.querySelector('[data-task-card="T-000006"]') === null`, nil),
		chromedp.Click(`[data-task-tab="backlog"]`, chromedp.ByQuery),
		chromedp.WaitVisible(`table.grid tbody tr[data-key]`, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("backlog 中の他端末確認が board 切替後に反映されません: %v", err)
	}

	// 一覧の明示的な主操作を Enter で開き、詳細ペインのタブを矢印キーだけで切り替える。
	if err := chromedp.Run(ctx,
		chromedp.WaitVisible(`tbody tr[data-key] [data-row-select]`, chromedp.ByQuery),
		chromedp.Focus(`tbody tr[data-key] [data-row-select]`, chromedp.ByQuery),
		chromedp.KeyEvent(kb.Enter),
		chromedp.WaitVisible(`.task-master.open .task-detail`, chromedp.ByQuery),
		chromedp.WaitVisible(`.task-detail [role="tablist"] [role="tab"]`, chromedp.ByQuery),
		chromedp.Focus(`.task-detail [role="tablist"] [role="tab"][tabindex="0"]`, chromedp.ByQuery),
		chromedp.KeyEvent(kb.ArrowRight),
		chromedp.Poll(`document.querySelectorAll('.task-detail [role="tab"][aria-selected="true"]').length === 1`, nil),
	); err != nil {
		t.Fatalf("一覧選択 / 詳細タブのキーボード操作に失敗しました: %v", err)
	}

	// 一覧は内部スクロールし、詳細ペインは sticky のまま位置を変えない。
	var stickyBefore, stickyAfter float64
	var listScrollable, backlogSingleFilter bool
	if err := chromedp.Run(ctx,
		chromedp.Navigate(baseURL+"#/tasks/T-000001"),
		chromedp.WaitVisible(`.task-master.open .task-detail`, chromedp.ByQuery),
		chromedp.WaitVisible(`[data-filter="stage"]`, chromedp.ByQuery),
		chromedp.Evaluate(`document.querySelector('.task-detail').getBoundingClientRect().top`, &stickyBefore),
		chromedp.Evaluate(`document.querySelector('.backlog-view').scrollHeight >
			document.querySelector('.backlog-view').clientHeight`, &listScrollable),
		chromedp.Evaluate(`document.querySelector('[data-filter="stage"]').tagName === 'SELECT' &&
			!document.querySelector('[data-filter="stage"]').multiple`, &backlogSingleFilter),
		chromedp.Evaluate(`document.querySelector('.backlog-view').scrollTop =
			document.querySelector('.backlog-view').scrollHeight`, nil),
		chromedp.Sleep(50*time.Millisecond),
		chromedp.Evaluate(`document.querySelector('.task-detail').getBoundingClientRect().top`, &stickyAfter),
	); err != nil {
		t.Fatalf("詳細 sticky / 単一ステージフィルタを確認できません: %v", err)
	}
	if !listScrollable || !backlogSingleFilter || stickyBefore != stickyAfter {
		t.Fatalf("詳細 sticky / stage filter: before=%f after=%f scrollable=%v single=%v",
			stickyBefore, stickyAfter, listScrollable, backlogSingleFilter)
	}

	// 汎用マスター・ディテールでも、一覧を最後まで送ったとき詳細の上端が main の可視域に残る。
	type genericDetailPosition struct {
		Top              float64 `json:"top"`
		MainTop          float64 `json:"mainTop"`
		MainBottom       float64 `json:"mainBottom"`
		Scrollable       bool    `json:"scrollable"`
		PaneScrollable   bool    `json:"paneScrollable"`
		PaneScrollTop    float64 `json:"paneScrollTop"`
		MainScrollBefore float64 `json:"mainScrollBefore"`
		MainScrollAfter  float64 `json:"mainScrollAfter"`
	}
	var knowledgeDetail, agentDetail genericDetailPosition
	if err := chromedp.Run(ctx,
		chromedp.Navigate(baseURL+"#/knowledge/entry/browser-scroll-22"),
		chromedp.WaitVisible(`.md-detail .detail-head`, chromedp.ByQuery),
		chromedp.Evaluate(`(() => {
			const main = document.querySelector('main');
			main.scrollTop = main.scrollHeight;
		})()`, nil),
		chromedp.Sleep(50*time.Millisecond),
		chromedp.Evaluate(`(() => {
			const mainElement = document.querySelector('main');
			const detailElement = document.querySelector('.md-detail');
			const pane = detailElement.querySelector('.pane-body');
			const main = mainElement.getBoundingClientRect();
			const detail = detailElement.getBoundingClientRect();
			const mainScrollBefore = mainElement.scrollTop;
			pane.scrollTop = pane.scrollHeight;
			return {top: detail.top, mainTop: main.top, mainBottom: main.bottom,
				scrollable: mainElement.scrollHeight > mainElement.clientHeight,
				paneScrollable: pane.scrollHeight > pane.clientHeight,
				paneScrollTop: pane.scrollTop,
				mainScrollBefore,
				mainScrollAfter: mainElement.scrollTop};
		})()`, &knowledgeDetail),
		chromedp.Navigate(baseURL+"#/agents/profiles/browser-scroll-22"),
		chromedp.WaitVisible(`#profile-form`, chromedp.ByQuery),
		chromedp.Evaluate(`(() => {
			const main = document.querySelector('main');
			main.scrollTop = main.scrollHeight;
		})()`, nil),
		chromedp.Sleep(50*time.Millisecond),
		chromedp.Evaluate(`(() => {
			const mainElement = document.querySelector('main');
			const detailElement = document.querySelector('.md-detail');
			const pane = detailElement.querySelector('.pane-body');
			const main = mainElement.getBoundingClientRect();
			const detail = detailElement.getBoundingClientRect();
			const mainScrollBefore = mainElement.scrollTop;
			pane.scrollTop = pane.scrollHeight;
			return {top: detail.top, mainTop: main.top, mainBottom: main.bottom,
				scrollable: mainElement.scrollHeight > mainElement.clientHeight,
				paneScrollable: pane.scrollHeight > pane.clientHeight,
				paneScrollTop: pane.scrollTop,
				mainScrollBefore,
				mainScrollAfter: mainElement.scrollTop};
		})()`, &agentDetail),
	); err != nil {
		t.Fatalf("知識管理 / エージェント管理の詳細 sticky を確認できません: %v", err)
	}
	for _, position := range []genericDetailPosition{knowledgeDetail, agentDetail} {
		if !position.Scrollable || !position.PaneScrollable || position.PaneScrollTop <= 0 || position.MainScrollBefore != position.MainScrollAfter || position.Top < position.MainTop || position.Top >= position.MainBottom {
			t.Fatalf("汎用詳細の上端が可視域に残りません: %+v", position)
		}
	}

	// SSE change で画面全体を再描画しても、選択中の task が変わらなければ詳細 API は再取得しない。
	var requestCallsAfterChange float64
	if err := chromedp.Run(ctx,
		chromedp.Navigate(baseURL+"#/tasks/T-000001"),
		chromedp.WaitVisible(`.task-detail .detail-head`, chromedp.ByQuery),
		chromedp.Evaluate(`(() => {
			const fetchOriginal = window.fetch;
			window.__sseStatusCalls = 0;
			window.__sseRequestCalls = 0;
			window.fetch = function (input, init) {
				const inputURL = typeof input === 'string' ? input : input.url;
				const path = new URL(inputURL, location.origin).pathname;
				if (path === '/api/status') window.__sseStatusCalls += 1;
				if (path === '/api/request') window.__sseRequestCalls += 1;
				return fetchOriginal.call(this, input, init);
			};
		})()`, nil),
	); err != nil {
		t.Fatalf("SSE change の API 監視を準備できません: %v", err)
	}
	broadcastChange()
	if err := chromedp.Run(ctx,
		chromedp.Poll(`window.__sseStatusCalls > 0`, nil),
		chromedp.Sleep(100*time.Millisecond),
		chromedp.Evaluate(`window.__sseRequestCalls`, &requestCallsAfterChange),
	); err != nil {
		t.Fatalf("SSE change 後の再描画を確認できません: %v", err)
	}
	if requestCallsAfterChange != 0 {
		t.Fatalf("選択不変の SSE change で /api/request を再取得しました: %v 回", requestCallsAfterChange)
	}

	// 別タブや CLI と同じ API 経路で本文だけを更新した場合も、SSE 後に詳細を再取得する。
	var requestCallsAfterBodyEdit float64
	if err := chromedp.Run(ctx,
		chromedp.Evaluate(`(() => {
			window.__sseRequestCalls = 0;
			window.__externalBodyEdited = false;
			fetch('/api/request/edit', {
				method: 'POST',
				headers: { 'Content-Type': 'application/json' },
				body: JSON.stringify({ id: 'T-000001', body: '## external cache revision\nbody-revision' })
			}).then((response) => {
				if (!response.ok) throw new Error('external request edit fixture failed');
				return response.json();
			}).then(() => { window.__externalBodyEdited = true; });
		})()`, nil),
		chromedp.Poll(`window.__externalBodyEdited === true`, nil),
	); err != nil {
		t.Fatalf("external request edit fixture failed: %v", err)
	}
	broadcastChange()
	if err := chromedp.Run(ctx,
		chromedp.Poll(`window.__sseRequestCalls > 0`, nil),
		chromedp.Click(`.task-detail [data-tab="contract"]`, chromedp.ByQuery),
		chromedp.Poll(`document.querySelector('#contract-form textarea').value.includes('body-revision')`, nil),
		chromedp.Evaluate(`window.__sseRequestCalls`, &requestCallsAfterBodyEdit),
	); err != nil {
		t.Fatalf("external request edit was not reflected after SSE change: %v", err)
	}
	if requestCallsAfterBodyEdit == 0 {
		t.Fatal("external request body edit did not re-fetch /api/request after SSE change")
	}

	// Change の review 記録だけが増えた場合も、詳細の世代が進んで最新の evidence を取り直す。
	var requestCallsAfterReview float64
	if err := chromedp.Run(ctx,
		chromedp.Navigate(baseURL+"#/tasks/T-000002"),
		chromedp.WaitVisible(`.task-detail .detail-head`, chromedp.ByQuery),
		chromedp.Click(`.task-detail [data-tab="changes"]`, chromedp.ByQuery),
		chromedp.WaitVisible(`.task-detail .change-detail`, chromedp.ByQuery),
		chromedp.Evaluate(fmt.Sprintf(`(() => {
			window.__sseRequestCalls = 0;
			window.__reviewAdded = false;
			fetch('/api/review', {
				method: 'POST',
				headers: { 'Content-Type': 'application/json' },
				body: JSON.stringify({ ref: %s, verdict: 'pass', by: 'review-cache', kind: 'human' })
			}).then((response) => {
				if (!response.ok) throw new Error('review fixture failed');
				return response.json();
			}).then(() => { window.__reviewAdded = true; });
		})()`, strconv.Quote(reviewChange)), nil),
		chromedp.Poll(`window.__reviewAdded === true`, nil),
	); err != nil {
		t.Fatalf("Change review を fixture に記録できません: %v", err)
	}
	broadcastChange()
	if err := chromedp.Run(ctx,
		chromedp.Poll(`window.__sseRequestCalls > 0`, nil),
		chromedp.Poll(`document.querySelector('.task-detail')?.textContent.includes('review-cache') === true`, nil),
		chromedp.Evaluate(`window.__sseRequestCalls`, &requestCallsAfterReview),
	); err != nil {
		t.Fatalf("Change review 後の詳細再取得を確認できません: %v", err)
	}
	if requestCallsAfterReview == 0 {
		t.Fatal("review 記録の追加で /api/request が再取得されませんでした")
	}
	if err := chromedp.Run(ctx,
		chromedp.Navigate(baseURL+"#/tasks/T-000001"),
		chromedp.WaitVisible(`.task-detail .detail-head`, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("依存関係タブ用の task を再表示できません: %v", err)
	}

	// 全体グラフの代わりに、詳細内の依存関係タブで参照と小規模ツリーを表示する。
	if err := chromedp.Run(ctx,
		chromedp.Click(`.task-detail [data-tab="dependencies"]`, chromedp.ByQuery),
		chromedp.WaitVisible(`.task-detail .dependency-tree`, chromedp.ByQuery),
		chromedp.WaitVisible(`.task-detail [data-dependency-ref="T-000002"]`, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("詳細の依存関係タブを表示できません: %v", err)
	}

	// ボードは一覧ペイン内だけで横スクロールし、右端列が詳細ペインの下へ潜らない。
	var boardLayout struct {
		BoardRight   float64 `json:"boardRight"`
		DetailLeft   float64 `json:"detailLeft"`
		ClientWidth  float64 `json:"clientWidth"`
		ScrollWidth  float64 `json:"scrollWidth"`
		SingleFilter bool    `json:"singleFilter"`
	}
	if err := chromedp.Run(ctx,
		chromedp.Click(`[data-task-tab="board"]`, chromedp.ByQuery),
		chromedp.WaitVisible(`[data-task-board]`, chromedp.ByQuery),
		chromedp.WaitVisible(`[data-board-seen="T-000003"]`, chromedp.ByQuery),
		chromedp.Evaluate(`(() => {
			const board = document.querySelector('[data-task-board]');
			const detail = document.querySelector('.task-detail');
			const filter = document.querySelector('[data-board-stage-filter]');
			return {
				boardRight: board.getBoundingClientRect().right,
				detailLeft: detail.getBoundingClientRect().left,
				clientWidth: board.clientWidth,
				scrollWidth: board.scrollWidth,
				singleFilter: filter.tagName === 'SELECT' && !filter.multiple
			};
		})()`, &boardLayout),
	); err != nil {
		t.Fatalf("ボードの領域内スクロールを確認できません: %v", err)
	}
	if boardLayout.BoardRight > boardLayout.DetailLeft ||
		boardLayout.ScrollWidth <= boardLayout.ClientWidth || !boardLayout.SingleFilter {
		t.Fatalf("ボードが詳細に隠れるか stage filter が単一ではありません: %+v", boardLayout)
	}

	// 確認は遅い POST の完了を待たずに消え、スケルトンを出さず横スクロール位置も保つ。
	setDelayedAPI("/api/board/seen")
	var optimisticBoard struct {
		CardGone    bool    `json:"cardGone"`
		HasSkeleton bool    `json:"hasSkeleton"`
		ScrollLeft  float64 `json:"scrollLeft"`
	}
	if err := chromedp.Run(ctx,
		chromedp.Evaluate(`(() => {
			const board = document.querySelector('[data-task-board]');
			board.scrollLeft = board.scrollWidth - board.clientWidth;
			board.dispatchEvent(new Event('scroll'));
			document.querySelector('[data-board-seen="T-000003"]').click();
		})()`, nil),
		chromedp.Sleep(50*time.Millisecond),
		chromedp.Evaluate(`(() => {
			const board = document.querySelector('[data-task-board]');
			return {
				cardGone: document.querySelector('[data-task-card="T-000003"]') === null,
				hasSkeleton: document.querySelector('#view .skeleton-state') !== null,
				scrollLeft: board.scrollLeft
			};
		})()`, &optimisticBoard),
		chromedp.Poll(`document.querySelector('[data-task-card="T-000003"]') === null`, nil),
		chromedp.Sleep(300*time.Millisecond),
		chromedp.Navigate(baseURL+"#/tasks/T-000001"),
		chromedp.WaitVisible(`[data-task-tab="board"]`, chromedp.ByQuery),
		chromedp.Click(`[data-task-tab="board"]`, chromedp.ByQuery),
		chromedp.WaitVisible(`[data-task-board]`, chromedp.ByQuery),
		chromedp.Poll(`document.querySelector('[data-task-card="T-000003"]') === null`, nil),
		chromedp.Click(`[data-task-tab="backlog"]`, chromedp.ByQuery),
		chromedp.WaitVisible(`input[data-search]`, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("完了カードの楽観的な確認非表示を同期できません: %v", err)
	}
	setDelayedAPI("")
	if !optimisticBoard.CardGone || optimisticBoard.HasSkeleton || optimisticBoard.ScrollLeft <= 0 {
		t.Fatalf("確認の楽観的更新 / 位置保持: %+v", optimisticBoard)
	}

	// 別端末の確認イベントが失敗中の POST より先に届いた場合、確定済みカードを戻さない。
	setDelayedAPI("/api/board/seen")
	setFailedAPI("/api/board/seen")
	if err := chromedp.Run(ctx,
		chromedp.Click(`[data-task-tab="board"]`, chromedp.ByQuery),
		chromedp.WaitVisible(`[data-board-seen="T-000004"]`, chromedp.ByQuery),
		chromedp.Sleep(50*time.Millisecond),
		chromedp.Evaluate(`(() => {
			document.querySelector('[data-board-seen="T-000004"]').click();
			window.dispatchEvent(new CustomEvent('constellation:board-seen', {
				detail: { id: 'T-000004', seen: ['T-000003', 'T-000004'] }
			}));
		})()`, nil),
		chromedp.Sleep(350*time.Millisecond),
		chromedp.Poll(`document.querySelector('[data-task-card="T-000004"]') === null`, nil),
	); err != nil {
		t.Fatalf("別端末で確定した確認を失敗 POST がロールバックしました: %v", err)
	}
	setFailedAPI("")
	setDelayedAPI("")
	if err := chromedp.Run(ctx,
		chromedp.Evaluate(`window.__boardSeenFixtureSynced = false;
		fetch('/api/board/seen', {
			method: 'POST',
			headers: { 'Content-Type': 'application/json' },
			body: JSON.stringify({ id: 'T-000004' })
		}).then((response) => {
			if (!response.ok) throw new Error('board seen fixture sync failed');
			return response.json();
		}).then(() => { window.__boardSeenFixtureSynced = true; })`, nil),
		chromedp.Poll(`window.__boardSeenFixtureSynced === true`, nil),
	); err != nil {
		t.Fatalf("別端末相当の確認を fixture に同期できません: %v", err)
	}

	// 完了列ヘッダの一括確認は、ページに依らず完了カードをすべて消す。
	if err := chromedp.Run(ctx,
		chromedp.Click(`[data-task-tab="board"]`, chromedp.ByQuery),
		chromedp.WaitVisible(`[data-board-seen-all]`, chromedp.ByQuery),
		chromedp.Evaluate(`document.querySelector('[data-board-seen-all]').click()`, nil),
		chromedp.Poll(`document.querySelector('[data-task-card="T-000004"]') === null &&
			document.querySelector('[data-task-card="T-000005"]') === null`, nil),
		chromedp.Click(`[data-task-tab="backlog"]`, chromedp.ByQuery),
		chromedp.WaitVisible(`input[data-search]`, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("完了カードの一括確認ができません: %v", err)
	}

	// 検索フィルタとソートを操作する。ソートは native button の Enter を使う。
	if err := chromedp.Run(ctx,
		chromedp.Navigate(baseURL+"#/tasks"),
		chromedp.WaitVisible(`input[data-search]`, chromedp.ByQuery),
		chromedp.SendKeys(`input[data-search]`, "ブラウザ対象 A", chromedp.ByQuery),
		chromedp.Poll(`document.querySelectorAll('tbody tr[data-key]').length === 1`, nil),
	); err != nil {
		t.Fatalf("一覧フィルタに失敗しました: %v", err)
	}
	var beforeSort, afterSort string
	if err := chromedp.Run(ctx,
		chromedp.AttributeValue(`th[data-sort="id"]`, "aria-sort", &beforeSort, nil, chromedp.ByQuery),
		chromedp.Focus(`[data-sort-button="id"]`, chromedp.ByQuery),
		chromedp.KeyEvent(kb.Enter),
		chromedp.AttributeValue(`th[data-sort="id"]`, "aria-sort", &afterSort, nil, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("ソートのキーボード操作に失敗しました: %v", err)
	}
	if beforeSort == afterSort || (afterSort != "ascending" && afterSort != "descending") {
		t.Fatalf("aria-sort が切り替わりません: before=%q after=%q", beforeSort, afterSort)
	}

	// モーダルは Enter で開き、内部へフォーカスし、Escape 後に起点へ戻る。
	var modalOpen, modalFocused, openerRestored bool
	if err := chromedp.Run(ctx,
		chromedp.Focus(`#task-new`, chromedp.ByQuery),
		chromedp.KeyEvent(kb.Enter),
		chromedp.Poll(`document.querySelector('#modal').open === true`, nil),
		chromedp.Evaluate(`document.querySelector('#modal').contains(document.activeElement)`, &modalFocused),
	); err != nil {
		t.Fatalf("モーダルを Enter で開けません: %v", err)
	}
	modalOpen = true
	if err := chromedp.Run(ctx,
		chromedp.KeyEvent(kb.Escape),
		chromedp.Poll(`document.querySelector('#modal').open === false`, nil),
		chromedp.Evaluate(`document.activeElement && document.activeElement.id === 'task-new'`, &openerRestored),
	); err != nil {
		t.Fatalf("モーダルを Escape で閉じられません: %v", err)
	}
	if !modalOpen || !modalFocused || !openerRestored {
		t.Fatalf("モーダルのフォーカス契約: open=%v inside=%v restored=%v",
			modalOpen, modalFocused, openerRestored)
	}

	// Tab がフォーカスを前へ進めることを実イベントで確認する。
	var tabAdvanced bool
	if err := chromedp.Run(ctx,
		chromedp.Evaluate(`document.body.tabIndex = -1; document.body.focus()`, nil),
		chromedp.KeyEvent(kb.Tab),
		chromedp.Evaluate(`document.activeElement !== document.body`, &tabAdvanced),
	); err != nil {
		t.Fatalf("Tab 操作に失敗しました: %v", err)
	}
	if !tabAdvanced {
		t.Fatal("Tab でフォーカスが進みません")
	}

	// details の展開内容は overlay になり、後続の節の位置を変えない。
	var layout struct {
		Before float64 `json:"before"`
		After  float64 `json:"after"`
	}
	if err := chromedp.Run(ctx,
		chromedp.Navigate(baseURL+"#/tasks/T-000001"),
		chromedp.WaitVisible(`.task-detail [data-tab="overview"]`, chromedp.ByQuery),
		chromedp.Click(`.task-detail [data-tab="overview"]`, chromedp.ByQuery),
		chromedp.WaitVisible(`.task-detail details.cli > summary`, chromedp.ByQuery),
		chromedp.Evaluate(`new Promise((resolve) => {
			const detail = document.querySelector('.task-detail details.cli');
			const section = detail.closest('.pane-section');
			const marker = section.nextElementSibling;
			const before = marker.getBoundingClientRect().top;
			detail.querySelector('summary').click();
			requestAnimationFrame(() => resolve({before, after: marker.getBoundingClientRect().top}));
		})`, &layout),
	); err != nil {
		t.Fatalf("展開時のレイアウト安定を確認できません: %v", err)
	}
	if layout.Before != layout.After {
		t.Fatalf("展開で後続要素が移動しました: before=%f after=%f", layout.Before, layout.After)
	}

	// タブ候補と同名のエントリも entry 名前空間から本文を開ける。
	var candidateEntryBody string
	if err := chromedp.Run(ctx,
		chromedp.Navigate(baseURL+"#/knowledge/entry/candidates"),
		chromedp.WaitVisible(`.detail-head h2`, chromedp.ByQuery),
		chromedp.WaitVisible(`#knowledge-detail-tabs .plain`, chromedp.ByQuery),
		chromedp.Text(`#knowledge-detail-tabs .plain`, &candidateEntryBody, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("candidates エントリを entry URL から開けません: %v", err)
	}
	if !strings.Contains(candidateEntryBody, "回帰テスト用の本文") {
		t.Fatalf("candidates エントリの本文=%q、want 回帰テスト用の本文", candidateEntryBody)
	}

	// 旧 URL はエントリとして解釈せず、明示エラーにする。
	var oldRouteError string
	if err := chromedp.Run(ctx,
		chromedp.Navigate(baseURL+"#/knowledge/candidates"),
		chromedp.WaitVisible(`#view > .error`, chromedp.ByQuery),
		chromedp.Text(`#view > .error`, &oldRouteError, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("旧 knowledge URL の拒否状態を確認できません: %v", err)
	}
	if !strings.Contains(oldRouteError, "knowledge URL が不正です") {
		t.Fatalf("旧 knowledge URL のエラーが不明確です: %q", oldRouteError)
	}

	// タグ候補を文字入力で絞り込み、矢印 + Enter で選択済みチップへ追加する。
	if err := chromedp.Run(ctx,
		chromedp.Navigate(baseURL+"#/knowledge"),
		chromedp.WaitVisible(`[role="combobox"][data-tag-input]`, chromedp.ByQuery),
		chromedp.Focus(`[role="combobox"][data-tag-input]`, chromedp.ByQuery),
		chromedp.SendKeys(`[role="combobox"][data-tag-input]`, "go", chromedp.ByQuery),
		chromedp.KeyEvent(kb.ArrowDown),
		chromedp.KeyEvent(kb.Enter),
		chromedp.WaitVisible(`.selected-tag`, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("タグコンボボックスのキーボード操作に失敗しました: %v", err)
	}

	// 375px では同じ 6 項目をハンバーガーで開閉する。
	var drawerOpen, drawerClosed, drawerHitTarget bool
	if err := chromedp.Run(ctx,
		emulation.SetDeviceMetricsOverride(375, 900, 1, true),
		chromedp.Navigate(baseURL+"#/tasks"),
		chromedp.WaitVisible(`.drawer-toggle`, chromedp.ByQuery),
		chromedp.WaitVisible(`[data-task-tab="backlog"]`, chromedp.ByQuery),
		chromedp.Poll(`document.querySelector('.sidebar').getBoundingClientRect().right <= 0`, nil),
		chromedp.Evaluate(`(() => {
			const button = document.querySelector('.drawer-toggle');
			const rect = button.getBoundingClientRect();
			const hit = document.elementFromPoint(rect.left + rect.width / 2, rect.top + rect.height / 2);
			return hit === button || (hit && hit.closest('.drawer-toggle') === button);
		})()`, &drawerHitTarget),
		chromedp.Click(`.drawer-toggle`, chromedp.ByQuery),
		chromedp.Poll(`document.querySelector('.drawer-toggle').getAttribute('aria-expanded') === 'true' &&
			document.querySelector('.sidebar').classList.contains('open')`, nil),
		chromedp.Evaluate(`document.querySelector('.sidebar').classList.contains('open')`, &drawerOpen),
	); err != nil {
		t.Fatalf("375px ドロワーを開けません: %v", err)
	}
	if err := chromedp.Run(ctx,
		chromedp.MouseClickXY(370, 450),
		chromedp.Poll(`document.querySelector('.drawer-toggle').getAttribute('aria-expanded') === 'false' &&
			!document.querySelector('.sidebar').classList.contains('open')`, nil),
		chromedp.Evaluate(`!document.querySelector('.sidebar').classList.contains('open')`, &drawerClosed),
	); err != nil {
		t.Fatalf("375px ドロワーを閉じられません: %v", err)
	}
	if !drawerHitTarget || !drawerOpen || !drawerClosed {
		t.Fatalf("375px ドロワー: hit=%v open=%v closed=%v", drawerHitTarget, drawerOpen, drawerClosed)
	}

	for _, width := range []int64{375, 768, 1280} {
		width := width
		t.Run("viewport-"+strconv.FormatInt(width, 10), func(t *testing.T) {
			var metrics struct {
				ClientWidth int64  `json:"clientWidth"`
				ScrollWidth int64  `json:"scrollWidth"`
				NavCount    int64  `json:"navCount"`
				Toggle      string `json:"toggle"`
			}
			if err := chromedp.Run(ctx,
				emulation.SetDeviceMetricsOverride(width, 900, 1, width <= 768),
				chromedp.Navigate(baseURL+"#/tasks"),
				chromedp.WaitReady(`.sidebar-nav`, chromedp.ByQuery),
				chromedp.Evaluate(`({
					clientWidth: document.documentElement.clientWidth,
					scrollWidth: document.documentElement.scrollWidth,
					navCount: document.querySelectorAll('.sidebar-nav a[data-view]').length,
					toggle: getComputedStyle(document.querySelector('.drawer-toggle')).display
				})`, &metrics),
			); err != nil {
				t.Fatalf("%dpx の表示確認に失敗しました: %v", width, err)
			}
			if metrics.NavCount != 6 {
				t.Fatalf("%dpx のナビ=%d、want 6", width, metrics.NavCount)
			}
			if width == 375 && metrics.ScrollWidth > metrics.ClientWidth {
				t.Fatalf("375px でページ横スクロールがあります: client=%d scroll=%d",
					metrics.ClientWidth, metrics.ScrollWidth)
			}
			if width <= 768 && metrics.Toggle == "none" {
				t.Fatalf("%dpx でドロワー操作が表示されていません", width)
			}
			if width == 1280 && metrics.Toggle != "none" {
				t.Fatal("1280px でドロワー操作が表示されています")
			}
		})
	}
	browserErrorsMu.Lock()
	recordedBrowserErrors = append([]string(nil), browserErrors...)
	browserErrorsMu.Unlock()
	if len(recordedBrowserErrors) > 0 {
		t.Fatalf("回帰操作中に console エラーが発生しました: %v", recordedBrowserErrors)
	}
}
