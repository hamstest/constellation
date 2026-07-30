package runner

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"constellation/internal/testutil"
)

// TS 版 packages/runner/src/runner.e2e.test.ts の全ケースを移植したもの(store 無しモード・command アダプタ)。
// TS 版が beforeAll で tsc していた自己完結性の Go 版として、TestMain で runner 本体と
// 「モデル CLI」役のヘルパをビルドし、すべて実プロセス起動で検証する。

var (
	runnerBinary   string
	helperBinary   string
	knowTestBinary string
)

func TestMain(m *testing.M) {
	flag.Parse()
	if testing.Short() {
		os.Exit(m.Run())
	}
	moduleRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		fmt.Fprintf(os.Stderr, "モジュールルートを解決できません: %v\n", err)
		os.Exit(1)
	}
	builds := []struct {
		target *string
		name   string
		path   string
	}{
		{&runnerBinary, "runner", "constellation/cmd/runner"},
		{&helperBinary, "runner-helper", "./internal/runner/testdata/helper"},
		{&knowTestBinary, "know", "constellation/cmd/know"},
	}
	for _, build := range builds {
		binary, err := testutil.BuildBinary(moduleRoot, build.name, build.path)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		*build.target = binary
	}
	os.Exit(m.Run())
}

func exeSuffix() string {
	if runtime.GOOS == "windows" {
		return ".exe"
	}
	return ""
}

type testEnv struct {
	home      string
	workspace string
	// path は CLI へ渡す PATH。空なら親プロセスのものを使う。
	path string
	// cwd は CLI プロセスの作業ディレクトリ。空ならテストプロセスのものを使う
	// (--workspace 未指定=cwd 実行の検証用)。
	cwd string
}

func setup(t *testing.T) *testEnv {
	t.Helper()
	if testing.Short() {
		t.Skip("short mode: process E2E")
	}
	home := t.TempDir()
	env := &testEnv{home: home, workspace: filepath.Join(home, "workspace")}
	for _, dir := range []string{filepath.Join(home, "profiles"), env.workspace} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("ディレクトリを作れません: %v", err)
		}
	}
	// TempDir の削除より先に走らせる(生きたプロセスがファイルを掴んでいると削除できない)。
	t.Cleanup(func() {
		runs, err := listRuns(home)
		if err != nil {
			return
		}
		for _, run := range runs {
			pid, err := readPid(home, run.RunID)
			if err != nil || pid == 0 || !isAlive(pid) {
				continue
			}
			_ = killTree(run.RunID, pid)
			waitForDeath(pid, 10*time.Second)
		}
	})
	return env
}

// runCLI はビルド済み runner を実プロセスとして起動する。
func runCLI(t *testing.T, env *testEnv, args ...string) (int, string, string) {
	t.Helper()
	command := exec.Command(runnerBinary, append([]string{"--home", env.home}, args...)...)
	if env.cwd != "" {
		command.Dir = env.cwd
	}
	var stdout, stderr bytes.Buffer
	command.Stdout = &stdout
	command.Stderr = &stderr
	if env.path != "" {
		environment := []string{}
		for _, entry := range os.Environ() {
			if !strings.HasPrefix(strings.ToUpper(entry), "PATH=") {
				environment = append(environment, entry)
			}
		}
		command.Env = append(environment, "PATH="+env.path)
	}
	err := command.Run()
	code := 0
	if err != nil {
		exitError, ok := err.(*exec.ExitError)
		if !ok {
			t.Fatalf("runner を起動できません: %v", err)
		}
		code = exitError.ExitCode()
	}
	return code, stdout.String(), stderr.String()
}

func writeProfile(t *testing.T, env *testEnv, name string, profile map[string]any) {
	t.Helper()
	if err := writeJSON(filepath.Join(env.home, "profiles", name+".json"), profile); err != nil {
		t.Fatalf("プロファイルを書けません: %v", err)
	}
}

func commandProfile(t *testing.T, env *testEnv, name string, command ...string) {
	t.Helper()
	writeProfile(t, env, name, map[string]any{
		"adapter":       "command",
		"command":       command,
		"env_allowlist": []string{},
		"mcp_servers":   map[string]any{},
		"knowledge":     nil,
	})
}

