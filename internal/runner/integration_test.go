package runner

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// T-000001: runner×store 結合 e2e。
//
// runner の knowledge 機能は `know`(internal/store の CLI)への「ソフト依存」(design-c2.md
// §実行プロファイル)。本ファイルは know を実バイナリとしてビルドし、実 store(git リポジトリ)を
// 相手に `runner start` を実プロセスとして起動して、選択マニフェストが manifest.json / input.md へ
// どう反映されるかを検証する。既存の e2e_test.go(store 無しモード)は変更しない。
//
// package runner の TestMain は e2e_test.go 側に既にあり(1 パッケージ 1 TestMain の制約)、
// know.exe はここで別途ビルドする。

// buildKnowBinary は cmd/know を一度だけビルドして know.exe のパスを返す(t は本テストファイルの
// 最上位テストの *testing.T を渡すこと。t.TempDir() の掃除に合わせてビルド成果物も消える)。
func buildKnowBinary(t *testing.T) string {
	t.Helper()
	if testing.Short() {
		t.Skip("short mode: process E2E")
	}
	return knowTestBinary
}

// buildSiblingKnowBinary は runner と同じディレクトリへ cmd/know をビルドする。
// I-0032 の実運用配置(.constellation/bin/runner + know)をそのまま再現する。
func buildSiblingKnowBinary(t *testing.T) string {
	t.Helper()
	if testing.Short() {
		t.Skip("short mode: process E2E")
	}
	return knowTestBinary
}

// runKnowBinary は know を --store 付きで実行する(internal/store/e2e_test.go の runKnow と同じ流儀)。
func runKnowBinary(t *testing.T, knowBinary, storePath string, args ...string) (string, string, int) {
	t.Helper()
	full := append([]string{"--store", storePath}, args...)
	command := exec.Command(knowBinary, full...)
	var stdout, stderr bytes.Buffer
	command.Stdout = &stdout
	command.Stderr = &stderr
	err := command.Run()
	code := 0
	if err != nil {
		exitError, ok := err.(*exec.ExitError)
		if !ok {
			t.Fatalf("know を起動できません: %v", err)
		}
		code = exitError.ExitCode()
	}
	return stdout.String(), stderr.String(), code
}

func gitInStore(t *testing.T, storePath string, args ...string) string {
	t.Helper()
	command := exec.Command("git", args...)
	command.Dir = storePath
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v が失敗しました: %v\n%s", args, err, output)
	}
	return string(output)
}

// writeStoreEntry は entries/<name>/SKILL.md を書く(internal/store/e2e_test.go の writeEntry と
// 同じ Agent Skills 準拠の形式 — I-0024)。
func writeStoreEntry(t *testing.T, storePath, name, kind, scope, inject, description, body string) {
	t.Helper()
	dir := filepath.Join(storePath, "entries", name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("エントリのディレクトリを作れません: %v", err)
	}
	lines := []string{
		"---",
		"name: " + name,
		"kind: " + kind,
		"scope: " + scope,
	}
	if inject != "" {
		lines = append(lines, "inject: "+inject)
	}
	lines = append(lines, "description: "+description, "---", "", body, "")
	content := strings.Join(lines, "\n")
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(content), 0o644); err != nil {
		t.Fatalf("SKILL.md を書けません: %v", err)
	}
}

// writeStoreAttachment は skill エントリの添付ファイルを書く(配置はディレクトリごと)。
func writeStoreAttachment(t *testing.T, storePath, name, file, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(storePath, "entries", name, file), []byte(content), 0o644); err != nil {
		t.Fatalf("添付ファイルを書けません: %v", err)
	}
}

// newKnowledgeStore は `know init` で一時 store を作り、テスト用の git identity を設定する。
func newKnowledgeStore(t *testing.T, knowBinary string) string {
	t.Helper()
	storePath := filepath.Join(t.TempDir(), "store")
	if _, stderr, code := runKnowBinary(t, knowBinary, storePath, "init"); code != 0 {
		t.Fatalf("know init が失敗しました: %s", stderr)
	}
	gitInStore(t, storePath, "config", "user.name", "integration-test")
	gitInStore(t, storePath, "config", "user.email", "integration-test@constellation.local")
	gitInStore(t, storePath, "config", "core.autocrlf", "false")
	return storePath
}

func headCommitOf(t *testing.T, storePath string) string {
	t.Helper()
	return strings.TrimSpace(gitInStore(t, storePath, "rev-parse", "HEAD"))
}

