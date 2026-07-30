package constellation

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// 承認系の動詞は human / operator のもの(architecture §3 の権限表)。
// worker への遮断は runner の実行プロファイル(operator ツールを配線しない)が主で、
// ここは二重防御として CST_ROLE=worker を拒否する。
var approvalVerbs = []string{"approve", "submit", "accept", "resolve", "cancel", "review", "rerun"}

// IsWorker は自プロセスが worker 役として起動されているか。
func IsWorker() bool { return strings.EqualFold(strings.TrimSpace(os.Getenv("CST_ROLE")), "worker") }

func guardWorker(verb string) error {
	if !IsWorker() {
		return nil
	}
	return newError("permission", "worker は %s を実行できません(承認系は human / operator の動詞)", verb)
}

// relay はプロセス境界が必要な runner 操作への中継。終了コード(0/1/2)はそのまま持ち上げる。
func relay(c command) (string, error) {
	result, err := c.exec()
	if err != nil {
		return "", err
	}
	if result.exit != 0 {
		message := result.message()
		if message == "" {
			message = fmt.Sprintf("%s: exit %d", c.display(), result.exit)
		}
		return result.stdout, newExitError("relay", result.exit, "%s", message)
	}
	return result.stdout, nil
}

func requireTool(c command, ok bool, name string) error {
	if ok {
		return nil
	}
	return newError("tool", "%s バイナリがありません(config.bins か PATH に置いてください)", name)
}

// Approve は実行承認(draft → ready)。
func Approve(state *State, id string) (string, error) {
	if err := guardWorker("approve"); err != nil {
		return "", err
	}
	c, ok := state.tools.track("approve", id)
	if err := requireTool(c, ok, "track"); err != nil {
		return "", err
	}
	return transitionRequest(state.cfg.TrackerHome, id, "approve")
}

// Accept は受入(in_progress → done)。
func Accept(state *State, id string) (string, error) {
	if err := guardWorker("accept"); err != nil {
		return "", err
	}
	c, ok := state.tools.track("accept", id)
	if err := requireTool(c, ok, "track"); err != nil {
		return "", err
	}
	return transitionRequest(state.cfg.TrackerHome, id, "accept")
}

var changeRefPattern = regexp.MustCompile(`^(?:(.+):)?(CH-?\d+)$`)

// resolveChange は `<repo>:CH-0001` をリポジトリパスと Change ID に分解する。
func resolveChange(state *State, ref string) (repoPath, changeID, qualified string, err error) {
	ref = strings.TrimSpace(ref)
	if change, ok := state.changeByRef(ref); ok {
		path, ok := state.cfg.RepoPath(change.Repo)
		if !ok {
			return "", "", "", newError("change", "リポジトリが config.repos にありません: %s", change.Repo)
		}
		return path, change.ID, change.Ref, nil
	}
	match := changeRefPattern.FindStringSubmatch(ref)
	if match == nil {
		return "", "", "", newError("change", "Change 参照を解釈できません: %s(<repo>:CH-0001)", ref)
	}
	label := match[1]
	if label == "" {
		labels := state.cfg.RepoLabels()
		if len(labels) != 1 {
			return "", "", "", newError("change", "リポジトリを特定できません: %s(<repo>:CH-0001 の形式で指定してください)", ref)
		}
		label = labels[0]
	}
	if _, ok := state.cfg.RepoPath(label); !ok {
		// config.repos キーとして見つからなければ forge name として tolerant に引き直す。
		for _, candidate := range state.cfg.RepoLabels() {
			if state.forgeName(candidate) == label {
				label = candidate
				break
			}
		}
	}
	path, ok := state.cfg.RepoPath(label)
	if !ok {
		return "", "", "", newError("change", "リポジトリが config.repos にありません: %s", label)
	}
	return path, match[2], label + ":" + match[2], nil
}

// Submit はマージ承認(forge の submit 規則評価+前提検査へ中継)。
func Submit(state *State, ref string) (string, error) {
	if err := guardWorker("submit"); err != nil {
		return "", err
	}
	repoPath, changeID, _, err := resolveChange(state, ref)
	if err != nil {
		return "", err
	}
	c, ok := state.tools.forge(repoPath, "change", "submit", changeID)
	if err := requireTool(c, ok, "forge"); err != nil {
		return "", err
	}
	return submitChange(repoPath, changeID)
}

// ReviewOptions は review の引数。CLI/HTTP は human、operator MCP は
// operator を既定として呼び出し境界で補う。
type ReviewOptions struct {
	Verdict   string
	By        string
	Kind      string
	NotesFile string
}

// Review はレビュー記録(forge change review への 1:1 中継)。
func Review(state *State, ref string, options ReviewOptions) (string, error) {
	if err := guardWorker("review"); err != nil {
		return "", err
	}
	if options.Verdict != "pass" && options.Verdict != "fail" {
		return "", newError("review", "--verdict は pass / fail のいずれかです: %s", options.Verdict)
	}
	if strings.TrimSpace(options.By) == "" {
		return "", newError("review", "--by が必要です")
	}
	if options.Kind == "" {
		options.Kind = "human"
	}
	if options.Kind != "human" && options.Kind != "operator" && options.Kind != "agent" {
		return "", newError("review", "--kind は human / operator / agent のいずれかです: %s", options.Kind)
	}
	if options.Kind == "agent" && !strings.EqualFold(strings.TrimSpace(os.Getenv("CST_ROLE")), "conductor") {
		return "", newError("review", "kind=agent は conductor 専用です")
	}
	repoPath, changeID, _, err := resolveChange(state, ref)
	if err != nil {
		return "", err
	}
	args := []string{"change", "review", changeID, "--verdict", options.Verdict, "--by", options.By}
	args = append(args, "--kind", options.Kind)
	if options.NotesFile != "" {
		args = append(args, "--notes", options.NotesFile)
	}
	c, ok := state.tools.forge(repoPath, args...)
	if err := requireTool(c, ok, "forge"); err != nil {
		return "", err
	}
	return reviewChange(repoPath, changeID, options)
}