func writeContract(t *testing.T, env *testEnv, body string) string {
	t.Helper()
	path := filepath.Join(env.home, "contract.md")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("契約ファイルを書けません: %v", err)
	}
	return path
}

func startCLI(t *testing.T, env *testEnv, args ...string) (string, string) {
	t.Helper()
	code, stdout, stderr := runCLI(t, env, args...)
	if code != 0 {
		t.Fatalf("start が失敗しました(exit %d): %s", code, stderr)
	}
	return strings.TrimSpace(stdout), stderr
}

func readFileText(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ファイルを読めません(%s): %v", path, err)
	}
	return string(raw)
}

func mustSection(t *testing.T, record *SectionsRecord, name string) string {
	t.Helper()
	if record == nil {
		t.Fatalf("sections.json がありません")
	}
	body, ok := record.Sections.Get(name)
	if !ok {
		t.Fatalf("セクション %s がありません", name)
	}
	return body
}

func mustWait(t *testing.T, env *testEnv, runID string, timeout time.Duration) RunStatus {
	t.Helper()
	status, err := waitForRun(env.home, runID, timeout)
	if err != nil {
		t.Fatalf("run の完了を待てません: %v", err)
	}
	return status
}

// waitUntil は条件が真になるまで待つ。
func waitUntil(timeout time.Duration, condition func() bool) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if condition() {
			return true
		}
		time.Sleep(50 * time.Millisecond)
	}
	return condition()
}

// 1. start は即返り、親 CLI 終了後も detach された _exec が走り切って succeeded・sections 抽出
func TestStartDetachesAndExtractsSections(t *testing.T) {
	env := setup(t)
	commandProfile(t, env, "report", helperBinary, "report", "{run_dir}")
	input := writeContract(t, env, "テスト契約: 何かをする")

	started := time.Now()
	runID, _ := startCLI(t, env, "start", "--profile", "report", "--input", input,
		"--workspace", env.workspace, "--task", "T-000001")
	elapsed := time.Since(started)
	// start は起動を待たずに返る(ヘルパは 4 秒眠っている)。
	if elapsed >= 3*time.Second {
		t.Fatalf("start が即返っていません: %v", elapsed)
	}
	status, err := readStatus(env.home, runID)
	if err != nil {
		t.Fatalf("status を読めません: %v", err)
	}
	if status.Status != StatusRunning {
		t.Fatalf("起動直後は running のはず: %s", status.Status)
	}

	// 親 CLI プロセスは既に終了しているが、detach された _exec は走り続ける。
	done := mustWait(t, env, runID, 60*time.Second)
	if done.Status != StatusSucceeded {
		t.Fatalf("status: %s (note=%v)", done.Status, done.Note)
	}
	if done.Exit == nil || *done.Exit != 0 {
		t.Fatalf("exit: %v", done.Exit)
	}
	if done.Blocked != nil {
		t.Fatalf("blocked ではないはず: %v", done.Blocked)
	}

	manifest, err := readManifest(env.home, runID)
	if err != nil {
		t.Fatalf("manifest を読めません: %v", err)
	}
	if manifest.Task == nil || *manifest.Task != "T-000001" {
		t.Fatalf("task: %v", manifest.Task)
	}
	if manifest.Adapter != AdapterCommand {
		t.Fatalf("adapter: %s", manifest.Adapter)
	}
	if manifest.Argv[0] != helperBinary {
		t.Fatalf("argv[0]: %s", manifest.Argv[0])
	}
	if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(manifest.ContractSHA256) {
		t.Fatalf("contract_sha256: %s", manifest.ContractSHA256)
	}
	if manifest.Knowledge != nil {
		t.Fatalf("knowledge は null のはず: %v", manifest.Knowledge)
	}

	composed := readFileText(t, inputPath(env.home, runID))
	for _, fragment := range []string{"テスト契約: 何かをする", "# 出力契約"} {
		if !strings.Contains(composed, fragment) {
			t.Fatalf("input.md に %q が無い", fragment)
		}
	}
	// I-0020: 単発の非対話実行であることを告げる固定文が必ず先頭に来る。
	if !strings.HasPrefix(composed, executionPreamble) {
		t.Fatalf("input.md の先頭に実行条件の固定文が無い: %q", composed)
	}
	for _, fragment := range []string{"単発の非対話実行", "誰も応答しない", "出力契約のセクション"} {
		if !strings.Contains(composed, fragment) {
			t.Fatalf("固定文に %q が無い: %q", fragment, composed)
		}
	}

	sections, err := readSections(env.home, runID)
	if err != nil {
		t.Fatalf("sections を読めません: %v", err)
	}
	if sections.Routed {
		t.Fatalf("routed は false のはず")
	}
	if len(sections.Missing) != 0 {
		t.Fatalf("欠落セクション: %v", sections.Missing)
	}
	if got := mustSection(t, sections, "要約"); got != "テストの成果物" {
		t.Fatalf("要約: %q", got)
	}
	if got := mustSection(t, sections, "判断と理由"); got != "command アダプタで検証した" {
		t.Fatalf("判断と理由: %q", got)
	}
	if got := mustSection(t, sections, "詰まり"); got != "なし" {
		t.Fatalf("詰まり: %q", got)
	}
	if !strings.Contains(readFileText(t, outputPath(env.home, runID)), "## 受入条件との対応") {
		t.Fatalf("output.log に見出しが無い")
	}
}