// 依頼のクエリと、それに応じて選ばれる/選ばれないエントリの組(design-c3.md §決定的選択)。
const (
	alwaysEntryName        = "ctx-overview"
	alwaysEntryDescription = "プロジェクト概要"
	alwaysEntryBodyMarker  = "ALWAYS_BODY_FULLTEXT_MARKER"

	hintAuthName        = "hint-auth"
	hintAuthDescription = "認証設計の注意点"

	hintReviewName        = "hint-review"
	hintReviewDescription = "認証まわりのレビュー観点"

	poolSecretName        = "secret-notes"
	poolSecretDescription = "認証まわりの秘匿メモ"

	knowledgeQuery = "認証"
)

// seedKnowledgeEntries は inject=always 1 件と inject を省略した検索プール 3 件を投入してコミットする。
func seedKnowledgeEntries(t *testing.T, storePath string) {
	t.Helper()
	writeStoreEntry(t, storePath, alwaysEntryName, "context", "global", "always",
		alwaysEntryDescription,
		"プロジェクト概要の本文。\n"+alwaysEntryBodyMarker+"\nここまでが常時注入されるはずの全文。")
	writeStoreEntry(t, storePath, hintAuthName, "policy", "global", "",
		hintAuthDescription, "認証設計の本文。")
	writeStoreEntry(t, storePath, hintReviewName, "skill", "global", "",
		hintReviewDescription, "レビューの本文。")
	writeStoreEntry(t, storePath, poolSecretName, "policy", "global", "",
		poolSecretDescription, "秘匿本文。")
	gitInStore(t, storePath, "add", "-A")
	gitInStore(t, storePath, "-c", "commit.gpgsign=false", "commit", "-m", "seed knowledge entries")
}

func seedProjectKnowledgeEntries(t *testing.T, storePath string) {
	t.Helper()
	writeStoreEntry(t, storePath, "project-demo", "context", "project:demo", "always",
		"demo project の知識", "DEMO_PROJECT_KNOWLEDGE")
	writeStoreEntry(t, storePath, "project-other", "context", "project:other", "always",
		"other project の知識", "OTHER_PROJECT_KNOWLEDGE")
	gitInStore(t, storePath, "add", "-A")
	gitInStore(t, storePath, "-c", "commit.gpgsign=false", "commit", "-m", "seed project knowledge entries")
}

// knowledgeProfile は adapter=command + knowledge(--store <storePath>) のプロファイルを書く。
// クエリは runner が start の --input を --query-file として自動付与する。
func knowledgeProfile(t *testing.T, env *testEnv, name, storePath string) {
	t.Helper()
	writeProfile(t, env, name, map[string]any{
		"adapter":       "command",
		"command":       []string{helperBinary, "quick"},
		"env_allowlist": []string{},
		"mcp_servers":   map[string]any{},
		"knowledge":     []string{"--store", storePath},
	})
}

// pathWithKnow は know.exe のディレクトリを先頭に足した PATH を返す(git 等、通常の PATH 解決は保つ)。
func pathWithKnow(knowBinary string) string {
	dir := filepath.Dir(knowBinary)
	current := os.Getenv("PATH")
	if current == "" {
		return dir
	}
	return dir + string(os.PathListSeparator) + current
}

func knowledgeEntryNames(entries []KnowledgeEntry) []string {
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		if name, ok := entry.stringField("name"); ok {
			names = append(names, name)
		}
	}
	return names
}

func containsOptionPair(args []string, option, value string) bool {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == option && args[i+1] == value {
			return true
		}
	}
	return false
}

func knowledgeEntryMode(entries []KnowledgeEntry, name string) string {
	for _, entry := range entries {
		if got, ok := entry.stringField("name"); ok && got == name {
			mode, _ := entry.stringField("mode")
			return mode
		}
	}
	return ""
}

// storeRelativePath は `git show <commit>:<path>` に渡す path を作る(I-0013)。
// `know select` は相対形で返すが、絶対パスで来ても store root からの相対に直す。
func TestStoreRelativePath(t *testing.T) {
	storeRoot := filepath.Join(t.TempDir(), "store")
	cases := []struct {
		path string
		want string
		ok   bool
	}{
		{"entries/ctx-overview/SKILL.md", "entries/ctx-overview/SKILL.md", true},
		{filepath.Join(storeRoot, "entries", "ctx-overview", "SKILL.md"), "entries/ctx-overview/SKILL.md", true},
		{filepath.Join(filepath.Dir(storeRoot), "outside.md"), "", false},
		{"../outside.md", "", false},
	}
	for _, testCase := range cases {
		got, ok := storeRelativePath(storeRoot, testCase.path)
		if ok != testCase.ok || got != testCase.want {
			t.Fatalf("storeRelativePath(%q) = (%q, %v), want (%q, %v)",
				testCase.path, got, ok, testCase.want, testCase.ok)
		}
	}
}

