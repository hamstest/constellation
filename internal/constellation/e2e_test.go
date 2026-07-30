package constellation

// e2e: cst / forge / track / know / runner の 5 バイナリと「モデル」役のヘルパを TestMain でビルドし、
// 一時環境(一時 home・一時リポジトリ・一時 tracker home)を組み立てて実プロセスで検証する。
// 系列は design-c5 §e2e の 3 つ:
//  1. dry-run ゴールデン(fixtures → 予定コマンド列の一致)
//  2. 全自動一周(track new+approve → reconcile 反復 → merged+done を人手ゼロで)
//  3. inbox 分類(5+成果なし succeeded)/ serve なし全操作 / 基底欠如時の tolerant / CST_ROLE=worker の遮断

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"constellation/internal/testutil"
)

var (
	cstBinary    string
	forgeBinary  string
	trackBinary  string
	knowBinary   string
	runnerBinary string
	helperBinary string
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
		{&cstBinary, "cst", "constellation/cmd/cst"},
		{&forgeBinary, "forge", "constellation/cmd/forge"},
		{&trackBinary, "track", "constellation/cmd/track"},
		{&knowBinary, "know", "constellation/cmd/know"},
		{&runnerBinary, "runner", "constellation/cmd/runner"},
		{&helperBinary, "constellation-helper", "./internal/constellation/testdata/helper"},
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

// --- 一時環境 ---------------------------------------------------------------

type fixture struct {
	t       *testing.T
	home    string
	tracker string
	repo    string
	subs    [][2]string
}

func verifyChecksWorked() string {
	if runtime.GOOS == "windows" {
		return `if exist worked.txt (exit 0) else (exit 1)`
	}
	return `if [ -f worked.txt ]; then exit 0; else exit 1; fi`
}

func newFixture(t *testing.T, verify string) *fixture {
	t.Helper()
	if testing.Short() {
		t.Skip("short mode: process E2E")
	}
	home := t.TempDir()
	f := &fixture{
		t:       t,
		home:    home,
		tracker: filepath.Join(home, "tracker"),
		repo:    filepath.Join(home, "repo"),
	}
	for _, dir := range []string{filepath.Join(home, "profiles"), f.tracker, filepath.Join(home, "store"), f.repo} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("ディレクトリを作れません: %v", err)
		}
	}
	f.sh(f.repo, "git", "init", "-b", "main")
	f.sh(f.repo, "git", "config", "user.name", "tester")
	f.sh(f.repo, "git", "config", "user.email", "tester@example.com")
	f.sh(f.repo, "git", "config", "core.autocrlf", "false")
	f.write(filepath.Join(f.repo, "README.md"), "hello\n")
	f.sh(f.repo, "git", "add", "-A")
	f.sh(f.repo, "git", "commit", "-m", "init")

	f.mustRun(forgeBinary, "-C", f.repo, "init")
	f.mustRun(forgeBinary, "-C", f.repo, "config", "set", "verify", verify)

	f.write(filepath.Join(home, "profiles", "auto.json"), mustJSON(map[string]any{
		"adapter":       "command",
		"command":       []string{helperBinary, "work", "{workspace}"},
		"env_allowlist": []string{},
		"mcp_servers":   map[string]any{},
		"knowledge":     nil,
	}))
	f.writeConfig(map[string]any{
		"forge":  forgeBinary,
		"track":  trackBinary,
		"know":   knowBinary,
		"runner": runnerBinary,
	})
	// 生きている run が一時ディレクトリを掴んだままにならないようにする。
	t.Cleanup(func() { f.cancelRunningRuns() })
	return f
}

func (f *fixture) writeConfig(bins map[string]any) {
	f.t.Helper()
	f.write(filepath.Join(f.home, "config.json"), mustJSON(map[string]any{
		"tracker_home":   f.tracker,
		"runner_home":    f.home,
		"repos":          map[string]string{"demo": f.repo},
		"profiles":       map[string]any{"demo": map[string]string{"default": "auto"}},
		"wip":            map[string]int{"global": 3, "per_project": 2},
		"notify_command": nil,
		"bins":           bins,
	}))
}

func (f *fixture) writeReviewerProfile(mode string) {
	f.t.Helper()
	f.write(filepath.Join(f.home, "profiles", "reviewer.json"), mustJSON(map[string]any{
		"adapter":       "command",
		"command":       []string{helperBinary, mode, "{workspace}"},
		"env_allowlist": []string{},
		"mcp_servers":   map[string]any{},
		"knowledge":     nil,
		"sandbox":       "read-only",
	}))
}

func mustJSON(value any) string {
	raw, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		panic(err)
	}
	return string(raw) + "\n"
}

func (f *fixture) write(path, content string) {
	f.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		f.t.Fatalf("ディレクトリを作れません: %v", err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		f.t.Fatalf("ファイルを書けません(%s): %v", path, err)
	}
}

func (f *fixture) sh(dir, name string, args ...string) string {
	f.t.Helper()
	command := exec.Command(name, args...)
	command.Dir = dir
	var stdout, stderr bytes.Buffer
	command.Stdout = &stdout
	command.Stderr = &stderr
	if err := command.Run(); err != nil {
		f.t.Fatalf("%s %s に失敗しました: %v\n%s", name, strings.Join(args, " "), err, stderr.String())
	}
	return stdout.String()
}

func (f *fixture) runEnv(extraEnv []string, bin string, args ...string) (int, string, string) {
	f.t.Helper()
	command := exec.Command(bin, args...)
	command.Env = append(os.Environ(), extraEnv...)
	var stdout, stderr bytes.Buffer
	command.Stdout = &stdout
	command.Stderr = &stderr
	err := command.Run()
	code := 0
	if err != nil {
		exitError, ok := err.(*exec.ExitError)
		if !ok {
			f.t.Fatalf("%s を起動できません: %v", bin, err)
		}
		code = exitError.ExitCode()
	}
	return code, stdout.String(), stderr.String()
}

func (f *fixture) mustRun(bin string, args ...string) string {
	f.t.Helper()
	code, stdout, stderr := f.runEnv(nil, bin, args...)
	if code != 0 {
		f.t.Fatalf("%s %v が失敗しました(exit %d): %s%s", filepath.Base(bin), args, code, stdout, stderr)
	}
	return strings.TrimSpace(stdout)
}

func (f *fixture) cst(args ...string) (int, string, string) {
	f.t.Helper()
	return f.runEnv(nil, cstBinary, append([]string{"--home", f.home}, args...)...)
}

func (f *fixture) cstAsWorker(args ...string) (int, string, string) {
	f.t.Helper()
	return f.runEnv([]string{"CST_ROLE=worker"}, cstBinary, append([]string{"--home", f.home}, args...)...)
}

func (f *fixture) mustCst(args ...string) string {
	f.t.Helper()
	code, stdout, stderr := f.cst(args...)
	if code != 0 {
		f.t.Fatalf("cst %v が失敗しました(exit %d): %s%s", args, code, stdout, stderr)
	}
	return stdout
}

func (f *fixture) track(args ...string) string {
	f.t.Helper()
	return f.mustRun(trackBinary, append([]string{"--home", f.tracker}, args...)...)
}

func (f *fixture) forge(args ...string) string {
	f.t.Helper()
	return f.mustRun(forgeBinary, append([]string{"-C", f.repo}, args...)...)
}

// --- 正規化(一時パスをトークンへ) ------------------------------------------

func (f *fixture) substitute(from, to string) {
	f.subs = append(f.subs, [2]string{from, to})
}

func (f *fixture) normalize(text string) string {
	text = strings.ReplaceAll(text, "\\", "/")
	replace := func(from, to string) {
		if from == "" {
			return
		}
		pattern := regexp.MustCompile("(?i)" + regexp.QuoteMeta(strings.ReplaceAll(from, "\\", "/")))
		text = pattern.ReplaceAllString(text, to)
	}
	for _, pair := range f.subs {
		replace(pair[0], pair[1])
	}
	replace(f.home, "<HOME>")
	if resolved, err := filepath.EvalSymlinks(f.home); err == nil {
		replace(resolved, "<HOME>")
	}
	return strings.ReplaceAll(text, "\r\n", "\n")
}