func TestStructuredResultSourcesAndInvalidOutput(t *testing.T) {
	tests := []struct {
		name        string
		mode        string
		wantStatus  string
		wantSource  string
		wantSummary string
	}{
		{"file priority", "result-file", StatusSucceeded, ResultSourceFile, "file result"},
		{"fenced", "result-fenced", StatusSucceeded, ResultSourceFenced, "fenced result"},
		{"invalid", "result-invalid", StatusInvalidOutput, ResultSourceNone, ""},
		{"markdown fallback", "result-invalid-markdown", StatusSucceeded, ResultSourceMarkdown, "markdown fallback"},
	}
	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			env := setup(t)
			commandProfile(t, env, "result", helperBinary, testCase.mode, env.workspace)
			input := writeContract(t, env, "構造化成果を返す")
			runID, _ := startCLI(t, env, "start", "--profile", "result", "--input", input,
				"--workspace", env.workspace)
			status := mustWait(t, env, runID, 30*time.Second)
			if status.Status != testCase.wantStatus {
				t.Fatalf("status=%s want=%s note=%v", status.Status, testCase.wantStatus, status.Note)
			}
			manifest, err := readManifest(env.home, runID)
			if err != nil {
				t.Fatal(err)
			}
			if manifest.ResultSource != testCase.wantSource {
				t.Fatalf("result_source=%s want=%s", manifest.ResultSource, testCase.wantSource)
			}
			sections, err := readSections(env.home, runID)
			if err != nil {
				t.Fatal(err)
			}
			summary, _ := sections.Sections.Get("要約")
			if summary != testCase.wantSummary {
				t.Fatalf("summary=%q want=%q", summary, testCase.wantSummary)
			}
			if testCase.mode == "result-invalid" && len(sections.Diagnostics) == 0 {
				t.Fatalf("検証診断がありません")
			}
			if strings.Contains(testCase.mode, "invalid") {
				if stderr := readFileText(t, stderrPath(env.home, runID)); !strings.Contains(stderr, "$.summary") {
					t.Fatalf("stderr に JSON path 診断がありません: %s", stderr)
				}
			}
		})
	}
}

