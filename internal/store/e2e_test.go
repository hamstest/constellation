package store

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"constellation/internal/testutil"
)

var (
	knowBinary string
	repoRoot   string
)

func TestMain(m *testing.M) {
	flag.Parse()
	var err error
	repoRoot, err = filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		fmt.Fprintln(os.Stderr, "resolve repository root:", err)
		os.Exit(1)
	}
	if testing.Short() {
		os.Exit(m.Run())
	}
	knowBinary, err = testutil.BuildBinary(repoRoot, "know", "constellation/cmd/know")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(m.Run())
}

type commandResult struct {
	Stdout string
	Stderr string
	Code   int
}

func runKnow(t *testing.T, storePath string, args ...string) commandResult {
	t.Helper()
	if testing.Short() {
		t.Skip("short mode: process E2E")
	}
	fullArgs := append([]string{"--store", storePath}, args...)
	command := exec.Command(knowBinary, fullArgs...)
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	command.Stdout = &stdout
	command.Stderr = &stderr
	err := command.Run()
	code := 0
	if err != nil {
		var exitError *exec.ExitError
		if !errors.As(err, &exitError) {
			t.Fatalf("run know %v: %v", args, err)
		}
		code = exitError.ExitCode()
	}
	return commandResult{Stdout: stdout.String(), Stderr: stderr.String(), Code: code}
}

func testTempDir(t *testing.T, prefix string) string {
	t.Helper()
	base := filepath.Join(repoRoot, ".gotmp")
	if err := os.MkdirAll(base, 0o755); err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp(base, prefix)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Errorf("remove temp directory %s: %v", dir, err)
		}
	})
	return dir
}

func initStoreRepo(t *testing.T) string {
	t.Helper()
	storePath := testTempDir(t, "know-e2e-")
	result := runKnow(t, storePath, "init")
	if result.Code != 0 {
		t.Fatalf("know init exit=%d stderr=%q", result.Code, result.Stderr)
	}
	expected := "know init: " + storePath + "\n"
	if result.Stdout != expected || result.Stderr != "" {
		t.Fatalf("know init stdout=%q stderr=%q, want stdout=%q", result.Stdout, result.Stderr, expected)
	}
	gitCommand(t, storePath, "config", "user.name", "tester")
	gitCommand(t, storePath, "config", "user.email", "tester@example.com")
	gitCommand(t, storePath, "config", "core.autocrlf", "false")
	return storePath
}

func gitCommand(t *testing.T, dir string, args ...string) string {
	t.Helper()
	command := exec.Command("git", args...)
	command.Dir = dir
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, output)
	}
	return string(output)
}