// --- run 記録の作成(fixtures) ----------------------------------------------

type fakeRun struct {
	id        string
	status    string
	task      string
	workspace string
	session   string
	blocked   string
	sections  map[string]string
}

func (f *fixture) fabricateRun(run fakeRun) {
	f.t.Helper()
	dir := filepath.Join(f.home, "runs", run.id)
	manifest := map[string]any{
		"run_id":          run.id,
		"created_at":      "2026-01-01T00:00:00.000Z",
		"profile":         "auto",
		"adapter":         "command",
		"argv":            []string{"helper"},
		"workspace":       run.workspace,
		"task":            run.task,
		"output_contract": []string{"要約", "発見した問題", "発見したバグ", "詰まり"},
		"warnings":        []string{},
		"resumes":         []any{},
	}
	status := map[string]any{
		"status":     run.status,
		"exit":       0,
		"started_at": "2026-01-01T00:00:01.000Z",
		"ended_at":   "2026-01-01T00:00:09.000Z",
		"attempts":   1,
		"resumes":    []any{},
	}
	if run.session != "" {
		manifest["session_id"] = run.session
		status["session_id"] = run.session
	}
	if run.blocked != "" {
		status["blocked"] = map[string]any{"detail": run.blocked}
	}
	f.write(filepath.Join(dir, "manifest.json"), mustJSON(manifest))
	f.write(filepath.Join(dir, "status.json"), mustJSON(status))
	if run.sections != nil {
		f.write(filepath.Join(dir, "sections.json"), mustJSON(map[string]any{
			"routed":   false,
			"sections": run.sections,
			"missing":  []string{},
			"extra":    []string{},
		}))
	}
}

func (f *fixture) runsJSON() []Run {
	f.t.Helper()
	raw := f.mustRun(runnerBinary, "--home", f.home, "list", "--json")
	var runs []Run
	if err := json.Unmarshal([]byte(raw), &runs); err != nil {
		f.t.Fatalf("runner list --json を読めません: %v\n%s", err, raw)
	}
	return runs
}

func (f *fixture) cancelRunningRuns() {
	raw, err := os.ReadDir(filepath.Join(f.home, "runs"))
	if err != nil {
		return
	}
	for _, entry := range raw {
		_, _, _ = f.runEnv(nil, runnerBinary, "--home", f.home, "cancel", entry.Name())
	}
}

