package runner

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// KnowledgeEntry は `know select` が返す 1 エントリ(未知のフィールドも保持する)。
type KnowledgeEntry map[string]any

func (e KnowledgeEntry) stringField(name string) (string, bool) {
	value, ok := e[name].(string)
	return value, ok
}

// KnowledgeRecord は manifest へ記録する知識の再現情報。
type KnowledgeRecord struct {
	// Args は `know select` へ渡した引数(再現情報)。
	Args []string `json:"args"`
	// Commit は store のコミット SHA。取れなければ null。
	Commit  *string          `json:"commit"`
	Entries []KnowledgeEntry `json:"entries"`
	// Text は入力へ差し込む本文。null なら注入なし。
	Text *string `json:"text"`
}

// KnowledgeResult は選択結果と、劣化動作の警告。
type KnowledgeResult struct {
	Knowledge *KnowledgeRecord
	Warning   string
}

func hasKnowledgeOption(args []string, names ...string) bool {
	for _, arg := range args {
		for _, name := range names {
			if arg == "--"+name || strings.HasPrefix(arg, "--"+name+"=") {
				return true
			}
		}
	}
	return false
}

// composeKnowledgeArgs adds the task-specific inputs to the profile's base
// `know select` arguments. Explicit profile options win and are not duplicated.
func composeKnowledgeArgs(
	args []string,
	project, queryFile string,
	designate, base []string,
) []string {
	result := append([]string{}, args...)
	if project != "" && !hasKnowledgeOption(result, "project") {
		result = append(result, "--project", project)
	}
	if queryFile != "" && !hasKnowledgeOption(result, "query", "query-file") {
		result = append(result, "--query-file", queryFile)
	}
	if len(designate) != 0 && !hasKnowledgeOption(result, "designate") {
		result = append(result, "--designate", strings.Join(designate, ","))
	}
	if len(base) != 0 && !hasKnowledgeOption(result, "base") {
		result = append(result, "--base", strings.Join(base, ","))
	}
	return result
}

func parseKnowledge(stdout string, args []string) KnowledgeResult {
	trimmed := strings.TrimSpace(stdout)
	if trimmed == "" {
		return KnowledgeResult{
			Warning: "know select の出力が空です。知識を注入せずに続行します。",
		}
	}
	var value any
	if err := json.Unmarshal([]byte(trimmed), &value); err != nil {
		return KnowledgeResult{
			Warning: "know select が JSON 以外を返しました。知識注入なしで続行します",
		}
	}
	record := &KnowledgeRecord{Args: args, Entries: []KnowledgeEntry{}}
	object, ok := value.(map[string]any)
	if !ok {
		return KnowledgeResult{Knowledge: record}
	}
	// `know select` は commit を "store_commit" キーで返す(internal/store/select.go の
	// SelectManifest.StoreCommit、design-c3.md §決定的選択)。旧実装は "commit" を
	// 探しており、実プロセス相手には常に nil になっていた(TS 版 knowledge.ts の parse も同じ
	// 不整合を持っていた)。manifest.json に実コミット SHA を残すため、ここだけ最小修正する。
	if commit, ok := object["store_commit"].(string); ok {
		record.Commit = &commit
	}
	if entries, ok := object["entries"].([]any); ok {
		for _, item := range entries {
			entry, ok := item.(map[string]any)
			if !ok {
				continue
			}
			record.Entries = append(record.Entries, KnowledgeEntry(entry))
		}
	}
	if text, ok := object["text"].(string); ok {
		record.Text = &text
	}
	return KnowledgeResult{Knowledge: record}
}

// resolveKnow は know を PATH、runner 自身の兄弟バイナリの順で解決する。
// cst が .constellation/bin/runner を明示起動する構成では、そのディレクトリが PATH に無くても
// 同梱された know を使えるようにする。
func resolveKnow() (string, error) {
	binary, err := which("know")
	if err != nil || binary != "" {
		return binary, err
	}
	executable, err := os.Executable()
	if err != nil {
		return "", err
	}
	return which(filepath.Join(filepath.Dir(executable), "know"))
}