// skill の起動前ネイティブ配置(I-0025)で使うエントリ。
const (
	skillEntryName        = "skill-deploy"
	skillEntryDescription = "デプロイ手順のスキル"
	skillEntryAttachment  = "script.txt"
	skillQuery            = "デプロイ"
)

// seedSkillEntries は添付付きの skill エントリと、配置対象外の context エントリを投入する。
func seedSkillEntries(t *testing.T, storePath string) {
	t.Helper()
	writeStoreEntry(t, storePath, skillEntryName, "skill", "global", "",
		skillEntryDescription, "デプロイ手順の本文。")
	writeStoreAttachment(t, storePath, skillEntryName, skillEntryAttachment, "echo deploy\n")
	// kind != skill は配置されない(注入だけ)。
	writeStoreEntry(t, storePath, alwaysEntryName, "context", "global", "always",
		alwaysEntryDescription, "概要の本文。\n"+alwaysEntryBodyMarker)
	gitInStore(t, storePath, "add", "-A")
	gitInStore(t, storePath, "-c", "commit.gpgsign=false", "commit", "-m", "seed skill entries")
}

// skillProfile は adapter=command のプロファイルを書く。skillsDir が空なら skills_dir を書かない
// (= 配置先を持たないアダプタ)。
func skillProfile(t *testing.T, env *testEnv, name, storePath, skillsDir string, command ...string) {
	t.Helper()
	profile := map[string]any{
		"adapter":       "command",
		"command":       command,
		"env_allowlist": []string{},
		"mcp_servers":   map[string]any{},
		"knowledge":     []string{"--store", storePath, "--query", skillQuery},
	}
	if skillsDir != "" {
		profile["skills_dir"] = skillsDir
	}
	writeProfile(t, env, name, profile)
}