// Cancel は参照の形から対象ドメインを選んで中止する。
func Cancel(state *State, ref string) (string, error) {
	if err := guardWorker("cancel"); err != nil {
		return "", err
	}
	ref = strings.TrimSpace(ref)
	switch {
	case strings.HasPrefix(ref, "run-"):
		c, ok := state.tools.runner("cancel", ref)
		if err := requireTool(c, ok, "runner"); err != nil {
			return "", err
		}
		return relay(c)
	case strings.Contains(ref, "CH-"):
		repoPath, changeID, _, err := resolveChange(state, ref)
		if err != nil {
			return "", err
		}
		c, ok := state.tools.forge(repoPath, "change", "abandon", changeID)
		if err := requireTool(c, ok, "forge"); err != nil {
			return "", err
		}
		return abandonChange(repoPath, changeID)
	default:
		c, ok := state.tools.track("cancel", ref)
		if err := requireTool(c, ok, "track"); err != nil {
			return "", err
		}
		return transitionRequest(state.cfg.TrackerHome, ref, "cancel")
	}
}

// ResolveResult は blocked 解消の結果。Choices は選択肢の提示(choice 未指定時)。
type ResolveResult struct {
	RunID   string   `json:"run_id"`
	Choices []string `json:"choices"`
	Chosen  string   `json:"chosen,omitempty"`
	Output  string   `json:"output,omitempty"`
}

// Resolve は blocked / failed な run を選択肢番号で解消する(runner resume への展開)。
func Resolve(state *State, ref string, choice int) (ResolveResult, error) {
	if err := guardWorker("resolve"); err != nil {
		return ResolveResult{}, err
	}
	ref = strings.TrimSpace(ref)
	run, ok := state.run(ref)
	if !ok {
		return ResolveResult{}, newError("resolve", "run がありません: %s", ref)
	}
	detail := ""
	if info := state.runDetail(run.RunID); info != nil && info.Status.Blocked != nil {
		detail = info.Status.Blocked.Detail
	}
	choices := resolveChoices(detail)
	result := ResolveResult{RunID: run.RunID, Choices: choices}
	if choice == 0 {
		return result, nil
	}
	if choice < 1 || choice > len(choices) {
		return result, newError("resolve", "選択肢は 1〜%d です: %d", len(choices), choice)
	}
	if run.Status != "blocked" && run.Status != "failed" {
		return result, newExitError("resolve", 2, "blocked / failed ではありません: %s(%s)", run.RunID, run.Status)
	}
	result.Chosen = choices[choice-1]

	body := strings.Join([]string{
		"# 解決の指示",
		"",
		"blocked の選択肢から次の対応が選ばれました。この方針で作業を続けてください。",
		"",
		"- 選択: " + result.Chosen,
		"",
	}, "\n")
	path := filepath.Join(state.cfg.StateDir(), "resume", run.RunID+".md")
	if err := writeFileAll(path, body); err != nil {
		return result, err
	}
	c, ok := state.tools.runner("resume", run.RunID, "--input", path)
	if err := requireTool(c, ok, "runner"); err != nil {
		return result, err
	}
	output, err := relay(c)
	result.Output = strings.TrimSpace(output)
	return result, err
}

// FileRequestOptions は起票の引数。
type FileRequestOptions struct {
	Title     string
	Kind      string
	Project   string
	Level     string
	Body      string
	Backlog   bool
	Knowledge []string
	Origin    string
	// AllowEmptyLevel is reserved for routing observations without a parent.
	// Human-facing creation keeps tracker's default level.
	AllowEmptyLevel bool
}

// FileRequest は tracker への起票(起票は worker にも許される)。
func FileRequest(state *State, options FileRequestOptions) (string, error) {
	args := []string{"new"}
	if options.Kind != "" {
		args = append(args, "--kind", options.Kind)
	}
	c, ok := state.tools.track(args...)
	if err := requireTool(c, ok, "track"); err != nil {
		return "", err
	}
	return createRequest(state.cfg.TrackerHome, options)
}

// FileIssue は tracker への Issue / Bug 起票。repoLabel は tracker の project として解釈する。
func FileIssue(state *State, repoLabel, kind, title, body string) (string, error) {
	if kind != "issue" && kind != "bug" {
		return "", newError("issue", "kind は issue / bug です: %s", kind)
	}
	if repoLabel == "" {
		labels := state.cfg.RepoLabels()
		if len(labels) != 1 {
			return "", newError("issue", "リポジトリを指定してください(config.repos: %s)", strings.Join(state.cfg.RepoLabels(), " / "))
		}
		repoLabel = labels[0]
	}
	if _, ok := state.cfg.RepoPath(repoLabel); !ok {
		return "", newError("issue", "リポジトリが config.repos にありません: %s", repoLabel)
	}
	return FileRequest(state, FileRequestOptions{
		Kind: kind, Title: title, Project: repoLabel, Body: body, Backlog: true,
	})
}