func TestProjectProfileResolutionAndQualifiedManifest(t *testing.T) {
	env := setup(t)
	input := writeContract(t, env, "二層プロファイルの依頼")
	demoRunID := ""
	writeProfile(t, env, "designer", map[string]any{
		"adapter": "command", "command": []string{helperBinary, "quick", "shared"},
	})
	for project, marker := range map[string]string{"demo": "demo-specific", "other": "other-specific"} {
		if err := os.MkdirAll(filepath.Join(env.home, "profiles", project), 0o755); err != nil {
			t.Fatalf("project 固有 profile ディレクトリを作れません: %v", err)
		}
		writeProfile(t, env, filepath.Join(project, "designer"), map[string]any{
			"adapter": "command", "command": []string{helperBinary, "quick", marker},
		})
	}

	cases := []struct {
		name          string
		requested     string
		project       string
		wantQualified string
		wantMarker    string
	}{
		{name: "no project uses shared", requested: "designer", wantQualified: "designer", wantMarker: "shared"},
		{name: "project overrides shared", requested: "designer", project: "demo", wantQualified: "demo/designer", wantMarker: "demo-specific"},
		{name: "other project stays separate", requested: "designer", project: "other", wantQualified: "other/designer", wantMarker: "other-specific"},
		{name: "missing project falls back", requested: "designer", project: "missing", wantQualified: "designer", wantMarker: "shared"},
		{name: "qualified name is accepted", requested: "demo/designer", project: "demo", wantQualified: "demo/designer", wantMarker: "demo-specific"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			args := []string{"start", "--profile", testCase.requested, "--input", input, "--workspace", env.workspace}
			if testCase.project != "" {
				args = append(args, "--project", testCase.project)
			}
			runID, stderr := startCLI(t, env, args...)
			if stderr != "" {
				t.Fatalf("警告が出ないはずが出た: %q", stderr)
			}
			if status := mustWait(t, env, runID, 60*time.Second); status.Status != StatusSucceeded {
				t.Fatalf("status: %s", status.Status)
			}
			manifest, err := readManifest(env.home, runID)
			if err != nil {
				t.Fatalf("manifest を読めません: %v", err)
			}
			if manifest.Profile != testCase.wantQualified {
				t.Fatalf("manifest.profile=%q, want %q", manifest.Profile, testCase.wantQualified)
			}
			wantPath, err := ProfilePath(env.home, testCase.wantQualified)
			if err != nil {
				t.Fatalf("期待 profile path を作れません: %v", err)
			}
			if manifest.ProfilePath != wantPath {
				t.Fatalf("manifest.profile_path=%q, want %q", manifest.ProfilePath, wantPath)
			}
			if !contains(manifest.Argv, testCase.wantMarker) {
				t.Fatalf("別 namespace の profile が選ばれています: %v", manifest.Argv)
			}
			if testCase.project == "demo" {
				demoRunID = runID
			}
		})
	}

	names, err := ListProfileNames(env.home)
	if err != nil {
		t.Fatalf("プロファイル列挙に失敗しました: %v", err)
	}
	wantNames := []string{"demo/designer", "designer", "other/designer"}
	if !reflect.DeepEqual(names, wantNames) {
		t.Fatalf("プロファイル列挙=%v, want %v", names, wantNames)
	}
	if code, stdout, stderr := runCLI(t, env, "list"); code != 0 ||
		!strings.Contains(stdout, "demo/designer") || !strings.Contains(stdout, "other/designer") {
		t.Fatalf("runner list が修飾名を表示しません(exit=%d): %s%s", code, stdout, stderr)
	}
	if code, stdout, stderr := runCLI(t, env, "show", demoRunID); code != 0 ||
		!strings.Contains(stdout, "profile: demo/designer") {
		t.Fatalf("runner show が修飾名を表示しません(exit=%d): %s%s", code, stdout, stderr)
	}
	if code, _, stderr := runCLI(t, env, "start", "--profile", "demo/designer",
		"--input", input, "--workspace", env.workspace); code == 0 ||
		!strings.Contains(stderr, "--project demo") {
		t.Fatalf("project 未指定で固有 profile が使えました(exit=%d): %s", code, stderr)
	}
}