// waitForRuns は running な run が無くなるまで待つ。
func (f *fixture) waitForRuns(timeout time.Duration) {
	f.t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		running := false
		for _, run := range f.runsJSON() {
			if run.Status == "running" {
				running = true
			}
		}
		if !running {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	f.t.Fatalf("run が終わりません")
}

func (f *fixture) requestJSON(id string) Request {
	f.t.Helper()
	raw := f.mustRun(trackBinary, "--home", f.tracker, "show", id, "--json")
	var request Request
	if err := json.Unmarshal([]byte(raw), &request); err != nil {
		f.t.Fatalf("track show --json を読めません: %v\n%s", err, raw)
	}
	return request
}

func (f *fixture) changesJSON() []Change {
	f.t.Helper()
	raw := f.mustRun(forgeBinary, "-C", f.repo, "change", "list", "--json")
	var changes []Change
	if err := json.Unmarshal([]byte(raw), &changes); err != nil {
		f.t.Fatalf("forge change list --json を読めません: %v\n%s", err, raw)
	}
	return changes
}

// --- 系列 1: dry-run ゴールデン ---------------------------------------------

// goldenFixture は照合表 7 行すべてが 1 度ずつ現れる状態を組み立てる。
func goldenFixture(t *testing.T) *fixture {
	f := newFixture(t, "exit 0")
	f.writeReviewerProfile("review-pass")

	// 依頼(採番順に T-000001 .. T-000010)
	titles := []struct {
		title, project, level string
	}{
		{"起動待ちの依頼", "demo", "C"},         // T-000001 行 1
		{"承認待ちの依頼", "demo", "B"},         // T-000002 inbox(実行承認待ち)
		{"設定不足の依頼", "unknown", "A"},      // T-000003 inbox(要確認)
		{"回収待ちの依頼", "demo", "C"},         // T-000004 行 2
		{"verify 待ちの依頼", "demo", "C"},    // T-000005 行 3
		{"submit 待ちの依頼", "demo", "C"},    // T-000006 行 4
		{"受入できる依頼", "demo", "C"},         // T-000007 行 5(自動)
		{"受入判断が要る依頼", "demo", "A"},       // T-000008 行 5(inbox)
		{"詰まった依頼", "demo", "C"},          // T-000009 行 6 / 行 7
		{"人間 review 待ちの依頼", "demo", "A"}, // T-000010 inbox(submit 待ち)
	}
	for _, item := range titles {
		f.track("new", "--title", item.title, "--project", item.project, "--level", item.level)
	}
	f.track("knowledge", "T-000001", "--add", "worker-conduct")
	f.track("knowledge", "T-000001", "--add", "go-style")
	for _, id := range []string{"T-000001", "T-000003", "T-000004", "T-000005", "T-000006", "T-000007", "T-000008", "T-000009", "T-000010"} {
		f.track("approve", id)
	}
	for _, id := range []string{"T-000004", "T-000005", "T-000006", "T-000007", "T-000008", "T-000009", "T-000010"} {
		f.track("start", id)
	}
	// 宙ぶらりんリンク(参照先の run が存在しない)
	f.track("link", "T-000002", "--run", "run-20260101000099-9999")

	// 貸与 worktree: c-0001 は未回収(dirty)のまま置く → 行 2
	dirty := f.forge("lease")
	f.write(filepath.Join(dirty, "worked.txt"), "worked\n")
	f.substitute(dirty, "<WS1>")

	// c-0002 → CH-000001(verify 未実行)→ 行 3
	f.leaseChange("T-000005", "C", false, false)
	// c-0003 → CH-000002(verify green・C 級)→ 行 4
	f.leaseChange("T-000006", "C", true, false)
	// c-0004 → CH-000003(merged・C 級)→ 行 5(自動受入)
	f.leaseChange("T-000007", "C", true, true)
	// c-0005 → CH-000004(merged・A 級)→ 行 5(inbox)
	f.leaseChange("T-000008", "A", true, true)
	// c-0006 → CH-000005(open・A 級・verify green・agent check pass)→ inbox(submit 待ち)
	submitWaitID := f.leaseChange("T-000010", "A", true, false)
	f.forge("change", "review", submitWaitID, "--verdict", "pass", "--by", "agent", "--kind", "agent")

	// run 記録
	f.fabricateRun(fakeRun{id: "run-20260101000002-0002", status: "succeeded", task: "T-000004", workspace: dirty})
	f.fabricateRun(fakeRun{
		id: "run-20260101000003-0003", status: "blocked", task: "T-000009",
		workspace: filepath.Join(f.home, "missing-workspace"),
		blocked:   "認証情報が無く API を叩けない。\n- 選択肢A: 資格情報を渡してもらう(推奨)\n- 選択肢B: モックで進める",
	})
	f.fabricateRun(fakeRun{
		id: "run-20260101000004-0004", status: "succeeded", task: "T-000009",
		workspace: filepath.Join(f.home, "missing-workspace"),
		sections: map[string]string{
			"要約":     "調べた",
			"発見した問題": "- ログ出力が重複している",
			"発見したバグ": "なし",
			"詰まり":    "なし",
		},
	})
	return f
}

// leaseChange は lease → commit → change new →(verify)→(submit)までを進める。
func (f *fixture) leaseChange(task, level string, verify, submit bool) string {
	f.t.Helper()
	dir := f.forge("lease")
	branch := filepath.Base(dir)
	f.substitute(dir, "<"+strings.ToUpper(branch)+">")
	f.write(filepath.Join(dir, "work-"+branch+".txt"), "work\n")
	f.sh(dir, "git", "add", "-A")
	f.sh(dir, "git", "-c", "user.name=agent", "-c", "user.email=agent@example.com", "commit", "-m", "work "+branch)
	id := f.forge("change", "new", "--branch", branch, "--task", task, "--level", level)
	if verify {
		f.forge("change", "verify", id)
	}
	if submit {
		switch level {
		case "S":
			f.forge("change", "review", id, "--verdict", "pass", "--by", "operator", "--kind", "operator")
			f.forge("change", "review", id, "--verdict", "pass", "--by", "agent", "--kind", "agent")
			f.forge("change", "review", id, "--verdict", "pass", "--by", "tester", "--kind", "human")
		case "A":
			f.forge("change", "review", id, "--verdict", "pass", "--by", "agent", "--kind", "agent")
			f.forge("change", "review", id, "--verdict", "pass", "--by", "operator", "--kind", "operator")
		case "B":
			f.forge("change", "review", id, "--verdict", "pass", "--by", "agent", "--kind", "agent")
		}
		f.forge("change", "submit", id)
	}
	return id
}

func TestReconcileDryRunGolden(t *testing.T) {
	f := goldenFixture(t)

	// I-0023: verify 済みの最終 ps よりブランチ先端が進んだ Change は re-verify が必要。
	// review / verify 記録の max(ps) だけでは見落とす状態をゴールデンへ含める。
	f.track("new", "--title", "re-verify 待ちの依頼", "--project", "demo", "--level", "C") // T-000011
	f.track("approve", "T-000011")
	f.track("start", "T-000011")
	reverifyID := f.leaseChange("T-000011", "C", true, false) // CH-000006 ps1 は verify green
	var reverifyBranch string
	for _, change := range f.changesJSON() {
		if change.ID == reverifyID {
			reverifyBranch = change.Branch
			break
		}
	}
	if reverifyBranch == "" {
		t.Fatalf("%s の branch がありません", reverifyID)
	}
	reverifyWorktree := filepath.Join(f.repo, ".constellation", "worktrees", reverifyBranch)
	f.write(filepath.Join(reverifyWorktree, "after-verify.txt"), "branch advanced\n")
	f.sh(reverifyWorktree, "git", "add", "-A")
	f.sh(reverifyWorktree, "git", "-c", "user.name=agent", "-c", "user.email=agent@example.com",
		"commit", "-m", "advance after verify")
	reviewSHA := strings.TrimSpace(f.sh(f.repo, "git", "rev-parse", "refs/constellation/changes/5/ps/1"))
	f.substitute(reviewSHA, "<REVIEW-PS-SHA>")

	stdout := f.mustCst("reconcile", "--dry-run")
	got := f.normalize(stdout)

	want := strings.Join([]string{
		"[1] T-000001 依頼を起動する(lease → run → start)",
		"    forge -C <HOME>/repo lease",
		"    # 契約を整形して書き出す: <HOME>/state/contracts/T-000001.md",
		"    runner --home <HOME> start --profile auto --project demo --workspace <worktree> --task T-000001 --input <HOME>/state/contracts/T-000001.md --knowledge worker-conduct,go-style",
		"    track --home <HOME>/tracker start T-000001",
		"    track --home <HOME>/tracker link T-000001 --run <run-id>",
		"[2] T-000004 成果を回収して Change 化する",
		"    forge -C <HOME>/repo collect <WS1> -m \"T-000004: 回収待ちの依頼\"",
		"    forge -C <HOME>/repo change new --branch c-0001 --task T-000004 --level C --title \"T-000004: 回収待ちの依頼\"",
		"    track --home <HOME>/tracker link T-000004 --change repo:<CH-id>",
		"[3] repo:CH-000001 verify を実行する",
		"    forge -C <HOME>/repo change verify CH-000001",
		"[3] repo:CH-000006 verify を実行する",
		"    forge -C <HOME>/repo change verify CH-000006",
		"[4] repo:CH-000002 人間関与不要の規則を自動 submit する",
		"    forge -C <HOME>/repo change submit CH-000002",
		"[5] T-000007 受入条件の機械的充足で accept する",
		"    track --home <HOME>/tracker accept T-000007",
		"[5] T-000008 inbox(受入待ち)へ",
		"    # 保護水準 A は人間の受入が必要。cst accept T-000008",
		"[6] run-20260101000003-0003 inbox へ(選択肢付き)",
		"    # inbox: blocked(選択肢 2)。cst resolve run-20260101000003-0003 --choice <n>",
		"[7] run-20260101000004-0004 収穫を分流する",
		"    track --home <HOME>/tracker issue new --title ログ出力が重複している --project demo --level C --backlog",
		"    track --home <HOME>/tracker link <work-item-id> --run run-20260101000004-0004",
		"    # 分流台帳に記録: <HOME>/state/routed.json",
		"[8] repo:CH-000003 貸与 worktree を返却する",
		"    forge -C <HOME>/repo return <C-0004>",
		"[8] repo:CH-000004 貸与 worktree を返却する",
		"    forge -C <HOME>/repo return <C-0005>",
		"",
		"予定: 11 件",
		"",
	}, "\n")

	if got != want {
		t.Fatalf("dry-run のゴールデンが一致しません\n--- got ---\n%s\n--- want ---\n%s", got, want)
	}

	// dry-run は状態を変えない(冪等性の前提)。
	for _, change := range f.changesJSON() {
		if change.ID == "CH-000002" && change.Status != "open" {
			t.Fatalf("dry-run が submit してしまいました: %s", change.Status)
		}
	}
	if f.requestJSON("T-000007").Status != "in_progress" {
		t.Fatalf("dry-run が accept してしまいました")
	}
	if _, err := os.Stat(filepath.Join(f.home, "state", "routed.json")); err == nil {
		t.Fatalf("dry-run が分流台帳を書いてしまいました")
	}
	// 2 回目も同じ(1 パス 1 走査・決定的)。
	if again := f.normalize(f.mustCst("reconcile", "--dry-run")); again != got {
		t.Fatalf("dry-run が決定的ではありません")
	}
}

func TestApprovedIssueRunsThroughRowOne(t *testing.T) {
	f := newFixture(t, "exit 0")
	f.track("issue", "new", "--title", "承認済み Issue", "--project", "demo", "--level", "C", "--backlog")
	for command, output := range map[string]string{
		"status":  f.mustCst("status", "--json"),
		"show":    f.mustCst("show", "I-000001", "--json"),
		"explain": f.mustCst("explain", "I-000001", "--json"),
		"metrics": f.mustCst("metrics", "--json"),
	} {
		if !strings.Contains(output, "I-000001") {
			t.Fatalf("%s が Issue を参照できません: %s", command, output)
		}
	}
	if inbox := f.mustCst("inbox", "--json"); strings.Contains(inbox, "I-000001") {
		t.Fatalf("backlog Issue が inbox の注意を奪っています: %s", inbox)
	}
	f.mustCst("approve", "I-000001")

	out := f.normalize(f.mustCst("reconcile", "--dry-run"))
	for _, want := range []string{
		"[1] I-000001 依頼を起動する(lease → run → start)",
		"--task I-000001",
		"track --home <HOME>/tracker start I-000001",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("Issue が照合表行 1 に入りません(%q):\n%s", want, out)
		}
	}
}

func TestParentlessHarvestRoutesWithoutLevelAndRequiresItForApprove(t *testing.T) {
	f := newFixture(t, "exit 0")
	runID := "run-20260101000100-0100"
	f.fabricateRun(fakeRun{
		id: runID, status: "succeeded",
		sections: map[string]string{"発見したバグ": "親のない観測"},
	})
	if out := f.mustCst("reconcile", "--once"); strings.Contains(out, "失敗: ") {
		t.Fatalf("親なし分流が失敗しました:\n%s", out)
	}
	item := f.requestJSON("B-000001")
	if item.Kind != "bug" || !item.Backlog || item.Project != "" || item.Level != "" ||
		len(item.Links.Runs) != 1 || item.Links.Runs[0] != runID {
		t.Fatalf("親なし分流の初期値: %+v", item)
	}
	code, _, stderr := f.cst("approve", item.ID)
	if code != 1 || !strings.Contains(stderr, "level is required") {
		t.Fatalf("level 無し approve: exit=%d stderr=%q", code, stderr)
	}
}