func writeEntry(
	t *testing.T,
	storePath, name, kind, scope, inject, tags, description, body string,
) {
	t.Helper()
	dir := filepath.Join(storePath, "entries", name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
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
	if tags != "" {
		lines = append(lines, "tags: "+tags)
	}
	lines = append(lines, "description: "+description, "---", "", body, "")
	if err := os.WriteFile(filepath.Join(dir, EntryFileName), []byte(strings.Join(lines, "\n")), 0o666); err != nil {
		t.Fatal(err)
	}
}

func commitAll(t *testing.T, storePath, message string) {
	t.Helper()
	gitCommand(t, storePath, "add", "-A")
	gitCommand(t, storePath, "-c", "commit.gpgsign=false", "commit", "-m", message)
}

// e2e series 1: design-c3.md §e2e 1.
func TestStoreE2EInitLint(t *testing.T) {
	storePath := initStoreRepo(t)
	writeEntry(t, storePath, "ctx-a", "context", "global", "always", "[a, b]", "コンテキストA", "本文A")
	writeEntry(t, storePath, "skill-b", "skill", "global", "", "b, c", "スキルB", "本文B")
	writeEntry(t, storePath, "policy-c", "policy", "global", "", "c", "ポリシーC", "本文C")
	commitAll(t, storePath, "add 3 entries")

	green := runKnow(t, storePath, "lint")
	if green.Code != 0 || green.Stdout != "lint green\n" || green.Stderr != "" {
		t.Fatalf("lint green: code=%d stdout=%q stderr=%q", green.Code, green.Stdout, green.Stderr)
	}

	writeEntry(t, storePath, "skill-b", "skill", "global", "hint", "b, c", "スキルB", "本文B")
	writeEntry(t, storePath, "policy-c", "policy", "global", "on-demand", "c", "ポリシーC", "本文C")
	retired := runKnow(t, storePath, "lint")
	if retired.Code != 1 || retired.Stdout != "" ||
		!strings.Contains(retired.Stderr, "skill-b: inject=hint は使用できません") ||
		!strings.Contains(retired.Stderr, "policy-c: inject=on-demand は使用できません") {
		t.Fatalf("旧 inject 語彙の lint: code=%d stdout=%q stderr=%q",
			retired.Code, retired.Stdout, retired.Stderr)
	}
	if selected := runKnow(t, storePath, "select", "--query", "スキル"); selected.Code != 1 ||
		!strings.Contains(selected.Stderr, "は使用できません") {
		t.Fatalf("旧 inject 語彙の select: code=%d stdout=%q stderr=%q",
			selected.Code, selected.Stdout, selected.Stderr)
	}

	writeEntry(t, storePath, "skill-b", "skill", "global", "", "b, c", "スキルB", "本文B")
	writeEntry(t, storePath, "policy-c", "policy", "global", "", "c", "ポリシーC", "本文C")
	writeEntry(t, storePath, "bad-entry", "invalid-kind", "global", "always", "", "不正", "本文")
	red := runKnow(t, storePath, "lint")
	if red.Code != 1 {
		t.Fatalf("lint red exit=%d, want 1; stdout=%q stderr=%q", red.Code, red.Stdout, red.Stderr)
	}
	if red.Stdout != "" ||
		!strings.Contains(red.Stderr, "bad-entry: kind が不正です(invalid-kind)") ||
		!strings.Contains(red.Stderr, "lint red: 1 件のエラー") {
		t.Fatalf("lint red stdout=%q stderr=%q", red.Stdout, red.Stderr)
	}
}

// e2e series 1b(I-0024): エントリ形式が Agent Skills 準拠であること。
//
// 保管形式=配布形式なので、store に置かれるファイル名は `SKILL.md` で、frontmatter は
// Agent Skills の name / description を持ち、独自キー(kind/scope/inject/tags)が同居しても
// 単純な `key: value` 行だけで構成される(YAML の入れ子・複数行を使わない)。
func TestStoreE2EAgentSkillsEntryFormat(t *testing.T) {
	storePath := initStoreRepo(t)
	writeEntry(t, storePath, "skill-deploy", "skill", "global", "", "[deploy, ops]", "デプロイ手順", "本文")
	commitAll(t, storePath, "add skill-deploy")

	entryDir := filepath.Join(storePath, "entries", "skill-deploy")
	if _, err := os.Stat(filepath.Join(entryDir, "SKILL.md")); err != nil {
		t.Fatalf("エントリは SKILL.md で保管される: %v", err)
	}
	if _, err := os.Stat(filepath.Join(entryDir, "entry.md")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("旧形式の entry.md は書かれない: %v", err)
	}

	raw, err := os.ReadFile(filepath.Join(entryDir, "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n")
	if len(lines) == 0 || lines[0] != "---" {
		t.Fatalf("先頭が frontmatter の区切りではありません: %q", string(raw))
	}
	var keys []string
	simpleKeyValue := regexp.MustCompile(`^[a-z][a-z0-9_-]*: \S.*$`)
	closed := false
	for _, line := range lines[1:] {
		if line == "---" {
			closed = true
			break
		}
		if !simpleKeyValue.MatchString(line) {
			t.Fatalf("frontmatter が単純な key: value 形式ではありません: %q", line)
		}
		keys = append(keys, strings.SplitN(line, ":", 2)[0])
	}
	if !closed {
		t.Fatalf("frontmatter が閉じていません: %q", string(raw))
	}
	// Agent Skills の必須キー。name が先頭に来ることまで固定する(独自キーの同居は許す)。
	if len(keys) == 0 || keys[0] != "name" {
		t.Fatalf("frontmatter の先頭キーが name ではありません: %v", keys)
	}
	for _, required := range []string{"name", "description"} {
		found := false
		for _, key := range keys {
			if key == required {
				found = true
			}
		}
		if !found {
			t.Fatalf("Agent Skills の必須キー %s がありません: %v", required, keys)
		}
	}
	for _, own := range []string{"kind", "scope", "tags"} {
		found := false
		for _, key := range keys {
			if key == own {
				found = true
			}
		}
		if !found {
			t.Fatalf("独自キー %s が同居していません: %v", own, keys)
		}
	}
	for _, key := range keys {
		if key == "inject" {
			t.Fatalf("検索プールの inject は省略する必要があります: %v", keys)
		}
	}

	// SKILL.md でも lint は通り、name とディレクトリ名の一致検査が生きていること。
	if green := runKnow(t, storePath, "lint"); green.Code != 0 || green.Stdout != "lint green\n" {
		t.Fatalf("lint green: code=%d stdout=%q stderr=%q", green.Code, green.Stdout, green.Stderr)
	}
	// select が返す path も SKILL.md を指す。
	result := runKnow(t, storePath, "select", "--query", "デプロイ 手順", "--json")
	if result.Code != 0 {
		t.Fatalf("select: code=%d stderr=%q", result.Code, result.Stderr)
	}
	var manifest SelectManifest
	if err := json.Unmarshal([]byte(result.Stdout), &manifest); err != nil {
		t.Fatal(err)
	}
	if len(manifest.Entries) != 1 || manifest.Entries[0].Path != "entries/skill-deploy/SKILL.md" {
		t.Fatalf("select の path が SKILL.md を指していません: %+v", manifest.Entries)
	}

	// name とディレクトリ名の不一致は SKILL.md でも lint red。
	mismatch := filepath.Join(storePath, "entries", "skill-misnamed")
	if err := os.MkdirAll(mismatch, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mismatch, "SKILL.md"), []byte(
		"---\nname: other-name\nkind: skill\nscope: global\ndescription: 別名\n---\n\n本文\n",
	), 0o666); err != nil {
		t.Fatal(err)
	}
	red := runKnow(t, storePath, "lint")
	if red.Code != 1 || !strings.Contains(red.Stderr, "name(other-name) がディレクトリ名と一致しません") {
		t.Fatalf("name 不一致の lint: code=%d stderr=%q", red.Code, red.Stderr)
	}
	if err := os.RemoveAll(mismatch); err != nil {
		t.Fatal(err)
	}

	// 旧形式(entry.md だけ)は読み取り互換を持たない — lint は「SKILL.md がありません」で red。
	legacy := filepath.Join(storePath, "entries", "legacy-entry")
	if err := os.MkdirAll(legacy, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacy, "entry.md"), []byte(
		"---\nname: legacy-entry\nkind: context\nscope: global\ndescription: 旧形式\n---\n\n本文\n",
	), 0o666); err != nil {
		t.Fatal(err)
	}
	legacyLint := runKnow(t, storePath, "lint")
	if legacyLint.Code != 1 || !strings.Contains(legacyLint.Stderr, "legacy-entry: SKILL.md がありません") {
		t.Fatalf("旧形式の lint: code=%d stderr=%q", legacyLint.Code, legacyLint.Stderr)
	}
	if got := runKnow(t, storePath, "get", "legacy-entry"); got.Code == 0 {
		t.Fatalf("旧形式の entry.md は読まれない: %+v", got)
	}
}

