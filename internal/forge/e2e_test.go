package forge

// e2e tests: a real forge.exe is built once (TestMain) and driven as a
// subprocess against real, temporary git repositories, so that the CLI
// surface itself (args, stdout/stderr, exit codes) is what's under test —
// not just the underlying Go functions. Assertions that don't have a CLI
// surface (e.g. inspecting meta.json's verify/review arrays in detail) read
// state back via git directly or via this package's own functions, exactly
// as the original TypeScript e2e suite did with its in-process helpers.
//
// Ported 1:1 from packages/forge/src/forge.e2e.test.ts on branch
// forge-issue-fixes (9 original cases + 5 added by the I-0001..I-0005 fix
// set — see design-go-migration.md).

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"constellation/internal/testutil"
)

var forgeBinary string

func TestMain(m *testing.M) {
	flag.Parse()
	if testing.Short() {
		os.Exit(m.Run())
	}
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	forgeBinary, err = testutil.BuildBinary(root, "forge", "constellation/cmd/forge")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(m.Run())
}

// ---- process helpers ----------------------------------------------------

func runForge(t *testing.T, args ...string) (stdout, stderr string, exit int) {
	t.Helper()
	if testing.Short() {
		t.Skip("short mode: process E2E")
	}
	cmd := exec.Command(forgeBinary, args...)
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	runErr := cmd.Run()
	if runErr != nil {
		if ee, ok := runErr.(*exec.ExitError); ok {
			exit = ee.ExitCode()
		} else {
			t.Fatalf("failed to run forge %v: %v", args, runErr)
		}
	}
	return outBuf.String(), errBuf.String(), exit
}

func runForgeOK(t *testing.T, args ...string) (stdout, stderr string) {
	t.Helper()
	stdout, stderr, exit := runForge(t, args...)
	if exit != 0 {
		t.Fatalf("forge %v: expected exit 0, got %d\nstdout: %s\nstderr: %s", args, exit, stdout, stderr)
	}
	return stdout, stderr
}

func sh(t *testing.T, dir, name string, args ...string) string {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	if err := cmd.Run(); err != nil {
		t.Fatalf("%s %s failed: %v\n%s", name, strings.Join(args, " "), err, errBuf.String())
	}
	return outBuf.String()
}

func initRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	sh(t, dir, "git", "init", "-b", "main")
	sh(t, dir, "git", "config", "user.name", "tester")
	sh(t, dir, "git", "config", "user.email", "tester@example.com")
	sh(t, dir, "git", "config", "core.autocrlf", "false")
	writeFileT(t, filepath.Join(dir, "README.md"), "hello\n")
	sh(t, dir, "git", "add", "-A")
	sh(t, dir, "git", "commit", "-m", "init")
	return dir
}