// selectKnowledge は store へのソフト依存。`know` が無ければ警告して注入なしで続行する。
// runner は know を特別扱いしない — mcp_servers は別の汎用配線。
func selectKnowledge(args []string, cwd string) KnowledgeResult {
	selectArgs := append([]string{"select"}, args...)
	binary, err := resolveKnow()
	if err != nil || binary == "" {
		return KnowledgeResult{
			Warning: "know バイナリが見つかりません(store 未配線)。知識注入なしで続行します",
		}
	}
	command := exec.Command(binary, selectArgs...)
	command.Dir = cwd
	var stdout, stderr bytes.Buffer
	command.Stdout = &stdout
	command.Stderr = &stderr
	runErr := command.Run()
	if runErr != nil {
		exitError, ok := runErr.(*exec.ExitError)
		if !ok {
			return KnowledgeResult{
				Warning: fmt.Sprintf("know select を起動できません: %v。知識注入なしで続行します", runErr),
			}
		}
		detail := outputTail(stderr.String())
		suffix := ""
		if detail != "" {
			suffix = ":\n" + detail
		}
		return KnowledgeResult{
			Warning: fmt.Sprintf("know select が失敗しました(exit %d)。知識注入なしで続行します%s",
				exitError.ExitCode(), suffix),
		}
	}
	return parseKnowledge(stdout.String(), append([]string{}, args...))
}