// e2e series 2: design-c3.md §e2e 2.
func TestStoreE2ESelectDeterminism(t *testing.T) {
	storePath := initStoreRepo(t)
	writeEntry(t, storePath, "ctx-always", "context", "global", "always", "", "プロジェクト概要", "常に注入される本文")
	writeEntry(t, storePath, "hint-alpha", "skill", "global", "", "review", "コードレビューの手順", "同点確認")
	writeEntry(t, storePath, "hint-match", "skill", "global", "", "review", "コードレビューの手順", "レビュー手順の本文")
	writeEntry(t, storePath, "hint-nomatch", "skill", "global", "", "", "デプロイの注意点", "デプロイ本文")
	writeEntry(t, storePath, "od-secret", "policy", "global", "", "", "レビューの手順を含む秘匿情報", "秘匿本文")
	commitAll(t, storePath, "add entries for select")

	first := runKnow(t, storePath, "select", "--query", "レビュー 手順", "--json")
	second := runKnow(t, storePath, "select", "--query", "レビュー 手順", "--json")
	if first.Code != 0 || second.Code != 0 || first.Stderr != "" || second.Stderr != "" {
		t.Fatalf("select failed: first=%+v second=%+v", first, second)
	}
	if first.Stdout != second.Stdout {
		t.Fatalf("same commit and arguments produced different output:\nfirst=%s\nsecond=%s", first.Stdout, second.Stdout)
	}

	var manifest1 SelectManifest
	if err := json.Unmarshal([]byte(first.Stdout), &manifest1); err != nil {
		t.Fatal(err)
	}
	names := manifestNames(manifest1)
	assertContains(t, names, "ctx-always")
	assertContains(t, names, "hint-match")
	assertNotContains(t, names, "hint-nomatch")
	assertContains(t, names, "od-secret")
	if len(names) < 4 || names[0] != "ctx-always" {
		t.Fatalf("entry order=%v, want always before search results", names)
	}
	if manifest1.Entries[0].Mode != "full" || manifest1.Entries[0].Source != "always" ||
		manifest1.Entries[1].Mode != "hint" || manifest1.Entries[1].Source != "search" ||
		manifest1.Entries[1].Score == nil {
		t.Fatalf("manifest modes=%v", manifest1.Entries)
	}

	writeEntry(t, storePath, "od-secret2", "policy", "global", "", "", "追加の秘匿情報", "秘匿本文2")
	commitAll(t, storePath, "advance")
	third := runKnow(t, storePath, "select", "--query", "レビュー 手順", "--json")
	if third.Code != 0 || third.Stderr != "" {
		t.Fatalf("select after commit: %+v", third)
	}
	var manifest3 SelectManifest
	if err := json.Unmarshal([]byte(third.Stdout), &manifest3); err != nil {
		t.Fatal(err)
	}
	if manifest3.StoreCommit == manifest1.StoreCommit {
		t.Fatalf("store_commit did not change: %s", manifest1.StoreCommit)
	}
}