func writeFileT(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// writeSkillT は runner が配置する skill 相当のファイルを作る(親ディレクトリごと)。
func writeSkillT(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFileT(t, path, "placed by runner\n")
}

func agentCommit(t *testing.T, dir, message string) {
	t.Helper()
	sh(t, dir, "git", "add", "-A")
	sh(t, dir, "git", "-c", "user.name=agent", "-c", "user.email=agent@example.com", "commit", "-m", message)
}

func mustInit(t *testing.T, repo string) {
	t.Helper()
	runForgeOK(t, "-C", repo, "init")
}

// jsonArg renders s as a JSON string literal for use as a CLI value argument
// (mirrors the TS tests' JSON.stringify(command) before passing to `config
// set verify`).
func jsonArg(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func verifyGreenCmd() string { return "exit 0" }
func verifyRedCmd() string   { return "exit 1" }

func setupMarkerCmd() string { return "echo setup > setup-marker.txt" }

func setupFailCmd() string {
	if runtime.GOOS == "windows" {
		return "echo setup-failed & exit /b 1"
	}
	return "echo setup-failed; exit 1"
}

// verifyNoBrokenCmd exits 1 if broken.txt exists in the verify working
// directory, 0 otherwise — used to tell whether verify saw the leased
// worktree (dirty) or the patchset's own tree.
func verifyNoBrokenCmd() string {
	if runtime.GOOS == "windows" {
		return `if exist broken.txt (exit 1) else (exit 0)`
	}
	return `if [ -f broken.txt ]; then exit 1; else exit 0; fi`
}

func changeShowJSON(t *testing.T, repo, id string) ChangeMeta {
	t.Helper()
	stdout, _ := runForgeOK(t, "-C", repo, "change", "show", id, "--json")
	var meta ChangeMeta
	if err := json.Unmarshal([]byte(stdout), &meta); err != nil {
		t.Fatalf("change show --json produced invalid JSON: %v\n%s", err, stdout)
	}
	return meta
}

func changeShowJSONValue(t *testing.T, repo, id string) map[string]any {
	t.Helper()
	stdout, _ := runForgeOK(t, "-C", repo, "change", "show", id, "--json")
	var value map[string]any
	if err := json.Unmarshal([]byte(stdout), &value); err != nil {
		t.Fatalf("change show --json produced invalid JSON: %v\n%s", err, stdout)
	}
	return value
}

// ---- tests ----------------------------------------------------------------

func TestConfigSetRejectsInvalidValues(t *testing.T) {
	repo := initRepo(t)
	mustInit(t, repo)
	cases := [][2]string{
		{"name", `""`},
		{"default_branch", "null"},
		{"verify", "false"},
		{"setup", "false"},
		{"collect_exclude", `["ok", 1]`},
		{"submit_rules", `{"S":{"human_review":true,"verify":true}}`},
	}
	for _, c := range cases {
		key, value := c[0], c[1]
		_, stderr, exit := runForge(t, "-C", repo, "config", "set", key, value)
		if exit != 1 {
			t.Fatalf("key=%s: expected exit 1, got %d (stderr=%s)", key, exit, stderr)
		}
		if key == "submit_rules" && !strings.Contains(stderr, "forge config set submit_rules") {
			t.Fatalf("旧 submit_rules の移行案内がありません: %s", stderr)
		}
	}
	// no partial write occurred
	config, err := LoadConfig(repo)
	if err != nil {
		t.Fatal(err)
	}
	if config.Verify != nil {
		t.Fatalf("verify should remain unset, got %v", *config.Verify)
	}
}

func TestOutputTailUTF8Boundary(t *testing.T) {
	tail := OutputTail("\U0001F600"+strings.Repeat("a", 8190), "")
	want := strings.Repeat("a", 8190)
	if tail != want {
		t.Fatalf("unexpected tail (len=%d)", len(tail))
	}
	if len([]byte(tail)) != 8190 {
		t.Fatalf("expected 8190 bytes, got %d", len([]byte(tail)))
	}
	if strings.Contains(tail, "�") {
		t.Fatalf("tail must not contain U+FFFD")
	}
}

func TestLeaseRejectsSlashInBranchName(t *testing.T) {
	repo := initRepo(t)
	mustInit(t, repo)
	_, _, exit := runForge(t, "-C", repo, "lease", "--branch", "feature/test")
	if exit != 1 {
		t.Fatalf("expected exit 1, got %d", exit)
	}
}

func TestLeaseSetupCreatesMarker(t *testing.T) {
	repo := initRepo(t)
	mustInit(t, repo)
	runForgeOK(t, "-C", repo, "config", "set", "setup", jsonArg(setupMarkerCmd()))

	leaseOut, _ := runForgeOK(t, "-C", repo, "lease")
	dir := strings.TrimSpace(leaseOut)
	if _, err := os.Stat(filepath.Join(dir, "setup-marker.txt")); err != nil {
		t.Fatalf("setup marker should exist: %v", err)
	}
}

func TestLeaseSetupFailureRemovesWorktree(t *testing.T) {
	repo := initRepo(t)
	mustInit(t, repo)
	runForgeOK(t, "-C", repo, "config", "set", "setup", jsonArg(setupFailCmd()))

	_, stderr, exit := runForge(t, "-C", repo, "lease")
	if exit != 1 {
		t.Fatalf("expected setup failure exit 1, got %d (stderr=%s)", exit, stderr)
	}
	if !strings.Contains(stderr, "setup-failed") {
		t.Fatalf("setup failure should include command output: %s", stderr)
	}
	dir := filepath.Join(repo, ".constellation", "worktrees", "c-0001")
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("failed setup worktree should be removed, stat error: %v", err)
	}
	if _, registered, err := findRegisteredWorktree(repo, dir); err != nil {
		t.Fatal(err)
	} else if registered {
		t.Fatalf("failed setup worktree should not remain registered: %s", dir)
	}
}

func TestLeaseWithoutSetupStillSucceeds(t *testing.T) {
	repo := initRepo(t)
	mustInit(t, repo)

	leaseOut, _ := runForgeOK(t, "-C", repo, "lease")
	dir := strings.TrimSpace(leaseOut)
	if _, err := os.Stat(filepath.Join(dir, "README.md")); err != nil {
		t.Fatalf("lease without setup should create the worktree: %v", err)
	}
	config, err := LoadConfig(repo)
	if err != nil {
		t.Fatal(err)
	}
	if config.Setup != nil {
		t.Fatalf("setup should default to nil, got %q", *config.Setup)
	}
}

func TestCLIDashCOnlyBeforeCommand(t *testing.T) {
	repo := initRepo(t)
	mustInit(t, repo)
	runForgeOK(t, "-C", repo, "config", "set", "verify", jsonArg("global"))

	// コマンド名より後の -C はグローバル引数として解釈されない
	// (修正前は argv 全体から indexOf で拾われ、後続トークンを repo パスとして消費していた。
	//  修正後はサブコマンドの引数として渡り、未知オプションとして拒否される)
	_, _, exit := runForge(t, "change", "list", "-C", repo)
	if exit != 1 {
		t.Fatalf("expected exit 1 for trailing -C, got %d", exit)
	}
	// 先頭位置の -C は従来どおり有効
	_, _, exit = runForge(t, "-C", repo, "change", "list")
	if exit != 0 {
		t.Fatalf("expected exit 0 for leading -C, got %d", exit)
	}
}

func TestChangeNumberingRetryOnlyOnRefCollision(t *testing.T) {
	repo := initRepo(t)
	mustInit(t, repo)
	refsDir := filepath.Join(repo, ".git", "refs", "constellation")

	sh(t, repo, "git", "checkout", "-b", "feature")
	writeFileT(t, filepath.Join(repo, "feature.txt"), "feature\n")
	agentCommit(t, repo, "feature")
	sh(t, repo, "git", "checkout", "main")
	if err := os.MkdirAll(filepath.Join(refsDir, "changes", "1"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFileT(t, filepath.Join(refsDir, "changes", "1", "meta.lock"), "locked\n")
	_, stderr2, exit2 := runForge(t, "-C", repo, "change", "new", "--branch", "feature")
	if exit2 != 1 {
		t.Fatalf("expected exit 1, got %d", exit2)
	}
	if strings.Contains(stderr2, "連続衝突") {
		t.Fatalf("should not have retried to exhaustion (real ref collision only): %s", stderr2)
	}
}

func TestFullCycle(t *testing.T) {
	repo := initRepo(t)
	mustInit(t, repo)

	leaseOut, _ := runForgeOK(t, "-C", repo, "lease")
	dir := strings.TrimSpace(leaseOut)
	branch := filepath.Base(dir)
	if branch != "c-0001" {
		t.Fatalf("expected branch c-0001, got %s", branch)
	}

	// エージェントの作業: 複数 commit+除外対象+未コミット変更
	writeFileT(t, filepath.Join(dir, "feature.txt"), "x\n")
	writeFileT(t, filepath.Join(dir, "CLAUDE.md"), "orchestrator file\n")
	// runner が起動前に置く skill(claude: .claude/skills、codex: .agents/skills — I-0025)は
	// 成果物ではないので回収から外れる。
	writeSkillT(t, filepath.Join(dir, ".claude", "skills", "skill-deploy", "SKILL.md"))
	writeSkillT(t, filepath.Join(dir, ".agents", "skills", "skill-deploy", "SKILL.md"))
	writeSkillT(t, filepath.Join(dir, ".agents", "skills", "skill-deploy", "script.sh"))
	agentCommit(t, dir, "wip 1")
	writeFileT(t, filepath.Join(dir, "feature.txt"), "xy\n")
	agentCommit(t, dir, "wip 2")
	writeFileT(t, filepath.Join(dir, "feature.txt"), "xyz\n") // 未コミット

	collectOut, _ := runForgeOK(t, "-C", repo, "collect", dir, "-m", "T-000001: feature 追加")
	if !strings.Contains(collectOut, "2 件をまとめました") {
		t.Fatalf("expected resetCount 2 in %q", collectOut)
	}
	if strings.TrimSpace(sh(t, dir, "git", "rev-list", "--count", "main..HEAD")) != "1" {
		t.Fatalf("expected exactly 1 commit ahead of main")
	}
	changed := sh(t, dir, "git", "diff", "--name-only", "main..HEAD")
	if !strings.Contains(changed, "feature.txt") {
		t.Fatalf("expected feature.txt in collected diff: %s", changed)
	}
	if strings.Contains(changed, "CLAUDE.md") {
		t.Fatalf("CLAUDE.md should have been excluded: %s", changed)
	}
	for _, excluded := range []string{".claude/", ".agents/"} {
		if strings.Contains(changed, excluded) {
			t.Fatalf("%s should have been excluded from collect: %s", excluded, changed)
		}
	}
	for _, pattern := range []string{".agents", ".agents/**"} {
		if !strings.Contains(strings.Join(DefaultCollectExclude, "\n"), pattern) {
			t.Fatalf("既定の回収除外に %s が無い: %v", pattern, DefaultCollectExclude)
		}
	}

	newOut, _ := runForgeOK(t, "-C", repo, "change", "new", "--branch", branch, "--task", "T-000001", "--level", "A")
	id := strings.TrimSpace(newOut)
	if id != "CH-000001" {
		t.Fatalf("expected CH-000001, got %s", id)
	}
	meta := changeShowJSON(t, repo, id)
	if meta.Title != "T-000001: feature 追加" {
		t.Fatalf("unexpected title: %s", meta.Title)
	}

	runForgeOK(t, "-C", repo, "config", "set", "verify", jsonArg(verifyGreenCmd()))
	verifyOut, _ := runForgeOK(t, "-C", repo, "change", "verify", id)
	if !strings.Contains(verifyOut, "ps1") {
		t.Fatalf("expected ps1 in verify output: %s", verifyOut)
	}

	runForgeOK(t, "-C", repo, "change", "review", id, "--verdict", "pass", "--by", "reviewer-bot", "--kind", "agent")
	runForgeOK(t, "-C", repo, "change", "review", id, "--verdict", "pass", "--by", "operator", "--kind", "operator")

	submitOut, _ := runForgeOK(t, "-C", repo, "change", "submit", id)
	if !strings.Contains(submitOut, id) {
		t.Fatalf("unexpected submit output: %s", submitOut)
	}

	// merge commit・trailer・主 checkout への反映
	message := sh(t, repo, "git", "log", "-1", "--format=%B")
	wantTrailer := fmt.Sprintf("Change: %s:CH-000001", filepath.Base(repo))
	if !strings.Contains(message, wantTrailer) {
		t.Fatalf("expected trailer %q in merge commit message: %s", wantTrailer, message)
	}
	content, err := os.ReadFile(filepath.Join(repo, "feature.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != "xyz\n" {
		t.Fatalf("expected feature.txt=xyz, got %q", content)
	}

	// 返却(ブランチと Change 記録は残る)
	runForgeOK(t, "-C", repo, "return", dir)
	if changeShowJSON(t, repo, id).Status != "merged" {
		t.Fatalf("expected merged status after return")
	}
}

func TestHoldOnDirtyOrVerifyFailOrMissingReview(t *testing.T) {
	repo := initRepo(t)
	mustInit(t, repo)
	leaseOut, _ := runForgeOK(t, "-C", repo, "lease")
	dir := strings.TrimSpace(leaseOut)
	branch := filepath.Base(dir)
	writeFileT(t, filepath.Join(dir, "feature.txt"), "x\n")
	agentCommit(t, dir, "feat")
	runForgeOK(t, "-C", repo, "change", "new", "--branch", branch, "--level", "A")

	// verify 未実行 → 保留
	if _, _, exit := runForge(t, "-C", repo, "change", "submit", "CH-000001"); exit != 2 {
		t.Fatalf("expected hold (exit 2), got %d", exit)
	}

	// verify red → 保留
	runForgeOK(t, "-C", repo, "config", "set", "verify", jsonArg(verifyRedCmd()))
	if _, _, exit := runForge(t, "-C", repo, "change", "verify", "CH-000001"); exit != 1 {
		t.Fatalf("expected verify to fail CLI-wise (exit 1), got %d", exit)
	}
	if _, _, exit := runForge(t, "-C", repo, "change", "submit", "CH-000001"); exit != 2 {
		t.Fatalf("expected hold (exit 2) after red verify, got %d", exit)
	}

	// verify green・agent のみ → operator 不足で保留
	runForgeOK(t, "-C", repo, "config", "set", "verify", jsonArg(verifyGreenCmd()))
	runForgeOK(t, "-C", repo, "change", "verify", "CH-000001")
	runForgeOK(t, "-C", repo, "change", "review", "CH-000001", "--verdict", "pass", "--by", "reviewer-bot", "--agent")
	if _, _, exit := runForge(t, "-C", repo, "change", "submit", "CH-000001"); exit != 2 {
		t.Fatalf("expected hold (exit 2) without operator review, got %d", exit)
	}

	// operator review pass だが主 checkout dirty → 保留
	runForgeOK(t, "-C", repo, "change", "review", "CH-000001", "--verdict", "pass", "--by", "operator", "--kind", "operator")
	writeFileT(t, filepath.Join(repo, "README.md"), "dirty\n")
	if _, _, exit := runForge(t, "-C", repo, "change", "submit", "CH-000001"); exit != 2 {
		t.Fatalf("expected hold (exit 2) on dirty checkout, got %d", exit)
	}

	// 復旧すれば merged
	sh(t, repo, "git", "checkout", "--", "README.md")
	runForgeOK(t, "-C", repo, "change", "submit", "CH-000001")
	if changeShowJSON(t, repo, "CH-000001").Status != "merged" {
		t.Fatalf("expected merged status")
	}
}

func TestLevelCSubmitsWithVerifyOnly(t *testing.T) {
	repo := initRepo(t)
	mustInit(t, repo)
	leaseOut, _ := runForgeOK(t, "-C", repo, "lease")
	dir := strings.TrimSpace(leaseOut)
	branch := filepath.Base(dir)
	writeFileT(t, filepath.Join(dir, "doc.md"), "memo\n")
	agentCommit(t, dir, "doc")
	runForgeOK(t, "-C", repo, "change", "new", "--branch", branch, "--level", "C")
	runForgeOK(t, "-C", repo, "config", "set", "verify", jsonArg(verifyGreenCmd()))
	runForgeOK(t, "-C", repo, "change", "verify", "CH-000001")
	runForgeOK(t, "-C", repo, "change", "submit", "CH-000001")
	meta := changeShowJSON(t, repo, "CH-000001")
	if meta.Status != "merged" {
		t.Fatalf("expected merged status")
	}
	if len(meta.Reviews) != 0 {
		t.Fatalf("expected no reviews for level C, got %d", len(meta.Reviews))
	}
}

func TestSubmitRulesByReviewKind(t *testing.T) {
	tests := []struct {
		name          string
		level         string
		kinds         []string
		wantExit      int
		wantHoldParts []string
	}{
		{
			name: "S human alone misses operator and agent", level: "S", kinds: []string{"human"}, wantExit: 2,
			wantHoldParts: []string{"必須 review", "operator", "agent"},
		},
		{
			name: "S operator and agent still need human", level: "S", kinds: []string{"operator", "agent"}, wantExit: 2,
			wantHoldParts: []string{"必須 review", "human"},
		},
		{name: "S accepts all required kinds", level: "S", kinds: []string{"operator", "agent", "human"}, wantExit: 0},
		{
			name: "A operator still needs agent", level: "A", kinds: []string{"operator"}, wantExit: 2,
			wantHoldParts: []string{"必須 review", "agent"},
		},
		{name: "A accepts agent and operator", level: "A", kinds: []string{"agent", "operator"}, wantExit: 0},
		{name: "B accepts agent alone", level: "B", kinds: []string{"agent"}, wantExit: 0},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			repo := initRepo(t)
			mustInit(t, repo)
			leaseOut, _ := runForgeOK(t, "-C", repo, "lease")
			dir := strings.TrimSpace(leaseOut)
			branch := filepath.Base(dir)
			writeFileT(t, filepath.Join(dir, "kind.txt"), strings.Join(test.kinds, ",")+"\n")
			agentCommit(t, dir, "kind")
			runForgeOK(t, "-C", repo, "change", "new", "--branch", branch, "--level", test.level)
			runForgeOK(t, "-C", repo, "config", "set", "verify", jsonArg(verifyGreenCmd()))
			runForgeOK(t, "-C", repo, "change", "verify", "CH-000001")
			for _, kind := range test.kinds {
				runForgeOK(t, "-C", repo, "change", "review", "CH-000001",
					"--verdict", "pass", "--by", "reviewer-"+kind, "--kind", kind)
			}
			_, stderr, exit := runForge(t, "-C", repo, "change", "submit", "CH-000001")
			if exit != test.wantExit {
				t.Fatalf("submit exit=%d want=%d\nstderr=%s", exit, test.wantExit, stderr)
			}
			for _, part := range test.wantHoldParts {
				if !strings.Contains(stderr, part) {
					t.Fatalf("拒否理由に %q がありません: %s", part, stderr)
				}
			}
		})
	}
}

func TestMissingReviewKindIsToleratedAndLegacySubmitRulesAreRejected(t *testing.T) {
	defaults := defaultRules()
	if !reflect.DeepEqual(defaults.S.Require, []string{"human", "operator", "agent"}) ||
		!reflect.DeepEqual(defaults.A.Require, []string{"operator", "agent"}) ||
		!reflect.DeepEqual(defaults.B.Require, []string{"agent"}) ||
		len(defaults.C.Require) != 0 {
		t.Fatalf("submit rule defaults: %+v", defaults)
	}
	meta, err := parseChangeMeta(`{
	  "id":"CH-000001","number":1,"title":"legacy","branch":"c-1","status":"open","level":"A",
	  "reviews":[{"ps":1,"by":"old","verdict":"pass"}],"verify":[]
	}`)
	if err != nil {
		t.Fatal(err)
	}
	if got := meta.Reviews[0].Kind; got != "human" {
		t.Fatalf("legacy review kind=%q want human", got)
	}
	for _, raw := range []string{
		`{"human_review":true,"verify":true}`,
		`{"review_kinds":["operator"],"verify":true}`,
		`{"final":["human"],"verify":true}`,
		`{"checks":["agent"],"verify":true}`,
		`{"final":null,"require":[],"verify":true}`,
		`{"checks":null,"require":[],"verify":true}`,
		`{"final":["human"],"checks":[],"human_review":true,"verify":true}`,
		`{"final":["human"],"checks":[],"review_kinds":null,"verify":true}`,
		`{"final":["human"],"checks":[],"human_review":null,"verify":true}`,
	} {
		var rule SubmitRule
		err := json.Unmarshal([]byte(raw), &rule)
		if err == nil || !strings.Contains(err.Error(), "forge config set submit_rules") {
			t.Fatalf("旧 submit rule が移行案内付きで拒否されません: raw=%s err=%v", raw, err)
		}
	}
}

func TestLoadConfigRejectsNullLegacySubmitRuleKeys(t *testing.T) {
	repo := initRepo(t)
	if _, err := InitForge(repo, "test"); err != nil {
		t.Fatal(err)
	}
	for _, legacyField := range []string{"final", "checks", "review_kinds", "human_review"} {
		raw := `{
  "name":"test",
  "default_branch":"main",
  "verify":null,
  "setup":null,
  "collect_exclude":[],
  "submit_rules":{
    "S":{"require":["human"],"verify":true,"` + legacyField + `":null},
    "A":{"require":[],"verify":true},
    "B":{"require":[],"verify":true},
    "C":{"require":[],"verify":true}
  }
}`
		if err := writeRefFile(repo, ConfigRef, "config.json", raw, "test legacy config", false); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadConfig(repo); err == nil || !strings.Contains(err.Error(), "forge config set submit_rules") {
			t.Fatalf("LoadConfig accepted null legacy field %q: %v", legacyField, err)
		}
	}
}

func TestConfigSetSubmitRulesMigratesLegacyConfig(t *testing.T) {
	legacyRules := map[string]string{
		"review_kinds":      `{"review_kinds":["human"],"verify":true}`,
		"human_review":      `{"human_review":true,"verify":true}`,
		"review_kinds_null": `{"final":["human"],"checks":[],"verify":true,"review_kinds":null}`,
		"human_review_null": `{"final":["human"],"checks":[],"verify":true,"human_review":null}`,
	}
	migratedRules := SubmitRules{
		S: newSubmitRule([]string{"human", "operator", "agent"}, true),
		A: newSubmitRule([]string{"operator", "agent"}, true),
		B: newSubmitRule([]string{"agent"}, true),
		C: newSubmitRule(nil, false),
	}
	migratedRaw, err := json.Marshal(migratedRules)
	if err != nil {
		t.Fatal(err)
	}

	for name, legacySRule := range legacyRules {
		t.Run(name, func(t *testing.T) {
			repo := initRepo(t)
			mustInit(t, repo)
			leaseOut, _ := runForgeOK(t, "-C", repo, "lease")
			dir := strings.TrimSpace(leaseOut)
			branch := filepath.Base(dir)
			writeFileT(t, filepath.Join(dir, "migration.txt"), "migration\n")
			agentCommit(t, dir, "migration")
			runForgeOK(t, "-C", repo, "collect", dir, "-m", "migration collect")
			runForgeOK(t, "-C", repo, "change", "new", "--branch", branch, "--level", "C")

			legacyConfig := `{
  "name":"legacy-test",
  "default_branch":"main",
  "verify":null,
  "setup":"echo setup",
  "collect_exclude":["keep-this"],
  "submit_rules":{
    "S":` + legacySRule + `,
    "A":{"final":[],"checks":[],"verify":true},
    "B":{"final":[],"checks":[],"verify":true},
    "C":{"final":[],"checks":[],"verify":true}
  }
}`
			if err := writeRefFile(repo, ConfigRef, "config.json", legacyConfig, "test legacy config", false); err != nil {
				t.Fatal(err)
			}

			_, stderr, exit := runForge(t, "-C", repo, "change", "submit", "CH-000001")
			if exit != 1 || !strings.Contains(stderr, "forge config set submit_rules") {
				t.Fatalf("legacy config submit: exit=%d stderr=%s", exit, stderr)
			}

			if _, stderr, exit := runForge(t, "-C", repo, "config", "set", "submit_rules", string(migratedRaw)); exit != 0 {
				t.Fatalf("config migration: exit=%d stderr=%s", exit, stderr)
			}
			config, err := LoadConfig(repo)
			if err != nil {
				t.Fatalf("LoadConfig after migration: %v", err)
			}
			if config.Name != "legacy-test" || config.Setup == nil || *config.Setup != "echo setup" ||
				!reflect.DeepEqual(config.CollectExclude, []string{"keep-this"}) ||
				!reflect.DeepEqual(config.SubmitRules, migratedRules) {
				t.Fatalf("migrated config did not preserve outer fields or replace rules: %+v", config)
			}

			if _, stderr, exit := runForge(t, "-C", repo, "config", "show"); exit != 0 {
				t.Fatalf("config show after migration: exit=%d stderr=%s", exit, stderr)
			}
			if _, stderr, exit := runForge(t, "-C", repo, "change", "submit", "CH-000001"); exit != 0 {
				t.Fatalf("submit after migration: exit=%d stderr=%s", exit, stderr)
			}
		})
	}
}

func TestPatchsetImmutability(t *testing.T) {
	repo := initRepo(t)
	mustInit(t, repo)
	leaseOut, _ := runForgeOK(t, "-C", repo, "lease")
	dir := strings.TrimSpace(leaseOut)
	branch := filepath.Base(dir)
	writeFileT(t, filepath.Join(dir, "a.txt"), "v1\n")
	agentCommit(t, dir, "v1")
	runForgeOK(t, "-C", repo, "change", "new", "--branch", branch)

	diff1Before, _ := runForgeOK(t, "-C", repo, "change", "diff", "CH-000001", "--ps", "1")
	if !strings.Contains(diff1Before, "+v1") {
		t.Fatalf("expected +v1 in diff: %s", diff1Before)
	}

	// amend でブランチ履歴を書き換える(ps/1 の commit はブランチから到達不能になる)
	writeFileT(t, filepath.Join(dir, "a.txt"), "v2\n")
	sh(t, dir, "git", "add", "-A")
	sh(t, dir, "git", "-c", "user.name=agent", "-c", "user.email=agent@example.com", "commit", "--amend", "-m", "v2")

	reviewOut, _ := runForgeOK(t, "-C", repo, "change", "review", "CH-000001", "--verdict", "pass", "--by", "alice")
	if !strings.Contains(reviewOut, "ps2") {
		t.Fatalf("expected new patchset ps2 to be fixed: %s", reviewOut)
	}

	diff1After, _ := runForgeOK(t, "-C", repo, "change", "diff", "CH-000001", "--ps", "1")
	if diff1After != diff1Before {
		t.Fatalf("ps1 diff must stay unchanged")
	}
	diff2, _ := runForgeOK(t, "-C", repo, "change", "diff", "CH-000001", "--ps", "2")
	if !strings.Contains(diff2, "+v2") {
		t.Fatalf("expected +v2 in ps2 diff: %s", diff2)
	}

	// 最終 ps とブランチが一致しない状態の submit は保留
	writeFileT(t, filepath.Join(dir, "a.txt"), "v3\n")
	agentCommit(t, dir, "v3")
	runForgeOK(t, "-C", repo, "config", "set", "verify", jsonArg(verifyGreenCmd()))
	verifyOut, _ := runForgeOK(t, "-C", repo, "change", "verify", "CH-000001") // ps3 を固定して verify
	if !strings.Contains(verifyOut, "ps3") {
		t.Fatalf("expected verify to fix ps3: %s", verifyOut)
	}
	// review は ps2 のみ → A 級は agent check 不足で保留
	if _, _, exit := runForge(t, "-C", repo, "change", "submit", "CH-000001"); exit != 2 {
		t.Fatalf("expected hold (exit 2), got %d", exit)
	}
}

func TestChangeShowJSONIncludesDerivedPatchsetAndBranchTip(t *testing.T) {
	repo := initRepo(t)
	mustInit(t, repo)
	leaseOut, _ := runForgeOK(t, "-C", repo, "lease")
	dir := strings.TrimSpace(leaseOut)
	branch := filepath.Base(dir)
	writeFileT(t, filepath.Join(dir, "feature.txt"), "x\n")
	agentCommit(t, dir, "feature")
	runForgeOK(t, "-C", repo, "change", "new", "--branch", branch)

	tip := strings.TrimSpace(sh(t, repo, "git", "rev-parse", "refs/heads/"+branch))
	show := changeShowJSONValue(t, repo, "CH-000001")
	currentPS, ok := show["current_ps"].(map[string]any)
	if !ok || currentPS["ps"] != float64(1) || currentPS["sha"] != tip {
		t.Fatalf("unexpected current_ps: %#v", show["current_ps"])
	}
	if show["branch_tip"] != tip {
		t.Fatalf("unexpected branch_tip: %#v", show["branch_tip"])
	}

	listOut, _ := runForgeOK(t, "-C", repo, "change", "list", "--json")
	var list []map[string]any
	if err := json.Unmarshal([]byte(listOut), &list); err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0]["current_ps"] != nil || list[0]["branch_tip"] != nil {
		t.Fatalf("change list --json must not include derived show fields: %#v", list)
	}

	sh(t, repo, "git", "update-ref", "-d", "refs/heads/"+branch)
	if got := changeShowJSONValue(t, repo, "CH-000001")["branch_tip"]; got != nil {
		t.Fatalf("expected null branch_tip after branch deletion, got %#v", got)
	}
}

func TestVerifyUsesPatchsetTreeWhenLeasedWorktreeDirty(t *testing.T) {
	repo := initRepo(t)
	mustInit(t, repo)
	leaseOut, _ := runForgeOK(t, "-C", repo, "lease")
	dir := strings.TrimSpace(leaseOut)
	branch := filepath.Base(dir)
	writeFileT(t, filepath.Join(dir, "feature.txt"), "x\n")
	agentCommit(t, dir, "feature")
	runForgeOK(t, "-C", repo, "change", "new", "--branch", branch, "--level", "C")

	// broken.txt が存在すれば red になる verify
	runForgeOK(t, "-C", repo, "config", "set", "verify", jsonArg(verifyNoBrokenCmd()))

	// 貸与 worktree にだけ未コミットの壊れた変更を置く(ps1 の tree には含まれない)
	writeFileT(t, filepath.Join(dir, "broken.txt"), "broken\n")

	// 貸与 worktree で走れば red、ps1 の tree で走れば green
	verifyOut, _ := runForgeOK(t, "-C", repo, "change", "verify", "CH-000001")
	if !strings.Contains(verifyOut, "ps1") {
		t.Fatalf("expected ps1: %s", verifyOut)
	}

	// 汚れは worktree に残ったまま(検証は一時 worktree で行われた)
	if !strings.Contains(sh(t, dir, "git", "status", "--porcelain"), "broken.txt") {
		t.Fatalf("broken.txt should remain untouched in the leased worktree")
	}

	// 対照: 汚れを取り除けば貸与 worktree がそのまま使われ、やはり green
	if err := os.Remove(filepath.Join(dir, "broken.txt")); err != nil {
		t.Fatal(err)
	}
	verifyOut2, _ := runForgeOK(t, "-C", repo, "change", "verify", "CH-000001")
	if !strings.Contains(verifyOut2, "ps1") {
		t.Fatalf("expected ps1: %s", verifyOut2)
	}

	// 対照: 壊れた変更をコミットして ps に含めれば red になる
	writeFileT(t, filepath.Join(dir, "broken.txt"), "broken\n")
	agentCommit(t, dir, "break it")
	if _, _, exit := runForge(t, "-C", repo, "change", "verify", "CH-000001"); exit != 1 {
		t.Fatalf("expected verify red (exit 1), got %d", exit)
	}
	last := changeShowJSON(t, repo, "CH-000001").Verify
	record := last[len(last)-1]
	if record.Ps != 2 || record.Ok {
		t.Fatalf("expected ps2/red, got ps=%d ok=%v", record.Ps, record.Ok)
	}
}

func TestMergeConflictHoldsAndAbortsCleanly(t *testing.T) {
	repo := initRepo(t)
	mustInit(t, repo)
	leaseOut, _ := runForgeOK(t, "-C", repo, "lease")
	dir := strings.TrimSpace(leaseOut)
	branch := filepath.Base(dir)
	writeFileT(t, filepath.Join(dir, "README.md"), "from-branch\n")
	agentCommit(t, dir, "branch side")
	runForgeOK(t, "-C", repo, "change", "new", "--branch", branch, "--level", "C")
	runForgeOK(t, "-C", repo, "config", "set", "verify", jsonArg(verifyGreenCmd()))
	runForgeOK(t, "-C", repo, "change", "verify", "CH-000001")

	// main 側で同じファイルを書き換えて衝突させる
	writeFileT(t, filepath.Join(repo, "README.md"), "from-main\n")
	sh(t, repo, "git", "add", "-A")
	sh(t, repo, "git", "commit", "-m", "main side")

	if _, _, exit := runForge(t, "-C", repo, "change", "submit", "CH-000001"); exit != 2 {
		t.Fatalf("expected hold (exit 2) on conflict, got %d", exit)
	}
	if changeShowJSON(t, repo, "CH-000001").Status != "open" {
		t.Fatalf("Change should remain open after a conflicting submit")
	}
	// merge が abort されており主 checkout は clean
	if status := sh(t, repo, "git", "status", "--porcelain", "--untracked-files=no"); strings.TrimSpace(status) != "" {
		t.Fatalf("expected clean primary checkout after abort, got: %s", status)
	}
}

func TestAbandonEmptyCollectAndNoCommitBranchRejection(t *testing.T) {
	repo := initRepo(t)
	mustInit(t, repo)
	leaseOut, _ := runForgeOK(t, "-C", repo, "lease")
	dir := strings.TrimSpace(leaseOut)
	branch := filepath.Base(dir)

	collectOut, _ := runForgeOK(t, "-C", repo, "collect", dir)
	if !strings.Contains(collectOut, "回収する変更はありません") {
		t.Fatalf("expected 'nothing to collect' message: %s", collectOut)
	}
	if _, _, exit := runForge(t, "-C", repo, "change", "new", "--branch", branch); exit != 1 {
		t.Fatalf("expected change new to be rejected for a branch with no commits ahead, got exit %d", exit)
	}

	writeFileT(t, filepath.Join(dir, "x.txt"), "x\n")
	agentCommit(t, dir, "x")
	runForgeOK(t, "-C", repo, "change", "new", "--branch", branch)
	runForgeOK(t, "-C", repo, "change", "abandon", "CH-000001")
	if changeShowJSON(t, repo, "CH-000001").Status != "abandoned" {
		t.Fatalf("expected abandoned status")
	}
	if _, _, exit := runForge(t, "-C", repo, "change", "submit", "CH-000001"); exit != 1 {
		t.Fatalf("expected ordinary error (exit 1) submitting an abandoned Change, got %d", exit)
	}
}

func TestIssueBugCommandsAreAbsent(t *testing.T) {
	repo := initRepo(t)
	mustInit(t, repo)

	for _, command := range []string{"issue", "bug"} {
		_, stderr, exit := runForge(t, "-C", repo, command, "list")
		if exit != 1 {
			t.Fatalf("%s command exit = %d, want 1", command, exit)
		}
		if strings.Contains(stderr, "issue new") || strings.Contains(stderr, "bug ") {
			t.Fatalf("usage still advertises removed command: %s", stderr)
		}
	}
}

func TestChangeSixDigitIssuanceAndLegacyWidthMax(t *testing.T) {
	repo := initRepo(t)
	mustInit(t, repo)
	sh(t, repo, "git", "checkout", "-b", "legacy-change")
	writeFileT(t, filepath.Join(repo, "legacy.txt"), "legacy\n")
	agentCommit(t, repo, "legacy")
	tip, err := branchSha(repo, "legacy-change")
	if err != nil {
		t.Fatal(err)
	}
	legacy := &ChangeMeta{
		ID: "CH-0034", Number: 34, Title: "legacy", Branch: "legacy-change",
		Status: "open", Level: "A", Reviews: []ReviewRecord{}, Verify: []VerifyRecord{},
	}
	if err := saveChangeMeta(repo, legacy, "legacy change", true); err != nil {
		t.Fatal(err)
	}
	if _, err := Git(repo, []string{"update-ref", psRef(34, 1), tip, ""}); err != nil {
		t.Fatal(err)
	}
	if loaded, err := LoadChange(repo, "CH-34"); err != nil || loaded.ID != "CH-0034" {
		t.Fatalf("legacy Change load: %+v, %v", loaded, err)
	}
	out, _ := runForgeOK(t, "-C", repo, "change", "new", "--branch", "legacy-change")
	if strings.TrimSpace(out) != "CH-000035" {
		t.Fatalf("new Change ID = %q, want CH-000035", strings.TrimSpace(out))
	}
}

func TestCLIFullCycleExitCodes(t *testing.T) {
	repo := initRepo(t)
	mustInit(t, repo)
	leaseOut, _ := runForgeOK(t, "-C", repo, "lease")
	dir := strings.TrimSpace(leaseOut)
	branch := filepath.Base(dir)
	writeFileT(t, filepath.Join(dir, "cli.txt"), "cli\n")
	agentCommit(t, dir, "cli")

	if _, _, exit := runForge(t, "-C", repo, "collect", dir, "-m", "cli collect"); exit != 0 {
		t.Fatalf("collect: expected exit 0, got %d", exit)
	}
	if _, _, exit := runForge(t, "-C", repo, "change", "new", "--branch", branch, "--level", "C"); exit != 0 {
		t.Fatalf("change new: expected exit 0, got %d", exit)
	}
	if _, _, exit := runForge(t, "-C", repo, "change", "submit", "CH-000001"); exit != 2 {
		t.Fatalf("submit before verify: expected exit 2 (hold), got %d", exit)
	}
	if _, _, exit := runForge(t, "-C", repo, "config", "set", "verify", jsonArg(verifyGreenCmd())); exit != 0 {
		t.Fatalf("config set: expected exit 0, got %d", exit)
	}
	if _, _, exit := runForge(t, "-C", repo, "change", "verify", "CH-000001"); exit != 0 {
		t.Fatalf("verify: expected exit 0, got %d", exit)
	}
	if _, _, exit := runForge(t, "-C", repo, "change", "submit", "CH-000001"); exit != 0 {
		t.Fatalf("submit: expected exit 0, got %d", exit)
	}
	if _, _, exit := runForge(t, "-C", repo, "change", "list", "--json"); exit != 0 {
		t.Fatalf("change list --json: expected exit 0, got %d", exit)
	}
	if _, _, exit := runForge(t, "-C", repo, "unknown"); exit != 1 {
		t.Fatalf("unknown command: expected exit 1, got %d", exit)
	}

	metas, err := ListChanges(repo)
	if err != nil {
		t.Fatal(err)
	}
	if len(metas) == 0 || metas[0].Status != "merged" {
		t.Fatalf("expected first Change merged, got %+v", metas)
	}
	config, err := LoadConfig(repo)
	if err != nil {
		t.Fatal(err)
	}
	if config.Verify == nil || *config.Verify != verifyGreenCmd() {
		t.Fatalf("expected verify command persisted, got %+v", config.Verify)
	}
}