// extractStoreArg は `know select` へ渡した args から --store の値を取り出す(internal/store/cli.go
// dispatch と同じ「どこにあっても拾う」規則)。無ければ空文字。
func extractStoreArg(args []string) string {
	for i, arg := range args {
		if arg == "--store" && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

// resolveStoreRoot は knowledge の args と cwd から store のルートを推定する
// (internal/store/repository.go resolveStore と同じ優先順位: --store > KNOW_STORE > 既定)。
// runner プロセス自身は know を subprocess として呼ぶだけで store の場所を教わらないため、
// select に渡した args を手掛かりに独自に再現する(ソフト依存 — 解決できなければ空文字)。
func resolveStoreRoot(cwd string, args []string) string {
	raw := extractStoreArg(args)
	if raw == "" {
		raw = os.Getenv("KNOW_STORE")
	}
	if raw == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		raw = filepath.Join(home, ".constellation", "store")
	}
	if !filepath.IsAbs(raw) {
		raw = filepath.Join(cwd, raw)
	}
	return filepath.Clean(raw)
}

// stripFrontmatter は entry.md の `--- ... ---` frontmatter を取り除いて本文だけを返す
// (internal/store/entry.go parseEntry と同じ区切り規則。runner は store に直接依存しない
// ソフト依存の原則を保つため、ここでは必要な分だけ最小限に再実装する)。
func stripFrontmatter(raw string) (string, bool) {
	normalized := strings.ReplaceAll(raw, "\r\n", "\n")
	if !strings.HasPrefix(normalized, "---\n") {
		return "", false
	}
	rest := normalized[len("---\n"):]
	end := strings.Index(rest, "\n---")
	if end < 0 {
		return "", false
	}
	after := rest[end+len("\n---"):]
	if after != "" && !strings.HasPrefix(after, "\n") {
		return "", false
	}
	after = strings.TrimPrefix(after, "\n")
	return strings.TrimSpace(after), true
}

// storeRelativePath は entry の path を store root からの相対パス(git の path 表記 = `/` 区切り)に
// 直す。`know select` は `entries/<name>/entry.md` の相対形で返すが、絶対パスで来た場合にも備える。
func storeRelativePath(storeRoot, path string) (string, bool) {
	candidate := path
	if filepath.IsAbs(candidate) {
		relative, err := filepath.Rel(storeRoot, candidate)
		if err != nil {
			return "", false
		}
		candidate = relative
	}
	candidate = filepath.ToSlash(filepath.Clean(candidate))
	// store の外を指す path は git のツリーに存在しないので拒否する。
	if candidate == ".." || strings.HasPrefix(candidate, "../") {
		return "", false
	}
	return candidate, true
}

// readCommittedFile は `git -C <store> show <commit>:<path>` でコミット時点の内容を読む。
// 作業ツリーではなくコミットから読むことで、manifest に記録した store_commit と実際に注入した
// 本文が必ず一致する(I-0013)。git が無い / コミットに無い等は err を返し、呼び出し側が
// 目次のみのフォールバックへ落とす。
func readCommittedFile(storeRoot, commit, relativePath string) ([]byte, error) {
	command := exec.Command("git", "-C", storeRoot, "show", commit+":"+relativePath)
	var stdout, stderr bytes.Buffer
	command.Stdout = &stdout
	command.Stderr = &stderr
	if err := command.Run(); err != nil {
		detail := strings.TrimSpace(outputTail(stderr.String()))
		if detail != "" {
			return nil, fmt.Errorf("%v: %s", err, detail)
		}
		return nil, err
	}
	return stdout.Bytes(), nil
}

// resolveKnowledgeBodies は inject=always(mode=full)のエントリについて store の本文を読み、
// name -> 本文 の対応を返す。always は agent の取得行動に依存せず必ず注入されるのが
// 存在理由のため、目次だけでなく本文全文を input.md に埋め込む(design-c2/c3 の合意)。
//
// 本文は作業ツリーではなく knowledge.Commit(manifest に記録する store_commit)から読む(I-0013)。
// select 後に store の作業ツリーが書き換わっても、注入されるのは記録したコミット時点の本文になる。
// 読めない場合はエラーにせず warnings へ積んで目次のみのフォールバックにする(ソフト依存の流儀)。
func resolveKnowledgeBodies(knowledge *KnowledgeRecord, cwd string) (map[string]string, []string) {
	bodies := map[string]string{}
	if knowledge == nil {
		return bodies, nil
	}
	var warnings []string
	var storeRoot string
	storeRootResolved := false
	for _, entry := range knowledge.Entries {
		mode, _ := entry.stringField("mode")
		if mode != "full" {
			continue
		}
		name, _ := entry.stringField("name")
		if name == "" {
			name = "(名前不明)"
		}
		rawPath, ok := entry.stringField("path")
		if !ok || rawPath == "" {
			warnings = append(warnings, fmt.Sprintf(
				"知識エントリ %s の path が取れません。本文注入なしで目次のみ続行します", name))
			continue
		}
		if knowledge.Commit == nil || *knowledge.Commit == "" {
			warnings = append(warnings, fmt.Sprintf(
				"store のコミットが取れません。%s の本文注入なしで目次のみ続行します", name))
			continue
		}
		if !storeRootResolved {
			storeRoot = resolveStoreRoot(cwd, knowledge.Args)
			storeRootResolved = true
		}
		if storeRoot == "" {
			warnings = append(warnings, fmt.Sprintf(
				"store の場所を解決できません。%s の本文注入なしで目次のみ続行します", name))
			continue
		}
		relativePath, ok := storeRelativePath(storeRoot, rawPath)
		if !ok {
			warnings = append(warnings, fmt.Sprintf(
				"知識エントリ %s の path(%s)が store の外を指しています。目次のみで続行します", name, rawPath))
			continue
		}
		raw, err := readCommittedFile(storeRoot, *knowledge.Commit, relativePath)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf(
				"知識エントリ %s の本文をコミット %s から読めません(%v)。目次のみで続行します",
				name, *knowledge.Commit, err))
			continue
		}
		body, ok := stripFrontmatter(string(raw))
		if !ok || body == "" {
			warnings = append(warnings, fmt.Sprintf(
				"知識エントリ %s の frontmatter を解析できません。目次のみで続行します", name))
			continue
		}
		bodies[name] = body
	}
	return bodies, warnings
}