// --- 系列 2: 全自動一周 -----------------------------------------------------

func TestFullAutomaticLap(t *testing.T) {
	f := newFixture(t, verifyChecksWorked())

	// 人間がするのは起票と実行承認だけ。
	f.track("new", "--title", "worked.txt を追加する", "--project", "demo", "--level", "C")
	contract := filepath.Join(f.home, "contract.md")
	f.write(contract, "## 目的\nworked.txt を作る\n\n## 受入条件\nworked.txt が存在すること\n\n## 検証方法\nforge の verify\n")
	f.track("edit", "T-000001", "--body", contract)
	f.mustCst("approve", "T-000001")

	for pass := 0; pass < 12; pass++ {
		out := f.mustCst("reconcile", "--once")
		if strings.Contains(out, "失敗: ") {
			t.Fatalf("reconcile が失敗しました(pass %d):\n%s", pass, out)
		}
		f.waitForRuns(90 * time.Second)
		if f.requestJSON("T-000001").Status == "done" {
			break
		}
	}

	request := f.requestJSON("T-000001")
	if request.Status != "done" {
		t.Fatalf("依頼が done になりません: %s\nstatus:\n%s", request.Status, f.mustCst("status"))
	}
	changes := f.changesJSON()
	if len(changes) != 1 {
		t.Fatalf("Change は 1 件のはず: %+v", changes)
	}
	if changes[0].Status != "merged" {
		t.Fatalf("Change が merged ではありません: %s", changes[0].Status)
	}
	if changes[0].Task == nil || *changes[0].Task != "T-000001" {
		t.Fatalf("Change の task が複写されていません: %v", changes[0].Task)
	}
	if changes[0].Level != "C" {
		t.Fatalf("Change の level が複写されていません: %s", changes[0].Level)
	}
	if !changes[0].verifyGreen() {
		t.Fatalf("verify が green ではありません: %+v", changes[0].Verify)
	}
	// 成果物が default_branch に入っていること。
	if _, err := os.Stat(filepath.Join(f.repo, "worked.txt")); err != nil {
		t.Fatalf("成果物が main に入っていません: %v", err)
	}
	// run は succeeded で、依頼にリンクされている。
	runs := f.runsJSON()
	if len(runs) != 1 || runs[0].Status != "succeeded" {
		t.Fatalf("run: %+v", runs)
	}
	if len(request.Links.Runs) != 1 || request.Links.Runs[0] != runs[0].RunID {
		t.Fatalf("run のリンクがありません: %+v", request.Links)
	}
	if len(request.Links.Changes) != 1 || request.Links.Changes[0] != "repo:CH-000001" {
		t.Fatalf("change のリンクがありません: %+v", request.Links)
	}

	// 収穫の分流: 「発見した問題」が tracker の backlog Issue になり、台帳で冪等になっている。
	issues := f.mustRun(trackBinary, "--home", filepath.Join(f.home, "tracker"), "list", "--kind", "issue", "--json")
	var items []Request
	if err := json.Unmarshal([]byte(issues), &items); err != nil {
		t.Fatalf("track list --kind issue --json を読めません: %v", err)
	}
	if len(items) != 1 || items[0].Kind != "issue" || !items[0].Backlog ||
		items[0].Project != "demo" || items[0].Level != "C" ||
		!strings.Contains(items[0].Title, "ログ出力が重複している") ||
		len(items[0].Links.Runs) != 1 || items[0].Links.Runs[0] != runs[0].RunID {
		t.Fatalf("分流された Issue: %+v", items)
	}
	ledgerRaw, err := os.ReadFile(filepath.Join(f.home, "state", "routed.json"))
	if err != nil {
		t.Fatalf("分流台帳がありません: %v", err)
	}
	if !strings.Contains(string(ledgerRaw), "I-000001") || strings.Contains(string(ledgerRaw), "demo:I-") {
		t.Fatalf("分流台帳の内容: %s", ledgerRaw)
	}
	// もう一度 reconcile しても二重起票しない(冪等)。
	f.mustCst("reconcile", "--once")
	after := f.mustRun(trackBinary, "--home", filepath.Join(f.home, "tracker"), "list", "--kind", "issue", "--json")
	if strings.Count(after, `"id"`) != 1 {
		t.Fatalf("Issue が二重起票されました: %s", after)
	}
	// 進めるものはもう無い。
	if out := f.mustCst("reconcile", "--dry-run"); !strings.Contains(out, "予定アクションはありません") {
		t.Fatalf("まだ予定が残っています:\n%s", out)
	}
	// inbox も空(すべて自動で流れた)。
	if out := f.mustCst("inbox"); !strings.Contains(out, "判断待ちはありません") {
		t.Fatalf("inbox が空ではありません:\n%s", out)
	}

	// metrics: 起票 → done のリードタイムとゲート待ちが git 履歴+run 記録から復元できる。
	var metrics MetricsResult
	if err := json.Unmarshal([]byte(f.mustCst("metrics", "--json")), &metrics); err != nil {
		t.Fatalf("metrics --json を読めません: %v", err)
	}
	if len(metrics.Requests) != 2 {
		t.Fatalf("metrics.requests: %+v", metrics.Requests)
	}
	var metric RequestMetric
	for _, candidate := range metrics.Requests {
		if candidate.ID == "T-000001" {
			metric = candidate
		}
	}
	if metric.CreatedAt == "" || metric.ApprovedAt == "" || metric.StartedAt == "" || metric.DoneAt == "" {
		t.Fatalf("遷移時刻が復元できていません: %+v", metric)
	}
	if metric.LeadTimeSeconds == nil || metric.ApproveWaitSeconds == nil || metric.AcceptWaitSeconds == nil {
		t.Fatalf("リードタイム / ゲート待ちが出ていません: %+v", metric)
	}
	if metrics.RunsByKind["succeeded"] != 1 {
		t.Fatalf("run 集計: %+v", metrics.RunsByKind)
	}

	// run へ渡した契約は frontmatter 抜きの本文(受入条件を含む)であること。
	passed, err := os.ReadFile(filepath.Join(f.home, "state", "contracts", "T-000001.md"))
	if err != nil {
		t.Fatalf("整形済み契約がありません: %v", err)
	}
	for _, fragment := range []string{"T-000001: worked.txt を追加する", "## 受入条件", "worked.txt が存在すること"} {
		if !strings.Contains(string(passed), fragment) {
			t.Fatalf("契約に %q が無い:\n%s", fragment, passed)
		}
	}
	if strings.Contains(string(passed), "---\nid:") {
		t.Fatalf("契約に frontmatter が残っています:\n%s", passed)
	}
}

func TestAgentReviewPassToAutomaticSubmit(t *testing.T) {
	f := newFixture(t, verifyChecksWorked())
	f.writeReviewerProfile("review-pass")
	f.track("new", "--title", "B review pass", "--project", "demo", "--level", "B")
	f.track("approve", "T-000001")

	for pass := 0; pass < 12; pass++ {
		out := f.mustCst("reconcile", "--once")
		if strings.Contains(out, "失敗: ") {
			t.Fatalf("reconcile が失敗しました(pass %d):\n%s", pass, out)
		}
		f.waitForRuns(90 * time.Second)
		changes := f.changesJSON()
		if len(changes) == 1 && changes[0].Status == "merged" {
			break
		}
	}
	changes := f.changesJSON()
	if len(changes) != 1 || changes[0].Status != "merged" {
		t.Fatalf("B Change が agent pass で自動 submit されません: %+v", changes)
	}
	if len(changes[0].Reviews) != 1 || changes[0].Reviews[0].Kind != "agent" ||
		changes[0].Reviews[0].Verdict != "pass" {
		t.Fatalf("agent review 記録: %+v", changes[0].Reviews)
	}
}