func TestStoreE2ESelectFourRoutesAndQueryFile(t *testing.T) {
	storePath := initStoreRepo(t)
	writeEntry(t, storePath, "always-alpha", "context", "global", "always", "", "always", "full")
	writeEntry(t, storePath, "always-zeta", "policy", "project:demo", "always", "", "always", "full")
	writeEntry(t, storePath, "request-outside", "skill", "project:other", "", "", "explicit", "outside")
	writeEntry(t, storePath, "profile-base", "context", "global", "", "", "base", "baseline")
	writeEntry(t, storePath, "search-top", "context", "global", "", "", "contract search rare", "contract search rare")
	writeEntry(t, storePath, "search-second", "context", "global", "", "", "contract", "contract")
	writeEntry(t, storePath, "search-zero", "context", "global", "", "", "deploy", "release")
	commitAll(t, storePath, "four routes")

	queryFile := filepath.Join(storePath, "query.md")
	if err := os.WriteFile(queryFile, []byte("contract search rare\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	result := runKnow(t, storePath,
		"select",
		"--query", "deploy",
		"--query-file", queryFile,
		"--project", "demo",
		"--designate", "request-outside,always-alpha,missing-request",
		"--base", "profile-base,request-outside,missing-base",
		"--limit", "1",
		"--explain",
		"--json",
	)
	if result.Code != 0 {
		t.Fatalf("select failed: %+v", result)
	}
	if !strings.Contains(result.Stderr, "missing-request") || !strings.Contains(result.Stderr, "missing-base") {
		t.Fatalf("missing names were not warned: %q", result.Stderr)
	}
	var manifest SelectManifest
	if err := json.Unmarshal([]byte(result.Stdout), &manifest); err != nil {
		t.Fatal(err)
	}
	if got, want := strings.Join(manifestNames(manifest), ","),
		"always-alpha,always-zeta,request-outside,profile-base,search-top"; got != want {
		t.Fatalf("four-route order=%s, want %s\n%s", got, want, result.Stdout)
	}
	if got, want := strings.Join(manifest.Missing, ","), "missing-request,missing-base"; got != want {
		t.Fatalf("missing=%s, want %s", got, want)
	}
	wantSources := []string{"always", "always", "request", "profile", "search"}
	for i, entry := range manifest.Entries {
		if entry.Source != wantSources[i] {
			t.Fatalf("entry[%d].source=%q, want %q", i, entry.Source, wantSources[i])
		}
	}
	search := manifest.Entries[len(manifest.Entries)-1]
	if search.Score == nil || *search.Score <= 0 || len(search.Terms) == 0 || len(search.Terms) > 5 {
		t.Fatalf("search explanation is incomplete: %+v", search)
	}
}

func TestStoreE2ESearchProjectAndPositiveScores(t *testing.T) {
	storePath := initStoreRepo(t)
	writeEntry(t, storePath, "global-hit", "context", "global", "", "", "projectterm", "global")
	writeEntry(t, storePath, "demo-hit", "context", "project:demo", "", "", "projectterm", "demo")
	writeEntry(t, storePath, "other-hit", "context", "project:other", "", "", "projectterm", "other")
	writeEntry(t, storePath, "void", "context", "global", "", "", "無関係", "別物")
	commitAll(t, storePath, "search scopes")

	result := runKnow(t, storePath, "search", "projectterm", "--project", "demo")
	if result.Code != 0 {
		t.Fatalf("search failed: %+v", result)
	}
	if !strings.Contains(result.Stdout, "global-hit\t") || !strings.Contains(result.Stdout, "demo-hit\t") ||
		strings.Contains(result.Stdout, "other-hit\t") || strings.Contains(result.Stdout, "void\t") {
		t.Fatalf("project search result is wrong:\n%s", result.Stdout)
	}
}

func manifestNames(manifest SelectManifest) []string {
	names := make([]string, 0, len(manifest.Entries))
	for _, entry := range manifest.Entries {
		names = append(names, entry.Name)
	}
	return names
}

func assertContains(t *testing.T, values []string, wanted string) {
	t.Helper()
	for _, value := range values {
		if value == wanted {
			return
		}
	}
	t.Fatalf("%q not found in %v", wanted, values)
}

func assertNotContains(t *testing.T, values []string, unwanted string) {
	t.Helper()
	for _, value := range values {
		if value == unwanted {
			t.Fatalf("%q unexpectedly found in %v", unwanted, values)
		}
	}
}

type rpcTestResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      int             `json:"id"`
	Result  json.RawMessage `json:"result"`
	Error   *rpcError       `json:"error"`
}