// I-0025: 選択マニフェストの kind=skill を run 開始前に配置し、終了時に撤去する。
func TestSkillPlacementIntegration(t *testing.T) {
	knowBinary := buildKnowBinary(t)

	// 1. 起動前に配置され(run 実行中に helper が実在を確認)、終了後に撤去されている。
	t.Run("PlacedBeforeRunAndRemovedAfterRun", func(t *testing.T) {
		env := setup(t)
		storePath := newKnowledgeStore(t, knowBinary)
		seedSkillEntries(t, storePath)

		env.path = pathWithKnow(knowBinary)
		skillProfile(t, env, "skill", storePath, ".claude/skills",
			helperBinary, "requirefile",
			"{skills_dir}/"+skillEntryName+"/SKILL.md",
			"{skills_dir}/"+skillEntryName+"/"+skillEntryAttachment)
		input := writeContract(t, env, "skill を使う依頼")

		runID, stderr := startCLI(t, env, "start", "--profile", "skill", "--input", input,
			"--workspace", env.workspace)
		if stderr != "" {
			t.Fatalf("警告が出ないはずが出た: %q", stderr)
		}
		status := mustWait(t, env, runID, 60*time.Second)
		if status.Status != StatusSucceeded {
			// helper は SKILL.md か添付が見つからなければ exit 6 で落ちる。
			t.Fatalf("status=%s exit=%v note=%v stderr=%q", status.Status, status.Exit, status.Note,
				readFileText(t, stderrPath(env.home, runID)))
		}

		manifest, err := readManifest(env.home, runID)
		if err != nil {
			t.Fatalf("manifest を読めません: %v", err)
		}
		expectedDir := filepath.Join(env.workspace, ".claude", "skills")
		if manifest.SkillsDir != expectedDir {
			t.Fatalf("manifest.skills_dir=%q, want %q", manifest.SkillsDir, expectedDir)
		}
		// 配置一覧(名前とパス)が manifest に残る。kind=skill だけが対象。
		if len(manifest.PlacedSkills) != 1 {
			t.Fatalf("配置一覧: %+v", manifest.PlacedSkills)
		}
		placed := manifest.PlacedSkills[0]
		if placed.Name != skillEntryName || placed.Path != filepath.Join(expectedDir, skillEntryName) {
			t.Fatalf("配置記録が違います: %+v", placed)
		}
		// argv の {skills_dir} は配置先に解決される。
		if !strings.Contains(strings.Join(manifest.Argv, " "), expectedDir) {
			t.Fatalf("argv に配置先が解決されていない: %v", manifest.Argv)
		}
		// 終了後は撤去されている(配置先の親ディレクトリだけが残る)。
		if _, err := os.Stat(placed.Path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("run 終了後も skill が残っています(%s): %v", placed.Path, err)
		}
	})

	// 2. 既存の同名ディレクトリは上書きせず警告してスキップし、撤去もしない。
	t.Run("ExistingDirectoryIsSkippedAndKept", func(t *testing.T) {
		env := setup(t)
		storePath := newKnowledgeStore(t, knowBinary)
		seedSkillEntries(t, storePath)

		existing := filepath.Join(env.workspace, ".claude", "skills", skillEntryName)
		if err := os.MkdirAll(existing, 0o755); err != nil {
			t.Fatalf("既存ディレクトリを作れません: %v", err)
		}
		marker := filepath.Join(existing, "marker.txt")
		if err := os.WriteFile(marker, []byte("agent が用意した skill\n"), 0o644); err != nil {
			t.Fatalf("marker を書けません: %v", err)
		}

		env.path = pathWithKnow(knowBinary)
		skillProfile(t, env, "skill-existing", storePath, ".claude/skills",
			helperBinary, "requirefile", "{skills_dir}/"+skillEntryName+"/marker.txt")
		input := writeContract(t, env, "既存 skill がある依頼")

		runID, stderr := startCLI(t, env, "start", "--profile", "skill-existing", "--input", input,
			"--workspace", env.workspace)
		if !strings.Contains(stderr, "上書きせず") || !strings.Contains(stderr, skillEntryName) {
			t.Fatalf("スキップの警告が出ていません: %q", stderr)
		}
		status := mustWait(t, env, runID, 60*time.Second)
		if status.Status != StatusSucceeded {
			t.Fatalf("status=%s note=%v", status.Status, status.Note)
		}

		manifest, err := readManifest(env.home, runID)
		if err != nil {
			t.Fatalf("manifest を読めません: %v", err)
		}
		if len(manifest.PlacedSkills) != 0 {
			t.Fatalf("スキップした分は配置記録に載らない: %+v", manifest.PlacedSkills)
		}
		if !strings.Contains(strings.Join(manifest.Warnings, "\n"), "上書きせず") {
			t.Fatalf("manifest の警告: %v", manifest.Warnings)
		}
		// 既存ディレクトリは中身も含めてそのまま(上書きも撤去もされない)。
		if got := readFileText(t, marker); !strings.Contains(got, "agent が用意した skill") {
			t.Fatalf("既存の marker が壊れています: %q", got)
		}
		if _, err := os.Stat(filepath.Join(existing, "SKILL.md")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("既存ディレクトリに上書きされています: %v", err)
		}
	})

	// 3. 配置先を持たないアダプタ(command で skills_dir 未指定)は空文字に解決して警告する。
	t.Run("MissingSkillsDirResolvesEmptyAndWarns", func(t *testing.T) {
		env := setup(t)
		storePath := newKnowledgeStore(t, knowBinary)
		seedSkillEntries(t, storePath)

		env.path = pathWithKnow(knowBinary)
		skillProfile(t, env, "skill-nodir", storePath, "",
			helperBinary, "args", "{skills_dir}")
		input := writeContract(t, env, "配置先が無い依頼")

		runID, stderr := startCLI(t, env, "start", "--profile", "skill-nodir", "--input", input,
			"--workspace", env.workspace)
		for _, fragment := range []string{"配置先がありません", "{skills_dir}"} {
			if !strings.Contains(stderr, fragment) {
				t.Fatalf("警告に %q が無い: %q", fragment, stderr)
			}
		}
		if status := mustWait(t, env, runID, 60*time.Second); status.Status != StatusSucceeded {
			t.Fatalf("status: %s", status.Status)
		}
		manifest, err := readManifest(env.home, runID)
		if err != nil {
			t.Fatalf("manifest を読めません: %v", err)
		}
		if manifest.SkillsDir != "" || len(manifest.PlacedSkills) != 0 {
			t.Fatalf("配置先が無いのに配置されている: %q %+v", manifest.SkillsDir, manifest.PlacedSkills)
		}
		// helper は受け取った引数をそのまま返す。空文字に解決されていること。
		if got := readFileText(t, outputPath(env.home, runID)); !strings.Contains(got, `[""]`) {
			t.Fatalf("{skills_dir} が空文字に解決されていない: %q", got)
		}
	})

	// 3b. cancel でも配置分は撤去される(`_exec` は木ごと殺されて後始末できないので cancel が肩代わり)。
	t.Run("CancelRemovesPlacedSkills", func(t *testing.T) {
		env := setup(t)
		storePath := newKnowledgeStore(t, knowBinary)
		seedSkillEntries(t, storePath)

		env.path = pathWithKnow(knowBinary)
		skillProfile(t, env, "skill-long", storePath, ".claude/skills", helperBinary, "long")
		input := writeContract(t, env, "止まらない依頼")

		runID, _ := startCLI(t, env, "start", "--profile", "skill-long", "--input", input,
			"--workspace", env.workspace)
		manifest, err := readManifest(env.home, runID)
		if err != nil {
			t.Fatalf("manifest を読めません: %v", err)
		}
		if len(manifest.PlacedSkills) != 1 {
			t.Fatalf("配置一覧: %+v", manifest.PlacedSkills)
		}
		placed := manifest.PlacedSkills[0].Path
		if _, err := os.Stat(placed); err != nil {
			t.Fatalf("走行中は配置されているはず(%s): %v", placed, err)
		}
		waitUntil(10*time.Second, func() bool {
			pid, err := readPid(env.home, runID)
			return err == nil && pid != 0 && isAlive(pid)
		})
		if code, _, stderr := runCLI(t, env, "cancel", runID); code != 0 {
			t.Fatalf("cancel が失敗しました(exit %d): %s", code, stderr)
		}
		if _, err := os.Stat(placed); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("cancel 後も skill が残っています(%s): %v", placed, err)
		}
	})

	// 4. workspace 未指定(cwd 実行)でも同じ規約で配置・撤去される。
	t.Run("CwdRunUsesSameConvention", func(t *testing.T) {
		env := setup(t)
		storePath := newKnowledgeStore(t, knowBinary)
		seedSkillEntries(t, storePath)

		env.path = pathWithKnow(knowBinary)
		env.cwd = filepath.Join(env.home, "cwd-workspace")
		if err := os.MkdirAll(env.cwd, 0o755); err != nil {
			t.Fatalf("cwd を作れません: %v", err)
		}
		skillProfile(t, env, "skill-cwd", storePath, ".claude/skills",
			helperBinary, "requirefile", "{skills_dir}/"+skillEntryName+"/SKILL.md")
		input := writeContract(t, env, "cwd 実行の依頼")

		runID, stderr := startCLI(t, env, "start", "--profile", "skill-cwd", "--input", input)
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
		if len(manifest.PlacedSkills) != 1 {
			t.Fatalf("配置一覧: %+v", manifest.PlacedSkills)
		}
		wantSuffix := filepath.Join(".claude", "skills", skillEntryName)
		if !strings.HasSuffix(manifest.PlacedSkills[0].Path, wantSuffix) {
			t.Fatalf("配置先が cwd 規約と違います: %s", manifest.PlacedSkills[0].Path)
		}
		if !strings.HasPrefix(manifest.PlacedSkills[0].Path, manifest.Workspace) {
			t.Fatalf("配置先が workspace(cwd)の下ではありません: %s (workspace=%s)",
				manifest.PlacedSkills[0].Path, manifest.Workspace)
		}
		if _, err := os.Stat(manifest.PlacedSkills[0].Path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("run 終了後も skill が残っています: %v", err)
		}
	})
}