func TestAgentReviewNeedsFixResumeNewPatchsetAndRereview(t *testing.T) {
	f := newFixture(t, "exit 0")
	f.write(filepath.Join(f.home, "profiles", "auto.json"), mustJSON(map[string]any{
		"adapter": "command", "command": []string{helperBinary, "cycle", "{workspace}"},
		"env_allowlist": []string{}, "mcp_servers": map[string]any{}, "knowledge": nil,
	}))
	f.write(filepath.Join(f.home, "profiles", "reviewer.json"), mustJSON(map[string]any{
		"adapter": "command", "command": []string{helperBinary, "review-cycle", "{workspace}"},
		"env_allowlist": []string{}, "mcp_servers": map[string]any{}, "knowledge": nil,
		"sandbox": "read-only",
	}))
	f.track("new", "--title", "review cycle", "--project", "demo", "--level", "B")
	f.track("approve", "T-000001")

	for pass := 0; pass < 20; pass++ {
		out := f.mustCst("reconcile", "--once")
		if strings.Contains(out, "失敗: ") {
			t.Fatalf("reconcile が失敗しました(pass %d):\n%s", pass, out)
		}
		f.waitForRuns(90 * time.Second)
		changes := f.changesJSON()
		if len(changes) == 1 && changes[0].Status == "merged" {
			break
		}
	}
	changes := f.changesJSON()
	if len(changes) != 1 || changes[0].Status != "merged" {
		t.Fatalf("review loop 後に merged ではありません: %+v", changes)
	}
	reviews := changes[0].Reviews
	if len(reviews) != 2 || reviews[0].Ps != 1 || reviews[0].Verdict != "needs_fix" ||
		reviews[1].Ps != 2 || reviews[1].Verdict != "pass" {
		t.Fatalf("ps ごとのレビュー往復: %+v", reviews)
	}
	detail := f.mustRun(runnerBinary, "--home", f.home, "show", f.requestJSON("T-000001").Links.Runs[0], "--json")
	if !strings.Contains(detail, `"resumes"`) || !strings.Contains(detail, `"attempt": 1`) {
		t.Fatalf("元実装 run に resume 履歴がありません: %s", detail)
	}
	raw, err := os.ReadFile(filepath.Join(f.repo, "worked.txt"))
	if err != nil || string(raw) != "v2\n" {
		t.Fatalf("修正成果が submit されていません: %q / %v", raw, err)
	}
}

func TestReviewConditionsAndEscalationClassifications(t *testing.T) {
	t.Run("C excluded and self review blocked", func(t *testing.T) {
		f := newFixture(t, "exit 0")
		f.writeReviewerProfile("review-pass")
		f.track("new", "--title", "C no review", "--project", "demo", "--level", "C")
		f.track("approve", "T-000001")
		f.track("start", "T-000001")
		f.leaseChange("T-000001", "C", true, false)
		f.fabricateRun(fakeRun{
			id: "run-20260101000100-0100", status: "succeeded", task: "T-000001",
			workspace: filepath.Join(f.home, "missing"), session: "session-c",
		})
		if out := f.mustCst("reconcile", "--dry-run"); strings.Contains(out, "[9]") {
			t.Fatalf("C 級で review が起動予定です:\n%s", out)
		}

		f.track("new", "--title", "self review", "--project", "demo", "--level", "B")
		f.track("approve", "T-000002")
		f.track("start", "T-000002")
		f.leaseChange("T-000002", "B", true, false)
		f.fabricateRun(fakeRun{
			id: "run-20260101000101-0101", status: "succeeded", task: "T-000002",
			workspace: filepath.Join(f.home, "missing2"), session: "session-b",
		})
		configPath := filepath.Join(f.home, "config.json")
		var config map[string]any
		raw, _ := os.ReadFile(configPath)
		if err := json.Unmarshal(raw, &config); err != nil {
			t.Fatal(err)
		}
		config["profiles"] = map[string]any{"demo": map[string]string{"default": "auto", "reviewer": "auto"}}
		f.write(configPath, mustJSON(config))
		if out := f.mustCst("reconcile", "--dry-run"); strings.Contains(out, "[9] repo:CH-000002") {
			t.Fatalf("自己レビューが遮断されていません:\n%s", out)
		}
	})

	t.Run("round limit and missing session", func(t *testing.T) {
		f := newFixture(t, "exit 0")
		f.track("new", "--title", "stuck review", "--project", "demo", "--level", "B")
		f.track("approve", "T-000001")
		f.track("start", "T-000001")
		id := f.leaseChange("T-000001", "B", true, false)
		f.fabricateRun(fakeRun{
			id: "run-20260101000110-0110", status: "succeeded", task: "T-000001",
			workspace: filepath.Join(f.home, "missing"),
		})
		f.forge("change", "review", id, "--verdict", "needs_fix", "--by", "reviewer", "--kind", "agent")
		var inbox InboxResult
		if err := json.Unmarshal([]byte(f.mustCst("inbox", "--json")), &inbox); err != nil {
			t.Fatal(err)
		}
		if !hasInboxKind(inbox, KindReviewUnable) {
			t.Fatalf("レビュー修正不能がありません: %+v", inbox.Items)
		}
		f.forge("change", "review", id, "--verdict", "needs_fix", "--by", "reviewer", "--kind", "agent")
		if err := json.Unmarshal([]byte(f.mustCst("inbox", "--json")), &inbox); err != nil {
			t.Fatal(err)
		}
		if !hasInboxKind(inbox, KindReviewStuck) {
			t.Fatalf("レビュー膠着がありません: %+v", inbox.Items)
		}
		if out := f.mustCst("reconcile", "--dry-run"); !strings.Contains(out, "[11]") {
			t.Fatalf("行 11 が dry-run にありません:\n%s", out)
		}
	})

	t.Run("needs fix schedules original run resume", func(t *testing.T) {
		f := newFixture(t, "exit 0")
		f.track("new", "--title", "resume review", "--project", "demo", "--level", "B")
		f.track("approve", "T-000001")
		f.track("start", "T-000001")
		id := f.leaseChange("T-000001", "B", true, false)
		f.fabricateRun(fakeRun{
			id: "run-20260101000120-0120", status: "succeeded", task: "T-000001",
			workspace: filepath.Join(f.home, "missing"), session: "session-resume",
		})
		f.forge("change", "review", id, "--verdict", "needs_fix", "--by", "reviewer", "--kind", "agent")
		out := f.normalize(f.mustCst("reconcile", "--dry-run"))
		for _, want := range []string{
			"[10] repo:CH-000001 レビュー所見を元の実装 run へ追送する",
			"runner --home <HOME> resume run-20260101000120-0120 --input <HOME>/state/review-notes/repo-CH-000001-ps1.md",
		} {
			if !strings.Contains(out, want) {
				t.Fatalf("行 10 の予定 %q がありません:\n%s", want, out)
			}
		}
	})
}

func hasInboxKind(result InboxResult, kind string) bool {
	for _, item := range result.Items {
		if item.Kind == kind {
			return true
		}
	}
	return false
}