type mcpTestClient struct {
	t       *testing.T
	command *exec.Cmd
	stdin   io.WriteCloser
	scanner *bufio.Scanner
	stderr  *bytes.Buffer
	nextID  int
	closed  bool
}

func spawnMCP(t *testing.T, storePath, logFile, skillsDir string) *mcpTestClient {
	return spawnMCPWithProject(t, storePath, logFile, skillsDir, "")
}

func spawnMCPWithProject(t *testing.T, storePath, logFile, skillsDir, project string) *mcpTestClient {
	t.Helper()
	if testing.Short() {
		t.Skip("short mode: process E2E")
	}
	args := []string{"--store", storePath, "mcp", "--log", logFile}
	if skillsDir != "" {
		args = append(args, "--skills-dir", skillsDir)
	}
	if project != "" {
		args = append(args, "--project", project)
	}
	command := exec.Command(knowBinary, args...)
	stdin, err := command.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	stderr := &bytes.Buffer{}
	command.Stderr = stderr
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	client := &mcpTestClient{
		t:       t,
		command: command,
		stdin:   stdin,
		scanner: bufio.NewScanner(stdout),
		stderr:  stderr,
		nextID:  1,
	}
	client.scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	t.Cleanup(func() {
		if !client.closed {
			_ = client.stdin.Close()
			_ = client.command.Process.Kill()
			_ = client.command.Wait()
		}
	})
	return client
}