// 2. `## 詰まり` が「なし」以外なら exit 0 でも blocked、選択肢が detail に残る
func TestBlockedWhenStuckSectionHasContent(t *testing.T) {
	env := setup(t)
	commandProfile(t, env, "blocked", helperBinary, "blocked")
	input := writeContract(t, env, "詰まる依頼")

	runID, _ := startCLI(t, env, "start", "--profile", "blocked", "--input", input, "--workspace", env.workspace)
	status := mustWait(t, env, runID, 60*time.Second)
	if status.Status != StatusBlocked {
		t.Fatalf("status: %s", status.Status)
	}
	if status.Exit == nil || *status.Exit != 0 {
		t.Fatalf("exit: %v", status.Exit)
	}
	if status.Blocked == nil {
		t.Fatalf("blocked の detail がありません")
	}
	for _, fragment := range []string{"選択肢A", "推奨"} {
		if !strings.Contains(status.Blocked.Detail, fragment) {
			t.Fatalf("detail に %q が無い: %s", fragment, status.Blocked.Detail)
		}
	}

	sections, err := readSections(env.home, runID)
	if err != nil {
		t.Fatalf("sections を読めません: %v", err)
	}
	if !contains(sections.Missing, "受入条件との対応") {
		t.Fatalf("欠落セクションに入っていない: %v", sections.Missing)
	}
	if got := mustSection(t, sections, "要約"); got != "途中で止まった" {
		t.Fatalf("要約: %q", got)
	}
}