func TestReconcileContractIncludesDependencyAttention(t *testing.T) {
	f := newFixture(t, "exit 0")

	upstreams := []struct {
		title, attention, runID string
	}{
		{"親依頼", "親の移行手順を先に適用する", "run-20260101000020-0020"},         // T-000001
		{"先行依頼", "先行依頼で追加した API を再利用する", "run-20260101000021-0021"}, // T-000002
		{"注意なしの先行依頼", "なし", "run-20260101000022-0022"},              // T-000003
	}
	for index, upstream := range upstreams {
		id := fmt.Sprintf("T-%06d", index+1)
		f.track("new", "--title", upstream.title, "--project", "demo", "--level", "C")
		f.track("approve", id)
		f.track("start", id)
		f.track("accept", id)
		f.fabricateRun(fakeRun{
			id: upstream.runID, status: "succeeded", task: id,
			sections: map[string]string{"次への注意": upstream.attention},
		})
		f.track("link", id, "--run", upstream.runID)
	}

	f.track("new", "--title", "依存付き依頼", "--project", "demo", "--level", "C") // T-000004
	f.track("link", "T-000004", "--parent", "T-000001")
	f.track("link", "T-000004", "--depends-on", "T-000002")
	f.track("link", "T-000004", "--depends-on", "T-000003")
	f.track("approve", "T-000004")

	if out := f.mustCst("reconcile", "--once"); strings.Contains(out, "失敗: ") {
		t.Fatalf("reconcile が失敗しました:\n%s", out)
	}
	contractPath := filepath.Join(f.home, "state", "contracts", "T-000004.md")
	raw, err := os.ReadFile(contractPath)
	if err != nil {
		t.Fatalf("依存付き依頼の契約を読めません: %v", err)
	}
	contract := string(raw)
	for _, want := range []string{
		"## 依存元からの注意",
		"### T-000001: 親依頼",
		"親の移行手順を先に適用する",
		"### T-000002: 先行依頼",
		"先行依頼で追加した API を再利用する",
	} {
		if !strings.Contains(contract, want) {
			t.Fatalf("依存元の注意 %q が契約にありません:\n%s", want, contract)
		}
	}
	if strings.Count(contract, "## 依存元からの注意") != 1 {
		t.Fatalf("依存元の注意見出しが重複しています:\n%s", contract)
	}
	if strings.Contains(contract, "T-000003: 注意なしの先行依頼") {
		t.Fatalf("「なし」だけの注意が契約に添付されています:\n%s", contract)
	}
}

// --- 系列 3: inbox 5 分類 / serve なし全操作 / tolerant / worker 遮断 --------

func TestInboxFiveKinds(t *testing.T) {
	f := goldenFixture(t)

	var result InboxResult
	if err := json.Unmarshal([]byte(f.mustCst("inbox", "--json")), &result); err != nil {
		t.Fatalf("inbox --json を読めません: %v", err)
	}
	byKind := map[string][]InboxItem{}
	for _, item := range result.Items {
		byKind[item.Kind] = append(byKind[item.Kind], item)
	}
	for _, kind := range []string{KindApproveWait, KindSubmitWait, KindBlocked, KindAcceptWait, KindAttention} {
		if len(byKind[kind]) == 0 {
			t.Fatalf("分類 %s が導出されていません: %+v", kind, result.Items)
		}
	}
	if got := byKind[KindApproveWait][0]; got.Ref != "T-000002" || got.Command != "cst approve T-000002" {
		t.Fatalf("実行承認待ち: %+v", got)
	}
	if got := byKind[KindSubmitWait][0]; got.Ref != "repo:CH-000005" ||
		got.Command != "cst review repo:CH-000005 --verdict pass --by <name> --kind operator" ||
		got.Action != "review" || got.ReviewKind != "operator" {
		t.Fatalf("submit 待ち: %+v", got)
	}
	blocked := byKind[KindBlocked][0]
	if blocked.Ref != "run-20260101000003-0003" || len(blocked.Choices) != 2 {
		t.Fatalf("blocked: %+v", blocked)
	}
	if !strings.HasPrefix(blocked.Command, "cst resolve run-20260101000003-0003") {
		t.Fatalf("blocked の次の一手: %s", blocked.Command)
	}
	if got := byKind[KindAcceptWait][0]; got.Ref != "T-000008" || got.Command != "cst accept T-000008" {
		t.Fatalf("受入待ち: %+v", got)
	}
	kinds := map[string]bool{}
	for _, item := range byKind[KindAttention] {
		kinds[item.Ref] = true
		if !strings.Contains(item.Detail, "参照先が見つかりません") && !strings.Contains(item.Detail, "設定不足") {
			t.Fatalf("要確認の内容: %+v", item)
		}
	}
	if !kinds["T-000002"] || !kinds["T-000003"] {
		t.Fatalf("宙ぶらりん(T-000002)と設定不足(T-000003)が要確認に出ていません: %+v", byKind[KindAttention])
	}
	// 自動で受け入れられる T-000007 は判断待ちに出ない(照合表の裏面であること)。
	for _, item := range result.Items {
		if item.Ref == "T-000007" {
			t.Fatalf("自動受入できる依頼が inbox に出ています: %+v", item)
		}
	}
	// 各項目に必ず「次に打つべきコマンド」が付く。
	for _, item := range result.Items {
		if strings.TrimSpace(item.Command) == "" {
			t.Fatalf("次の一手が無い項目: %+v", item)
		}
	}
	// 人間向け表示にも 5 分類の見出しが出る。
	text := f.mustCst("inbox")
	for _, label := range []string{"実行承認待ち", "submit 待ち", "blocked", "受入待ち", "要確認"} {
		if !strings.Contains(text, label) {
			t.Fatalf("inbox の表示に %q が無い:\n%s", label, text)
		}
	}
}

// serve(C6)なしで、読みも承認系も収穫分流もすべて CLI で操作できること。
func TestAllOperationsWithoutServe(t *testing.T) {
	f := goldenFixture(t)

	// 読み
	for _, args := range [][]string{
		{"inbox"}, {"inbox", "--json"},
		{"status"}, {"status", "--json"}, {"status", "--project", "demo"},
		{"metrics"}, {"metrics", "--json"},
		{"show", "T-000007"}, {"show", "demo:CH-000001", "--json"}, {"show", "run-20260101000003-0003"},
	} {
		if code, stdout, stderr := f.cst(args...); code != 0 {
			t.Fatalf("cst %v が失敗しました(exit %d): %s%s", args, code, stdout, stderr)
		}
	}

	// 承認系(human / operator の動詞)
	f.mustCst("approve", "T-000002")
	if f.requestJSON("T-000002").Status != "ready" {
		t.Fatalf("approve が効いていません")
	}
	// 水準 A は agent pass 後の operator pass が submit の前提
	// (cst review は forge change review への 1:1 中継)。
	f.mustCst("review", "demo:CH-000005", "--verdict", "pass", "--by", "tester", "--kind", "operator")
	reviewed := false
	for _, change := range f.changesJSON() {
		if change.ID == "CH-000005" {
			for _, review := range change.Reviews {
				if review.Verdict == "pass" && review.By == "tester" && review.Kind == "operator" {
					reviewed = true
				}
			}
		}
	}
	if !reviewed {
		t.Fatalf("review が記録されていません: %+v", f.changesJSON())
	}
	f.mustCst("submit", "demo:CH-000005")
	found := false
	for _, change := range f.changesJSON() {
		if change.ID == "CH-000005" && change.Status == "merged" {
			found = true
		}
	}
	if !found {
		t.Fatalf("submit が効いていません")
	}
	f.mustCst("accept", "T-000010")
	if f.requestJSON("T-000010").Status != "done" {
		t.Fatalf("accept が効いていません")
	}
	f.mustCst("cancel", "T-000009")
	if f.requestJSON("T-000009").Status != "cancelled" {
		t.Fatalf("cancel が効いていません")
	}

	// resolve は選択肢の提示 → 番号指定で runner resume へ展開する。
	listing := f.mustCst("resolve", "run-20260101000003-0003")
	if !strings.Contains(listing, "1) 選択肢A") || !strings.Contains(listing, "2) 選択肢B") {
		t.Fatalf("選択肢の提示: %s", listing)
	}
	code, _, stderr := f.cst("resolve", "run-20260101000003-0003", "--choice", "1")
	// session id を持たない fixture の run なので runner は resume を拒否する(中継の終了コードがそのまま出る)。
	if code == 0 {
		t.Fatalf("session id の無い run が resume できてしまいました")
	}
	if !strings.Contains(stderr, "session id") {
		t.Fatalf("resume の拒否理由が中継されていません: %s", stderr)
	}
	body, err := os.ReadFile(filepath.Join(f.home, "state", "resume", "run-20260101000003-0003.md"))
	if err != nil || !strings.Contains(string(body), "選択肢A") {
		t.Fatalf("選択肢を展開した追送が書かれていません: %v %s", err, body)
	}
	// 選択肢の範囲外は拒否。
	if code, _, _ := f.cst("resolve", "run-20260101000003-0003", "--choice", "9"); code != 1 {
		t.Fatalf("範囲外の選択肢は拒否のはず: %d", code)
	}
	// submit の保留(前提不成立)は exit 2 でそのまま持ち上がる。
	f.write(filepath.Join(f.repo, "dirty.txt"), "dirty\n")
	f.sh(f.repo, "git", "add", "-A")
	if code, _, _ := f.cst("submit", "demo:CH-000001"); code != 2 {
		t.Fatalf("前提不成立の submit は exit 2 のはず: %d", code)
	}
}