func TestStoreE2EMCPProjectScopesSearch(t *testing.T) {
	storePath := initStoreRepo(t)
	writeEntry(t, storePath, "global-entry", "context", "global", "", "", "scopequery", "global")
	writeEntry(t, storePath, "demo-entry", "context", "project:demo", "", "", "scopequery", "demo")
	writeEntry(t, storePath, "other-entry", "context", "project:other", "", "", "scopequery", "other")
	commitAll(t, storePath, "mcp project")

	client := spawnMCPWithProject(t, storePath, "", "", "demo")
	initializeMCP(t, client)
	response := client.send("tools/call", map[string]any{
		"name": "search_knowledge", "arguments": map[string]any{"query": "scopequery"},
	})
	client.close()
	text := textContent(t, response.Result)
	if !strings.Contains(text, "global-entry\t") || !strings.Contains(text, "demo-entry\t") ||
		strings.Contains(text, "other-entry\t") {
		t.Fatalf("MCP project scope is wrong:\n%s", text)
	}
}

func (client *mcpTestClient) send(method string, params any) rpcTestResponse {
	client.t.Helper()
	id := client.nextID
	client.nextID++
	request := map[string]any{"jsonrpc": "2.0", "id": id, "method": method}
	if params != nil {
		request["params"] = params
	}
	if err := json.NewEncoder(client.stdin).Encode(request); err != nil {
		client.t.Fatal(err)
	}
	if !client.scanner.Scan() {
		client.t.Fatalf("MCP response missing for %s; scanner=%v stderr=%q", method, client.scanner.Err(), client.stderr.String())
	}
	var response rpcTestResponse
	if err := json.Unmarshal(client.scanner.Bytes(), &response); err != nil {
		client.t.Fatalf("decode MCP response %q: %v", client.scanner.Text(), err)
	}
	if response.ID != id {
		client.t.Fatalf("MCP response id=%d, want %d", response.ID, id)
	}
	if response.Error != nil {
		client.t.Fatalf("MCP %s error: %+v", method, response.Error)
	}
	return response
}

func (client *mcpTestClient) notify(method string, params any) {
	client.t.Helper()
	request := map[string]any{"jsonrpc": "2.0", "method": method}
	if params != nil {
		request["params"] = params
	}
	if err := json.NewEncoder(client.stdin).Encode(request); err != nil {
		client.t.Fatal(err)
	}
}