// 3. cancel はプロセス木ごと止める(孫プロセスの pid 生存検査)
func TestCancelKillsProcessTree(t *testing.T) {
	env := setup(t)
	commandProfile(t, env, "tree", helperBinary, "tree", "{run_dir}")
	input := writeContract(t, env, "止まらない依頼")

	runID, _ := startCLI(t, env, "start", "--profile", "tree", "--input", input, "--workspace", env.workspace)
	childPidFile := filepath.Join(runRoot(env.home, runID), "child.pid")

	// 孫プロセスが立ち上がるまで待つ。
	grandchild := 0
	waitUntil(30*time.Second, func() bool {
		raw, err := os.ReadFile(childPidFile)
		if err != nil {
			return false
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
		if err != nil {
			return false
		}
		grandchild = pid
		return true
	})
	if grandchild <= 0 {
		t.Fatalf("孫プロセスの pid が取れません")
	}
	if !isAlive(grandchild) {
		t.Fatalf("孫プロセスが生きていません: %d", grandchild)
	}
	execPid, err := readPid(env.home, runID)
	if err != nil || execPid == 0 {
		t.Fatalf("_exec の pid が取れません: %v", err)
	}
	if !isAlive(execPid) {
		t.Fatalf("_exec が生きていません: %d", execPid)
	}

	code, stdout, stderr := runCLI(t, env, "cancel", runID)
	if code != 0 {
		t.Fatalf("cancel が失敗しました(exit %d): %s", code, stderr)
	}
	if !strings.Contains(stdout, "cancel: "+runID) {
		t.Fatalf("cancel の出力: %q", stdout)
	}
	if isAlive(execPid) {
		t.Fatalf("_exec が残っています: %d", execPid)
	}
	// 孫プロセスまで死んでいること(Windows は Job Object、Unix はプロセスグループ)。
	if !waitUntil(10*time.Second, func() bool { return !isAlive(grandchild) }) {
		t.Fatalf("孫プロセスが残っています: %d", grandchild)
	}
	status, err := readStatus(env.home, runID)
	if err != nil {
		t.Fatalf("status を読めません: %v", err)
	}
	if status.Status != StatusCancelled {
		t.Fatalf("status: %s", status.Status)
	}

	// 既に cancelled の run はもう cancel できない(保留 = exit 2)。
	again, _, _ := runCLI(t, env, "cancel", runID)
	if again != 2 {
		t.Fatalf("2 度目の cancel は exit 2 のはず: %d", again)
	}
}

// 4. 同時実行上限を超える start は exit 2 で拒否する(キューは持たない)
func TestConcurrencyLimitRejectsStart(t *testing.T) {
	env := setup(t)
	if err := writeJSON(filepath.Join(env.home, "config.json"), map[string]any{"max_concurrent": 1}); err != nil {
		t.Fatalf("config を書けません: %v", err)
	}
	commandProfile(t, env, "long", helperBinary, "long")
	input := writeContract(t, env, "長い依頼")

	first, _ := startCLI(t, env, "start", "--profile", "long", "--input", input)
	// running が生きていることを確認してから 2 本目を試す。
	waitUntil(10*time.Second, func() bool {
		pid, err := readPid(env.home, first)
		return err == nil && isAlive(pid)
	})

	second, _, _ := runCLI(t, env, "start", "--profile", "long", "--input", input)
	if second != 2 {
		t.Fatalf("上限超過は exit 2 のはず: %d", second)
	}
	runs, err := listRuns(env.home)
	if err != nil || len(runs) != 1 {
		t.Fatalf("run は 1 本のはず: %v (%v)", runs, err)
	}

	if code, _, stderr := runCLI(t, env, "cancel", first); code != 0 {
		t.Fatalf("cancel が失敗しました(exit %d): %s", code, stderr)
	}
	// 空きが出れば通る。
	if code, _, stderr := runCLI(t, env, "start", "--profile", "long", "--input", input); code != 0 {
		t.Fatalf("空きがあれば通るはず(exit %d): %s", code, stderr)
	}
	runs, err = listRuns(env.home)
	if err != nil || len(runs) != 2 {
		t.Fatalf("run は 2 本のはず: %v (%v)", runs, err)
	}
	for _, run := range runs {
		if run.Status == StatusRunning {
			runCLI(t, env, "cancel", run.RunID)
		}
	}
}

// 5. exit 非 0 は failed。list / show / tail が動く
func TestFailedRunAndListShowTail(t *testing.T) {
	env := setup(t)
	commandProfile(t, env, "fail", helperBinary, "fail")
	input := writeContract(t, env, "失敗する依頼")

	runID, _ := startCLI(t, env, "start", "--profile", "fail", "--input", input, "--workspace", env.workspace)
	status := mustWait(t, env, runID, 60*time.Second)
	if status.Status != StatusFailed {
		t.Fatalf("status: %s", status.Status)
	}
	if status.Exit == nil || *status.Exit != 3 {
		t.Fatalf("exit: %v", status.Exit)
	}

	runs, err := listRuns(env.home)
	if err != nil || len(runs) != 1 {
		t.Fatalf("list: %v (%v)", runs, err)
	}
	summary := runs[0]
	if summary.RunID != runID || summary.Status != StatusFailed || summary.Adapter != AdapterCommand ||
		summary.Profile != "fail" || summary.Exit == nil || *summary.Exit != 3 {
		t.Fatalf("list の内容が違います: %+v", summary)
	}

	for _, args := range [][]string{
		{"list", "--json"},
		{"show", runID},
		{"tail", runID, "--lines", "5"},
	} {
		if code, _, stderr := runCLI(t, env, args...); code != 0 {
			t.Fatalf("%v が失敗しました(exit %d): %s", args, code, stderr)
		}
	}
	output, err := tailFile(outputPath(env.home, runID), 5)
	if err != nil || !strings.Contains(output, "落ちる") {
		t.Fatalf("output.log の tail: %q (%v)", output, err)
	}
	errorLog, err := tailFile(stderrPath(env.home, runID), 5)
	if err != nil || !strings.Contains(errorLog, "何かがおかしい") {
		t.Fatalf("stderr.log の tail: %q (%v)", errorLog, err)
	}

	// 未知の run / 不正な引数
	if code, _, _ := runCLI(t, env, "show", "run-20200101000000-0000"); code != 1 {
		t.Fatalf("未知の run は exit 1 のはず: %d", code)
	}
	if code, _, _ := runCLI(t, env, "unknown"); code != 1 {
		t.Fatalf("不明なコマンドは exit 1 のはず: %d", code)
	}
}

// resume は同じ run ディレクトリへ追記し、追送だけを stdin に渡す
func TestResumeAppendsToSameRun(t *testing.T) {
	env := setup(t)
	commandProfile(t, env, "echo", helperBinary, "echo", "--project", "{project}")
	input := writeContract(t, env, "最初の依頼")

	runID, _ := startCLI(t, env, "start", "--profile", "echo", "--input", input,
		"--project", "demo", "--workspace", env.workspace)
	if status := mustWait(t, env, runID, 60*time.Second); status.Status != StatusSucceeded {
		t.Fatalf("初回の status: %s", status.Status)
	}
	sections, err := readSections(env.home, runID)
	if err != nil {
		t.Fatalf("sections を読めません: %v", err)
	}
	if got := mustSection(t, sections, "要約"); got != "初回" {
		t.Fatalf("初回の要約: %q", got)
	}

	followUp := filepath.Join(env.home, "followup.md")
	if err := os.WriteFile(followUp, []byte("追送の依頼"), 0o644); err != nil {
		t.Fatalf("追送ファイルを書けません: %v", err)
	}
	code, stdout, stderr := runCLI(t, env, "resume", runID, "--input", followUp)
	if code != 0 {
		t.Fatalf("resume が失敗しました(exit %d): %s", code, stderr)
	}
	if !strings.Contains(stdout, "追送 1") {
		t.Fatalf("resume の出力: %q", stdout)
	}
	status := mustWait(t, env, runID, 60*time.Second)
	if status.Status != StatusSucceeded {
		t.Fatalf("resume 後の status: %s", status.Status)
	}
	if status.Attempts != 2 {
		t.Fatalf("attempts: %d", status.Attempts)
	}
	if len(status.Resumes) != 1 {
		t.Fatalf("status.resumes: %v", status.Resumes)
	}

	// 記録は 1 run 1 ディレクトリ。output.log は追記され、sections は最後の出力を採る。
	output := readFileText(t, outputPath(env.home, runID))
	for _, fragment := range []string{"初回", "追送"} {
		if !strings.Contains(output, fragment) {
			t.Fatalf("output.log に %q が無い", fragment)
		}
	}
	sections, err = readSections(env.home, runID)
	if err != nil {
		t.Fatalf("sections を読めません: %v", err)
	}
	if got := mustSection(t, sections, "要約"); got != "追送" {
		t.Fatalf("追送後の要約: %q", got)
	}
	if !strings.Contains(readFileText(t, inputPath(env.home, runID)), "# 追送 1") {
		t.Fatalf("input.md に追送の見出しが無い")
	}
	manifest, err := readManifest(env.home, runID)
	if err != nil {
		t.Fatalf("manifest を読めません: %v", err)
	}
	if len(manifest.Resumes) != 1 {
		t.Fatalf("manifest.resumes: %v", manifest.Resumes)
	}
	if manifest.Project == nil || *manifest.Project != "demo" {
		t.Fatalf("manifest.project: %v", manifest.Project)
	}
	if !contains(manifest.Resumes[0].Argv, "demo") {
		t.Fatalf("resume が manifest の project を引き継いでいません: %v", manifest.Resumes[0].Argv)
	}
}

// knowledge 指定時に know バイナリが無ければ警告して注入なしで走る(store ソフト依存)
func TestKnowledgeSoftDependencyWarns(t *testing.T) {
	env := setup(t)
	// know を確実に不在にするため、PATH を空のディレクトリだけにする。
	env.path = t.TempDir()
	writeProfile(t, env, "know", map[string]any{
		"adapter":   "command",
		"command":   []string{helperBinary, "quick"},
		"knowledge": []string{"--ns", "proj", "--role", "coder"},
	})
	input := writeContract(t, env, "知識つきの依頼")

	runID, stderr := startCLI(t, env, "start", "--profile", "know", "--input", input, "--workspace", env.workspace)
	if !strings.Contains(stderr, "know") {
		t.Fatalf("警告が出ていません: %q", stderr)
	}
	if status := mustWait(t, env, runID, 60*time.Second); status.Status != StatusSucceeded {
		t.Fatalf("status: %s", status.Status)
	}

	manifest, err := readManifest(env.home, runID)
	if err != nil {
		t.Fatalf("manifest を読めません: %v", err)
	}
	if manifest.Knowledge != nil {
		t.Fatalf("knowledge は null のはず: %v", manifest.Knowledge)
	}
	if !strings.Contains(strings.Join(manifest.Warnings, "\n"), "know") {
		t.Fatalf("manifest の警告: %v", manifest.Warnings)
	}
}