// 基底の欠如(バイナリ不在)には tolerant に「あるものだけ」で動く。
func TestTolerantWhenBinariesMissing(t *testing.T) {
	f := goldenFixture(t)
	missing := filepath.Join(f.home, "no-such-dir", "forge")
	f.writeConfig(map[string]any{
		"forge":  missing,
		"track":  trackBinary,
		"know":   knowBinary,
		"runner": runnerBinary,
	})

	var result InboxResult
	if err := json.Unmarshal([]byte(f.mustCst("inbox", "--json")), &result); err != nil {
		t.Fatalf("inbox --json を読めません: %v", err)
	}
	if len(result.Warnings) == 0 {
		t.Fatalf("forge 不在の警告がありません")
	}
	// tracker と runner の分は出る。forge 由来(submit 待ち)は出ない。
	kinds := map[string]int{}
	for _, item := range result.Items {
		kinds[item.Kind]++
	}
	if kinds[KindApproveWait] == 0 || kinds[KindBlocked] == 0 {
		t.Fatalf("あるものだけで導出できていません: %+v", result.Items)
	}
	if kinds[KindSubmitWait] != 0 {
		t.Fatalf("forge 不在なのに Change が出ています: %+v", result.Items)
	}
	// reconcile も落ちない(forge を要する行は計画から外れる)。
	out := f.mustCst("reconcile", "--dry-run")
	if strings.Contains(out, "forge -C") {
		t.Fatalf("forge 不在なのに forge の予定があります:\n%s", out)
	}
	if !strings.Contains(out, "警告:") {
		t.Fatalf("警告が出ていません:\n%s", out)
	}

	// tracker home がまだ無い(基底ゼロ)場合も読みは成功する。
	empty := newFixture(t, "exit 0")
	empty.writeConfig(map[string]any{
		"forge":  filepath.Join(empty.home, "none", "forge"),
		"track":  filepath.Join(empty.home, "none", "track"),
		"know":   filepath.Join(empty.home, "none", "know"),
		"runner": filepath.Join(empty.home, "none", "runner"),
	})
	for _, args := range [][]string{{"inbox"}, {"status"}, {"metrics"}, {"reconcile", "--dry-run"}} {
		if code, stdout, stderr := empty.cst(args...); code != 0 {
			t.Fatalf("基底ゼロで cst %v が失敗しました(exit %d): %s%s", args, code, stdout, stderr)
		}
	}
}

// --- MCP シム ---------------------------------------------------------------

type rpcOut struct {
	ID     int             `json:"id"`
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func (f *fixture) mcp(extraEnv []string, requests ...string) []rpcOut {
	f.t.Helper()
	command := exec.Command(cstBinary, "--home", f.home, "mcp")
	command.Env = append(os.Environ(), extraEnv...)
	command.Stdin = strings.NewReader(strings.Join(requests, "\n") + "\n")
	var stdout, stderr bytes.Buffer
	command.Stdout = &stdout
	command.Stderr = &stderr
	if err := command.Run(); err != nil {
		f.t.Fatalf("cst mcp が失敗しました: %v\n%s", err, stderr.String())
	}
	responses := []rpcOut{}
	for _, line := range strings.Split(strings.TrimSpace(stdout.String()), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var response rpcOut
		if err := json.Unmarshal([]byte(line), &response); err != nil {
			f.t.Fatalf("MCP の応答を読めません: %v\n%s", err, line)
		}
		responses = append(responses, response)
	}
	return responses
}

func toolNames(t *testing.T, raw json.RawMessage) []string {
	t.Helper()
	var result struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		t.Fatalf("tools/list を読めません: %v", err)
	}
	names := []string{}
	for _, tool := range result.Tools {
		names = append(names, tool.Name)
	}
	return names
}

func TestMCPOperatorTools(t *testing.T) {
	f := goldenFixture(t)

	responses := f.mcp(nil,
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"inbox","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"approve","arguments":{"id":"T-000002"}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"file_request","arguments":{"title":"MCP からの起票","project":"demo","level":"C","body":"## 目的\nMCP の検証\n"}}}`,
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"file_issue","arguments":{"repo":"demo","title":"MCP からの Issue"}}}`,
		`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"review","arguments":{"ref":"demo:CH-000005","verdict":"pass","by":"tester"}}}`,
	)
	if len(responses) != 7 {
		t.Fatalf("応答数: %d", len(responses))
	}
	names := toolNames(t, responses[1].Result)
	for _, want := range []string{"inbox", "status", "show", "approve", "submit", "accept", "resolve", "review", "file_request", "file_issue"} {
		if !containsString(names, want) {
			t.Fatalf("ツール %s がありません: %v", want, names)
		}
	}
	if responses[2].Error != nil {
		t.Fatalf("inbox: %+v", responses[2].Error)
	}
	if responses[3].Error != nil {
		t.Fatalf("approve: %+v", responses[3].Error)
	}
	if f.requestJSON("T-000002").Status != "ready" {
		t.Fatalf("MCP の approve が効いていません")
	}
	if responses[4].Error != nil {
		t.Fatalf("file_request: %+v", responses[4].Error)
	}
	created := f.requestJSON("T-000011")
	if created.Title != "MCP からの起票" || !strings.Contains(created.Body, "MCP の検証") {
		t.Fatalf("起票の内容: %+v", created)
	}
	if responses[5].Error != nil {
		t.Fatalf("file_issue: %+v", responses[5].Error)
	}
	if filed := f.requestJSON("I-000001"); filed.Kind != "issue" || !filed.Backlog || filed.Project != "demo" {
		t.Fatalf("file_issue が tracker backlog に入りません: %+v", filed)
	}
	if responses[6].Error != nil {
		t.Fatalf("review: %+v", responses[6].Error)
	}
	reviewed := false
	for _, change := range f.changesJSON() {
		if change.ID == "CH-000005" {
			for _, review := range change.Reviews {
				if review.Verdict == "pass" && review.By == "tester" {
					reviewed = true
				}
			}
		}
	}
	if !reviewed {
		t.Fatalf("MCP の review が記録されていません: %+v", f.changesJSON())
	}
}

func TestWorkerCannotUseApprovalVerbs(t *testing.T) {
	f := goldenFixture(t)

	// MCP: 承認系は tools/list に出ない・呼んでも拒否される。
	responses := f.mcp([]string{"CST_ROLE=worker"},
		`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"approve","arguments":{"id":"T-000002"}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"inbox","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"file_request","arguments":{"title":"worker の起票","project":"demo"}}}`,
	)
	names := toolNames(t, responses[0].Result)
	for _, verb := range approvalVerbs {
		if verb == "cancel" {
			continue // cancel は MCP のツールに含めていない
		}
		if containsString(names, verb) {
			t.Fatalf("worker に %s が見えています: %v", verb, names)
		}
	}
	for _, want := range []string{"inbox", "status", "show", "file_request", "file_issue"} {
		if !containsString(names, want) {
			t.Fatalf("worker から読み / 起票が見えません: %v", names)
		}
	}
	if responses[1].Error == nil {
		t.Fatalf("worker の approve が通ってしまいました")
	}
	if f.requestJSON("T-000002").Status != "draft" {
		t.Fatalf("worker の approve が状態を変えてしまいました")
	}
	if responses[2].Error != nil {
		t.Fatalf("worker は読みができるはず: %+v", responses[2].Error)
	}
	if responses[3].Error != nil {
		t.Fatalf("worker は起票ができるはず: %+v", responses[3].Error)
	}

	// CLI 側も同じ(二重防御)。
	for _, args := range [][]string{
		{"approve", "T-000002"},
		{"submit", "demo:CH-000005"},
		{"accept", "T-000008"},
		{"resolve", "run-20260101000003-0003", "--choice", "1"},
		{"cancel", "T-000002"},
		{"review", "demo:CH-000005", "--verdict", "pass", "--by", "tester"},
	} {
		code, stdout, stderr := f.cstAsWorker(args...)
		if code == 0 {
			t.Fatalf("worker が %v を実行できてしまいました: %s%s", args, stdout, stderr)
		}
		if !strings.Contains(stderr, "worker") {
			t.Fatalf("拒否理由が不明です(%v): %s", args, stderr)
		}
	}
	// 読みは worker でも通る(権限表の「読み」は 4 主体すべて ○)。
	if code, _, stderr := f.cstAsWorker("inbox"); code != 0 {
		t.Fatalf("worker の inbox が失敗しました: %s", stderr)
	}
	if f.requestJSON("T-000002").Status != "draft" {
		t.Fatalf("worker の操作で状態が変わりました")
	}
}