func (client *mcpTestClient) close() {
	client.t.Helper()
	if client.closed {
		return
	}
	client.closed = true
	if err := client.stdin.Close(); err != nil {
		client.t.Fatal(err)
	}
	if err := client.command.Wait(); err != nil {
		client.t.Fatalf("MCP process exit: %v stderr=%q", err, client.stderr.String())
	}
	if client.stderr.Len() != 0 {
		client.t.Fatalf("MCP stderr=%q", client.stderr.String())
	}
}

func initializeMCP(t *testing.T, client *mcpTestClient) {
	t.Helper()
	client.send("initialize", map[string]any{
		"protocolVersion": "2024-11-05",
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "test", "version": "0"},
	})
	client.notify("notifications/initialized", nil)
}

// e2e series 3: design-c3.md §e2e 3.
func TestStoreE2ESearchGetCLIAndMCP(t *testing.T) {
	storePath := initStoreRepo(t)
	writeEntry(t, storePath, "ctx-doc", "context", "global", "", "", "設計ドキュメントの読み方", "本文ドキュメント")
	commitAll(t, storePath, "add ctx-doc")

	cliLog := filepath.Join(storePath, "cli.log.jsonl")
	cliSearch := runKnow(t, storePath, "search", "ドキュメント", "--log", cliLog)
	cliGet := runKnow(t, storePath, "get", "ctx-doc", "--log", cliLog)
	if cliSearch.Code != 0 || cliSearch.Stderr != "" || cliGet.Code != 0 || cliGet.Stderr != "" {
		t.Fatalf("CLI search/get: search=%+v get=%+v", cliSearch, cliGet)
	}

	mcpLog := filepath.Join(storePath, "mcp.log.jsonl")
	client := spawnMCP(t, storePath, mcpLog, "")
	initializeMCP(t, client)
	toolsResponse := client.send("tools/list", nil)
	var toolsResult struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(toolsResponse.Result, &toolsResult); err != nil {
		t.Fatal(err)
	}
	var toolNames []string
	for _, tool := range toolsResult.Tools {
		toolNames = append(toolNames, tool.Name)
	}
	sort.Strings(toolNames)
	if strings.Join(toolNames, ",") != "get_entry,search_knowledge" {
		t.Fatalf("MCP tools=%v", toolNames)
	}

	searchResponse := client.send("tools/call", map[string]any{
		"name": "search_knowledge", "arguments": map[string]any{"query": "ドキュメント"},
	})
	getResponse := client.send("tools/call", map[string]any{
		"name": "get_entry", "arguments": map[string]any{"name": "ctx-doc"},
	})
	client.close()

	if textContent(t, searchResponse.Result) != strings.TrimRight(cliSearch.Stdout, "\r\n") {
		t.Fatalf("MCP search output does not match CLI")
	}
	if textContent(t, getResponse.Result) != strings.TrimRight(cliGet.Stdout, "\r\n") {
		t.Fatalf("MCP get output does not match CLI")
	}
	cliLogBytes, err := os.ReadFile(cliLog)
	if err != nil {
		t.Fatal(err)
	}
	mcpLogBytes, err := os.ReadFile(mcpLog)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(cliLogBytes, mcpLogBytes) {
		t.Fatalf("CLI and MCP logs differ:\nCLI: %s\nMCP: %s", cliLogBytes, mcpLogBytes)
	}
	if lines := nonemptyLines(string(cliLogBytes)); len(lines) != 2 {
		t.Fatalf("CLI log has %d lines, want 2: %q", len(lines), cliLogBytes)
	}
}

func textContent(t *testing.T, raw json.RawMessage) string {
	t.Helper()
	var result struct {
		Content []mcpContent `json:"content"`
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Content) != 1 || result.Content[0].Type != "text" {
		t.Fatalf("unexpected MCP content: %+v", result.Content)
	}
	return result.Content[0].Text
}

func nonemptyLines(value string) []string {
	var result []string
	for _, line := range strings.Split(strings.TrimSpace(value), "\n") {
		if strings.TrimSpace(line) != "" {
			result = append(result, line)
		}
	}
	return result
}