func TestKnowledgeStoreIntegration(t *testing.T) {
	knowBinary := buildKnowBinary(t)

	t.Run("StartProjectScopesRealKnowSelection", func(t *testing.T) {
		env := setup(t)
		storePath := newKnowledgeStore(t, knowBinary)
		seedProjectKnowledgeEntries(t, storePath)

		env.path = pathWithKnow(knowBinary)
		knowledgeProfile(t, env, "project-scope", storePath)
		input := writeContract(t, env, "project scope の依頼")

		runID, stderr := startCLI(t, env, "start", "--profile", "project-scope", "--input", input,
			"--project", "demo", "--workspace", env.workspace)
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
		if manifest.Project == nil || *manifest.Project != "demo" {
			t.Fatalf("manifest.project: %v", manifest.Project)
		}
		if manifest.Knowledge == nil {
			t.Fatalf("knowledge が null です")
		}
		if got := manifest.Knowledge.Args; !containsOptionPair(got, "--project", "demo") ||
			!containsOptionPair(got, "--query-file", input) {
			t.Fatalf("know select の project 引数: %v", got)
		}
		names := knowledgeEntryNames(manifest.Knowledge.Entries)
		if !contains(names, "project-demo") {
			t.Fatalf("指定 project のエントリが選択されていません: %v", names)
		}
		if contains(names, "project-other") {
			t.Fatalf("他 project のエントリが混入しています: %v", names)
		}
	})

	t.Run("ProfileProjectArgumentIsNotDuplicated", func(t *testing.T) {
		env := setup(t)
		storePath := newKnowledgeStore(t, knowBinary)
		seedProjectKnowledgeEntries(t, storePath)

		env.path = pathWithKnow(knowBinary)
		writeProfile(t, env, "profile-project", map[string]any{
			"adapter":       "command",
			"command":       []string{helperBinary, "quick"},
			"env_allowlist": []string{},
			"mcp_servers":   map[string]any{},
			"knowledge": []string{
				"--store", storePath, "--query", knowledgeQuery, "--project", "demo",
			},
		})
		input := writeContract(t, env, "profile 側 project 指定の依頼")

		runID, stderr := startCLI(t, env, "start", "--profile", "profile-project", "--input", input,
			"--project", "demo", "--workspace", env.workspace)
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
		if manifest.Knowledge == nil {
			t.Fatalf("knowledge が null です")
		}
		projectOptions := 0
		for _, arg := range manifest.Knowledge.Args {
			if arg == "--project" || strings.HasPrefix(arg, "--project=") {
				projectOptions++
			}
		}
		if projectOptions != 1 {
			t.Fatalf("--project が二重付与されています: %v", manifest.Knowledge.Args)
		}
	})

	// I-0032: PATH に know が無くても runner の兄弟に know があれば knowledge を注入する。
	t.Run("SiblingKnowIsUsedWhenPATHHasNoKnow", func(t *testing.T) {
		siblingKnow := buildSiblingKnowBinary(t)
		storePath := newKnowledgeStore(t, siblingKnow)
		seedKnowledgeEntries(t, storePath)

		gitBinary, err := exec.LookPath("git")
		if err != nil {
			t.Fatalf("git を解決できません: %v", err)
		}
		pathWithoutKnow := filepath.Dir(gitBinary)
		t.Setenv("PATH", pathWithoutKnow)
		if found, err := which("know"); err != nil || found != "" {
			t.Fatalf("テストの PATH に know が存在します: %q (%v)", found, err)
		}

		env := setup(t)
		env.path = pathWithoutKnow
		knowledgeProfile(t, env, "sibling-know", storePath)
		input := writeContract(t, env, "兄弟 know を使う依頼")

		runID, stderr := startCLI(t, env, "start", "--profile", "sibling-know", "--input", input,
			"--workspace", env.workspace, "--task", "T-0032")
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
		if manifest.Knowledge == nil {
			t.Fatalf("兄弟 know があるのに manifest.knowledge が null です")
		}
	})

	// 1〜2. manifest.json に store の実コミット SHA と選択エントリ列が記録され、
	// always と検索プールが記録されること。合成された input.md の目次内容。
	t.Run("SelectedEntriesRecordedAndComposedIntoInput", func(t *testing.T) {
		env := setup(t)
		storePath := newKnowledgeStore(t, knowBinary)
		seedKnowledgeEntries(t, storePath)
		expectedCommit := headCommitOf(t, storePath)

		env.path = pathWithKnow(knowBinary)
		knowledgeProfile(t, env, "know", storePath)
		input := writeContract(t, env, knowledgeQuery+" 知識つきの依頼(結合テスト)")

		runID, stderr := startCLI(t, env, "start", "--profile", "know", "--input", input,
			"--workspace", env.workspace, "--task", "T-000001")
		if stderr != "" {
			t.Fatalf("警告が出ないはずが出た: %q", stderr)
		}
		status := mustWait(t, env, runID, 60*time.Second)
		if status.Status != StatusSucceeded {
			t.Fatalf("status: %s (note=%v)", status.Status, status.Note)
		}

		manifest, err := readManifest(env.home, runID)
		if err != nil {
			t.Fatalf("manifest を読めません: %v", err)
		}
		if len(manifest.Warnings) != 0 {
			t.Fatalf("警告が記録されているはずがない: %v", manifest.Warnings)
		}
		if manifest.Knowledge == nil {
			t.Fatalf("knowledge が null です")
		}
		if manifest.Knowledge.Commit == nil || *manifest.Knowledge.Commit != expectedCommit {
			t.Fatalf("knowledge.commit = %v, want %s", manifest.Knowledge.Commit, expectedCommit)
		}

		names := knowledgeEntryNames(manifest.Knowledge.Entries)
		for _, want := range []string{alwaysEntryName, hintAuthName, hintReviewName, poolSecretName} {
			if !contains(names, want) {
				t.Fatalf("選択エントリに %s が無い: %v", want, names)
			}
		}
		if mode := knowledgeEntryMode(manifest.Knowledge.Entries, alwaysEntryName); mode != "full" {
			t.Fatalf("always エントリの mode = %q, want full", mode)
		}
		for _, hint := range []string{hintAuthName, hintReviewName, poolSecretName} {
			if mode := knowledgeEntryMode(manifest.Knowledge.Entries, hint); mode != "hint" {
				t.Fatalf("%s の mode = %q, want hint", hint, mode)
			}
		}

		composed := readFileText(t, inputPath(env.home, runID))
		if !strings.Contains(composed, "# 知識") {
			t.Fatalf("input.md に知識見出しが無い: %q", composed)
		}
		// 目次(name: description)は always/hint を区別せず全エントリに付く
		// (internal/runner/input.go knowledgeBlock)。
		for _, fragment := range []string{
			alwaysEntryName + ": " + alwaysEntryDescription,
			hintAuthName + ": " + hintAuthDescription,
			hintReviewName + ": " + hintReviewDescription,
			poolSecretName + ": " + poolSecretDescription,
		} {
			if !strings.Contains(composed, fragment) {
				t.Fatalf("input.md の目次に %q が無い: %q", fragment, composed)
			}
		}
		// always(inject=always/mode=full)は agent の取得行動に依存せず必ず注入されるのが
		// 存在理由なので、目次だけでなく本文全文が見出し付きで入る(I-0012)。
		if !strings.Contains(composed, "### "+alwaysEntryName) {
			t.Fatalf("input.md に always エントリの見出しが無い: %q", composed)
		}
		if !strings.Contains(composed, alwaysEntryBodyMarker) {
			t.Fatalf("always エントリの本文全文が input.md に含まれていない: %q", composed)
		}
		// 検索プールから選ばれた mode=hint は目次のみで、本文は差し込まれない。
		for _, hintBody := range []string{"認証設計の本文。", "レビューの本文。", "秘匿本文。"} {
			if strings.Contains(composed, hintBody) {
				t.Fatalf("hint エントリの本文が input.md に混入している(想定外): %q", composed)
			}
		}
	})

	// 3. store を dirty にして実行した場合の警告挙動。
	// `know select` 自体は作業ツリーが dirty なら stderr に警告を書く(design-c3.md
	// §決定的選択)が、selectKnowledge()(TS 版 knowledge.ts の移植)は exitCode 0 のとき
	// その stderr を読み捨てるだけで warning を作らない。store_commit は常に HEAD を指す。
	t.Run("DirtyStoreWarningIsSwallowedPerTSPortedBehavior", func(t *testing.T) {
		env := setup(t)
		storePath := newKnowledgeStore(t, knowBinary)
		seedKnowledgeEntries(t, storePath)
		committedSHA := headCommitOf(t, storePath)
		// コミット後に未コミットの変更を作り、store を dirty にする。
		writeStoreEntry(t, storePath, alwaysEntryName, "context", "global", "always",
			alwaysEntryDescription, "コミットされていない変更後の本文。")

		env.path = pathWithKnow(knowBinary)
		knowledgeProfile(t, env, "know-dirty", storePath)
		input := writeContract(t, env, "dirty store 時の依頼")

		runID, stderr := startCLI(t, env, "start", "--profile", "know-dirty", "--input", input,
			"--workspace", env.workspace)
		if strings.Contains(stderr, "dirty") || strings.Contains(stderr, "未コミット") {
			t.Fatalf("dirty 警告が runner の stderr に漏れている(想定外の挙動変化): %q", stderr)
		}
		status := mustWait(t, env, runID, 60*time.Second)
		if status.Status != StatusSucceeded {
			t.Fatalf("status: %s", status.Status)
		}

		manifest, err := readManifest(env.home, runID)
		if err != nil {
			t.Fatalf("manifest を読めません: %v", err)
		}
		if len(manifest.Warnings) != 0 {
			t.Fatalf("dirty 警告が manifest.warnings に記録されている(想定外の挙動変化): %v", manifest.Warnings)
		}
		if manifest.Knowledge == nil || manifest.Knowledge.Commit == nil {
			t.Fatalf("knowledge/commit が記録されていない: %+v", manifest.Knowledge)
		}
		if *manifest.Knowledge.Commit != committedSHA {
			t.Fatalf("commit = %s, want HEAD(%s、dirty な作業ツリーの内容は反映されないはず)",
				*manifest.Knowledge.Commit, committedSHA)
		}
	})

	// 4. I-0013: always の本文は作業ツリーではなく store_commit のツリーから読む。
	// select 後に作業ツリーを書き換えても、注入されるのはコミット時点の本文であること
	// (manifest に記録した commit と実際に注入した本文が食い違わない)。
	t.Run("AlwaysBodyIsPinnedToStoreCommit", func(t *testing.T) {
		env := setup(t)
		storePath := newKnowledgeStore(t, knowBinary)
		seedKnowledgeEntries(t, storePath)
		committedSHA := headCommitOf(t, storePath)

		// コミットせずに作業ツリーだけ差し替える(注入されてはいけない本文)。
		const uncommittedMarker = "UNCOMMITTED_BODY_MARKER"
		writeStoreEntry(t, storePath, alwaysEntryName, "context", "global", "always",
			alwaysEntryDescription, "コミットされていない本文。\n"+uncommittedMarker)

		env.path = pathWithKnow(knowBinary)
		knowledgeProfile(t, env, "know-pinned", storePath)
		input := writeContract(t, env, "コミット固定の確認")

		runID, _ := startCLI(t, env, "start", "--profile", "know-pinned", "--input", input,
			"--workspace", env.workspace)
		status := mustWait(t, env, runID, 60*time.Second)
		if status.Status != StatusSucceeded {
			t.Fatalf("status: %s (note=%v)", status.Status, status.Note)
		}

		manifest, err := readManifest(env.home, runID)
		if err != nil {
			t.Fatalf("manifest を読めません: %v", err)
		}
		if len(manifest.Warnings) != 0 {
			t.Fatalf("警告が出るはずがない: %v", manifest.Warnings)
		}
		if manifest.Knowledge == nil || manifest.Knowledge.Commit == nil ||
			*manifest.Knowledge.Commit != committedSHA {
			t.Fatalf("knowledge.commit が HEAD(%s)でない: %+v", committedSHA, manifest.Knowledge)
		}

		composed := readFileText(t, inputPath(env.home, runID))
		if !strings.Contains(composed, alwaysEntryBodyMarker) {
			t.Fatalf("コミット時点の本文が注入されていない: %q", composed)
		}
		if strings.Contains(composed, uncommittedMarker) {
			t.Fatalf("作業ツリーの未コミット本文が注入されている(commit 固定が効いていない): %q", composed)
		}
	})

	// 5. know を PATH から外した場合は警告+注入なしで succeeded(TestKnowledgeSoftDependencyWarns
	// と同じ挙動)。ここでは「store 自体は有効に存在するが know が PATH に無い」ケースに絞った軽い確認。
	t.Run("KnowMissingFromPathStillWarnsAndSucceeds", func(t *testing.T) {
		env := setup(t)
		storePath := newKnowledgeStore(t, knowBinary)
		seedKnowledgeEntries(t, storePath)

		env.path = t.TempDir() // know 自体は実在するが PATH からは見えない
		knowledgeProfile(t, env, "know-missing", storePath)
		input := writeContract(t, env, "know 不在時の依頼")

		runID, stderr := startCLI(t, env, "start", "--profile", "know-missing", "--input", input,
			"--workspace", env.workspace)
		if !strings.Contains(stderr, "know") {
			t.Fatalf("警告が出ていません: %q", stderr)
		}
		status := mustWait(t, env, runID, 60*time.Second)
		if status.Status != StatusSucceeded {
			t.Fatalf("status: %s", status.Status)
		}
		manifest, err := readManifest(env.home, runID)
		if err != nil {
			t.Fatalf("manifest を読めません: %v", err)
		}
		if manifest.Knowledge != nil {
			t.Fatalf("knowledge は null のはず: %v", manifest.Knowledge)
		}
	})
}