// --- I-0019: 成果なし succeeded --------------------------------------------

// run が succeeded・対応 worktree に変更なし・sections 全欠落のとき、inbox に「成果なし succeeded」
// として浮上し、次の一手に runner resume の導線が付くこと。reconcile はこれを勝手に進めない。
func TestInboxNoOutcomeSucceeded(t *testing.T) {
	f := newFixture(t, "exit 0")

	dir := f.forge("lease") // 何も変更しない(worktree はきれいなまま = 回収すべき成果が無い)
	f.fabricateRun(fakeRun{
		id:        "run-20260101000005-0005",
		status:    "succeeded",
		workspace: dir,
		sections:  map[string]string{}, // sections.json はあるがセクションは 1 つも抽出できていない
	})

	findItem := func(result InboxResult) *InboxItem {
		for index := range result.Items {
			if result.Items[index].Ref == "run-20260101000005-0005" {
				return &result.Items[index]
			}
		}
		return nil
	}

	var result InboxResult
	if err := json.Unmarshal([]byte(f.mustCst("inbox", "--json")), &result); err != nil {
		t.Fatalf("inbox --json を読めません: %v", err)
	}
	item := findItem(result)
	if item == nil {
		t.Fatalf("成果なし succeeded が inbox に出ていません: %+v", result.Items)
	}
	if item.Kind != KindNoOutcome {
		t.Fatalf("分類が違います: %+v", item)
	}
	if !strings.Contains(item.Command, "runner") || !strings.Contains(item.Command, "resume") || !strings.Contains(item.Command, "--input") {
		t.Fatalf("次の一手に runner resume の導線がありません: %q", item.Command)
	}
	text := f.mustCst("inbox")
	if !strings.Contains(text, "成果なし succeeded") {
		t.Fatalf("人間向け表示に見出しが無い:\n%s", text)
	}

	// reconcile は自動で進めない(人間判断)。
	if out := f.mustCst("reconcile", "--dry-run"); strings.Contains(out, "run-20260101000005-0005") {
		t.Fatalf("reconcile がこの run を勝手に扱おうとしています:\n%s", out)
	}

	// worktree 消滅パターンも同じ分類になる。
	f.mustRun(forgeBinary, "-C", f.repo, "return", dir)
	var afterReturn InboxResult
	if err := json.Unmarshal([]byte(f.mustCst("inbox", "--json")), &afterReturn); err != nil {
		t.Fatalf("inbox --json を読めません: %v", err)
	}
	if item := findItem(afterReturn); item == nil || item.Kind != KindNoOutcome {
		t.Fatalf("worktree 消滅後も成果なし succeeded のはずです: %+v", afterReturn.Items)
	}

	// I-0028: done / cancelled の Request.links.runs に紐づく run は終端済みなので除外する。
	for _, terminal := range []struct {
		id     string
		finish string
		runID  string
	}{
		{id: "T-000001", finish: "accept", runID: "run-20260101000006-0006"},
		{id: "T-000002", finish: "cancel", runID: "run-20260101000007-0007"},
	} {
		f.track("new", "--title", "終端依頼", "--project", "demo", "--level", "C")
		if terminal.finish == "accept" {
			f.track("approve", terminal.id)
			f.track("start", terminal.id)
			f.track("accept", terminal.id)
		} else {
			f.track("cancel", terminal.id)
		}
		f.fabricateRun(fakeRun{
			id: terminal.runID, status: "succeeded",
			workspace: filepath.Join(f.home, "gone-"+terminal.id), sections: map[string]string{},
		})
		f.track("link", terminal.id, "--run", terminal.runID)
	}
	var terminalResult InboxResult
	if err := json.Unmarshal([]byte(f.mustCst("inbox", "--json")), &terminalResult); err != nil {
		t.Fatalf("inbox --json を読めません: %v", err)
	}
	for _, item := range terminalResult.Items {
		if item.Ref == "run-20260101000006-0006" || item.Ref == "run-20260101000007-0007" {
			t.Fatalf("終端 Request にリンクされた成果なし run が inbox に残っています: %+v", item)
		}
	}
	if item := findItem(terminalResult); item == nil {
		t.Fatalf("未リンク run は従来どおり成果なしとして残るはずです: %+v", terminalResult.Items)
	}
}

// --- I-0022: 行 8 の実行(貸与 worktree の返却) ------------------------------

// merged な Change のブランチを checkout している貸与 worktree(.constellation/worktrees/ 配下)が
// `cst reconcile --once` で実際に返却されること(dry-run 表示は TestReconcileDryRunGolden で検証済み)。
func TestReconcileReturnsLeasedWorktrees(t *testing.T) {
	f := goldenFixture(t)

	merged3 := filepath.Join(f.repo, ".constellation", "worktrees", "c-0004") // T-000007 → CH-000003(merged・C)
	merged4 := filepath.Join(f.repo, ".constellation", "worktrees", "c-0005") // T-000008 → CH-000004(merged・A)
	for _, dir := range []string{merged3, merged4} {
		if _, err := os.Stat(dir); err != nil {
			t.Fatalf("前提の worktree がありません: %s: %v", dir, err)
		}
	}

	out := f.mustCst("reconcile", "--once")
	if strings.Contains(out, "失敗: ") {
		t.Fatalf("reconcile が失敗しました:\n%s", out)
	}
	if !strings.Contains(out, "forge -C") || !strings.Contains(out, "return ") {
		t.Fatalf("worktree の返却が実行されていません:\n%s", out)
	}
	f.waitForRuns(90 * time.Second)

	for _, dir := range []string{merged3, merged4} {
		if _, err := os.Stat(dir); err == nil {
			t.Fatalf("worktree が返却されずに残っています: %s", dir)
		}
	}
	// 主 checkout(リポジトリ本体)は貸与 worktree ではないので触られない。
	if _, err := os.Stat(f.repo); err != nil {
		t.Fatalf("主 checkout が消えました: %v", err)
	}
	// Change のメタデータ自体は生き残る(ブランチと Change 記録の返却は別物)。
	for _, id := range []string{"CH-000003", "CH-000004"} {
		found := false
		for _, change := range f.changesJSON() {
			if change.ID == id && change.Status == "merged" {
				found = true
			}
		}
		if !found {
			t.Fatalf("Change %s が merged のまま残っていません", id)
		}
	}
	// 冪等: この 2 件についてはもう worktree が無いので、行 8 の予定として再度は出ない
	// (他の依頼(T-000001 等)は golden fixture の他の行がこの 1 パスでも進むため、
	// 別の Change が新たに merged になって行 8 の対象になり得る。それ自体は正しい挙動)。
	if again := f.mustCst("reconcile", "--dry-run"); strings.Contains(again, "repo:CH-000003 ") || strings.Contains(again, "repo:CH-000004 ") {
		t.Fatalf("返却済みの Change がまだ行 8 の予定に出ています:\n%s", again)
	}
}