// e2e series 4: design-c3.md §e2e 4.
func TestStoreE2ESkillPlacement(t *testing.T) {
	storePath := initStoreRepo(t)
	writeEntry(t, storePath, "skill-deploy", "skill", "global", "", "", "デプロイ手順", "デプロイ本文\n添付参照")
	if err := os.WriteFile(
		filepath.Join(storePath, "entries", "skill-deploy", "script.sh"),
		[]byte("#!/bin/sh\necho deploy\n"),
		0o755,
	); err != nil {
		t.Fatal(err)
	}
	writeEntry(t, storePath, "ctx-note", "context", "global", "", "", "配置対象外のコンテキスト", "配置されない本文")
	commitAll(t, storePath, "add skill-deploy + ctx-note")

	skillsDir := testTempDir(t, "know-skills-")
	mcpLog := filepath.Join(storePath, "mcp-placement.log.jsonl")
	client := spawnMCP(t, storePath, mcpLog, skillsDir)
	initializeMCP(t, client)
	skillResponse := client.send("tools/call", map[string]any{
		"name": "get_entry", "arguments": map[string]any{"name": "skill-deploy"},
	})
	contextResponse := client.send("tools/call", map[string]any{
		"name": "get_entry", "arguments": map[string]any{"name": "ctx-note"},
	})
	client.close()

	var skillResult struct {
		Placed     bool   `json:"placed"`
		PlacedPath string `json:"placedPath"`
	}
	if err := json.Unmarshal(skillResponse.Result, &skillResult); err != nil {
		t.Fatal(err)
	}
	if !skillResult.Placed || skillResult.PlacedPath == "" {
		t.Fatalf("skill placement result=%+v", skillResult)
	}
	// 保管形式=配布形式(I-0024)。配置は変換せずディレクトリごとのコピーなので、
	// 配置先にも Agent Skills の SKILL.md がそのまま現れる。
	entryBytes, err := os.ReadFile(filepath.Join(skillResult.PlacedPath, EntryFileName))
	if err != nil || !bytes.Contains(entryBytes, []byte("name: skill-deploy")) {
		t.Fatalf("placed %s: err=%v content=%q", EntryFileName, err, entryBytes)
	}
	if _, err := os.Stat(filepath.Join(skillResult.PlacedPath, "entry.md")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("旧形式の entry.md が配置されています: %v", err)
	}
	scriptBytes, err := os.ReadFile(filepath.Join(skillResult.PlacedPath, "script.sh"))
	if err != nil || !bytes.Contains(scriptBytes, []byte("echo deploy")) {
		t.Fatalf("placed script.sh: err=%v content=%q", err, scriptBytes)
	}
	var contextResult map[string]json.RawMessage
	if err := json.Unmarshal(contextResponse.Result, &contextResult); err != nil {
		t.Fatal(err)
	}
	if _, ok := contextResult["placed"]; ok {
		t.Fatalf("non-skill response unexpectedly has placed: %s", contextResponse.Result)
	}

	logBytes, err := os.ReadFile(mcpLog)
	if err != nil {
		t.Fatal(err)
	}
	var records []getLogRecord
	for _, line := range nonemptyLines(string(logBytes)) {
		var record getLogRecord
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatal(err)
		}
		records = append(records, record)
	}
	if len(records) != 2 {
		t.Fatalf("placement log records=%d, want 2", len(records))
	}
	byName := make(map[string]getLogResult)
	for _, record := range records {
		byName[record.Input.Name] = record.Result
	}
	skillLog := byName["skill-deploy"]
	if !skillLog.Placed || skillLog.PlacedPath != skillResult.PlacedPath {
		t.Fatalf("skill log=%+v, placedPath=%q", skillLog, skillResult.PlacedPath)
	}
	if byName["ctx-note"].Placed {
		t.Fatalf("context log unexpectedly records placement: %+v", byName["ctx-note"])
	}
}
