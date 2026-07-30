package runner

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// アダプタ名。
const (
	AdapterClaude  = "claude"
	AdapterCodex   = "codex"
	AdapterCommand = "command"
)

var adapters = []string{AdapterClaude, AdapterCodex, AdapterCommand}

// MCPServer は mcp_servers の 1 エントリ(汎用配線。runner は know を特別扱いしない)。
type MCPServer struct {
	Command string            `json:"command"`
	Args    []string          `json:"args"`
	Env     map[string]string `json:"env"`
	// Tools は claude の `--allowedTools` に載せるツール名。省略時はサーバ単位(`mcp__<name>`)で許可する。
	Tools []string `json:"tools"`
}

// Profile は共有 `profiles/<name>.json` または project 固有
// `profiles/<project>/<name>.json` の解決済み内容。
type Profile struct {
	Adapter string  `json:"adapter"`
	Model   *string `json:"model"`
	Effort  *string `json:"effort"`
	// Command は adapter=command のときだけ使う argv。placeholder 置換の対象。
	Command []string `json:"command"`
	Sandbox *string  `json:"sandbox"`
	// PermissionMode は claude の `--permission-mode` へそのまま渡す値
	// (`default` / `acceptEdits` / `bypassPermissions` / `plan` 等)。
	// runner は語彙を検証しない(effort と同じ流儀 — CLI 側の語彙変更に追随しないため)。
	// 省略時は sandbox=workspace-write のときだけ acceptEdits を補う(従来動作)。
	PermissionMode *string `json:"permission_mode"`
	// AllowedTools は claude の `--allowedTools` へ載せる許可ツール名。
	// mcp_servers 由来の `mcp__<name>` 系と重複なく合成される(adapter.go allowedTools)。
	AllowedTools []string             `json:"allowed_tools"`
	WriteDeny    []string             `json:"write_deny"`
	EnvAllowlist []string             `json:"env_allowlist"`
	MCPServers   map[string]MCPServer `json:"mcp_servers"`
	// SkillsDir は adapter=command のときの skill 配置先(workspace 相対・I-0025)。
	// claude / codex はアダプタ規約の場所が決まっているためこのフィールドを使わない。
	// 未指定なら command アダプタでは配置しない(`{skills_dir}` は空文字に解決される)。
	SkillsDir *string `json:"skills_dir"`
	// Knowledge は `know select` へ渡す引数。nil なら store を呼ばない。
	Knowledge      *[]string `json:"knowledge"`
	KnowledgeBase  []string  `json:"knowledge_base"`
	OutputContract []string  `json:"output_contract"`
	ExtraArgs      []string  `json:"extra_args"`
}

// defaultOutputContract は契約 §実行プロファイル の既定 REPORT 構成 + design-c2 の `詰まり`。
var defaultOutputContract = []string{
	"要約",
	"判断と理由",
	"受入条件との対応",
	"次への注意",
	"発見した問題",
	"発見したバグ",
	"詰まり",
}

// blockedSection は blocked 判定に使うセクション名。
const blockedSection = "詰まり"

// modelName / effortName / sandboxName は null 可能フィールドの取り出し。
func (p Profile) modelName() string {
	if p.Model == nil {
		return ""
	}
	return *p.Model
}

func (p Profile) effortName() string {
	if p.Effort == nil {
		return ""
	}
	return *p.Effort
}

func (p Profile) sandboxName() string {
	if p.Sandbox == nil {
		return ""
	}
	return *p.Sandbox
}

func (p Profile) permissionModeName() string {
	if p.PermissionMode == nil {
		return ""
	}
	return *p.PermissionMode
}

func (p Profile) skillsDirName() string {
	if p.SkillsDir == nil {
		return ""
	}
	return *p.SkillsDir
}

// sortedServerNames は mcp_servers を決定的な順序で走査するための名前列。
// TS 版は JSON の記述順(挿入順)だったが、Go の map は順序を持たないため名前順に固定する。
func sortedServerNames(servers map[string]MCPServer) []string {
	names := make([]string, 0, len(servers))
	for name := range servers {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

type profileError struct{ err *Error }

func failProfile(format string, args ...any) {
	panic(profileError{err: newError("profile", format, args...)})
}

func asStringArray(value any, field string) []string {
	if value == nil {
		return []string{}
	}
	list, ok := value.([]any)
	if !ok {
		failProfile("%s は文字列の配列です", field)
	}
	result := make([]string, 0, len(list))
	for _, item := range list {
		text, ok := item.(string)
		if !ok {
			failProfile("%s は文字列の配列です", field)
		}
		result = append(result, text)
	}
	return result
}

func asOptionalString(value any, field string) *string {
	if value == nil {
		return nil
	}
	text, ok := value.(string)
	if !ok || text == "" {
		failProfile("%s は空でない文字列です", field)
	}
	return &text
}

func asMcpServers(value any) map[string]MCPServer {
	servers := map[string]MCPServer{}
	if value == nil {
		return servers
	}
	object, ok := value.(map[string]any)
	if !ok {
		failProfile("mcp_servers はオブジェクトです")
	}
	for name, raw := range object {
		spec, ok := raw.(map[string]any)
		if !ok {
			failProfile("mcp_servers.%s はオブジェクトです", name)
		}
		command, ok := spec["command"].(string)
		if !ok || command == "" {
			failProfile("mcp_servers.%s.command は空でない文字列です", name)
		}
		env := map[string]string{}
		if rawEnv, present := spec["env"]; present && rawEnv != nil {
			envObject, ok := rawEnv.(map[string]any)
			if !ok {
				failProfile("mcp_servers.%s.env はオブジェクトです", name)
			}
			for key, item := range envObject {
				text, ok := item.(string)
				if !ok {
					failProfile("mcp_servers.%s.env.%s は文字列です", name, key)
				}
				env[key] = text
			}
		}
		servers[name] = MCPServer{
			Command: command,
			Args:    asStringArray(spec["args"], "mcp_servers."+name+".args"),
			Env:     env,
			Tools:   asStringArray(spec["tools"], "mcp_servers."+name+".tools"),
		}
	}
	return servers
}

// normalizeProfile は生の JSON 値を検証して Profile へ落とす。
func normalizeProfile(raw any, source string) (profile Profile, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			failure, ok := recovered.(profileError)
			if !ok {
				panic(recovered)
			}
			err = failure.err
		}
	}()

	value, ok := raw.(map[string]any)
	if !ok {
		failProfile("プロファイルがオブジェクトではありません: %s", source)
	}
	adapter, ok := value["adapter"].(string)
	if !ok || !contains(adapters, adapter) {
		failProfile("adapter は %s のいずれかです: %s", strings.Join(adapters, " / "), source)
	}
	knowledge := (*[]string)(nil)
	if rawKnowledge, present := value["knowledge"]; present && rawKnowledge != nil {
		list := asStringArray(rawKnowledge, "knowledge")
		knowledge = &list
	}
	outputContract := asStringArray(value["output_contract"], "output_contract")
	if len(outputContract) == 0 {
		outputContract = append([]string{}, defaultOutputContract...)
	}
	profile = Profile{
		Adapter:        adapter,
		Model:          asOptionalString(value["model"], "model"),
		Effort:         asOptionalString(value["effort"], "effort"),
		Command:        asStringArray(value["command"], "command"),
		Sandbox:        asOptionalString(value["sandbox"], "sandbox"),
		PermissionMode: asOptionalString(value["permission_mode"], "permission_mode"),
		AllowedTools:   asStringArray(value["allowed_tools"], "allowed_tools"),
		WriteDeny:      asStringArray(value["write_deny"], "write_deny"),
		EnvAllowlist:   asStringArray(value["env_allowlist"], "env_allowlist"),
		MCPServers:     asMcpServers(value["mcp_servers"]),
		SkillsDir:      asOptionalString(value["skills_dir"], "skills_dir"),
		Knowledge:      knowledge,
		KnowledgeBase:  asStringArray(value["knowledge_base"], "knowledge_base"),
		OutputContract: outputContract,
		ExtraArgs:      asStringArray(value["extra_args"], "extra_args"),
	}
	if profile.Adapter == AdapterCommand && len(profile.Command) == 0 {
		failProfile("adapter=command には command が必要です: %s", source)
	}
	if profile.Adapter != AdapterCommand && profile.Model == nil {
		failProfile("adapter=%s には model が必要です: %s", profile.Adapter, source)
	}
	return profile, nil
}

// Adapters は adapter の語彙(選択肢の正本。UI 等の呼び出し側が写しを持たないための公開)。
func Adapters() []string { return append([]string{}, adapters...) }

// ProfileNameParts は `<name>` / `<project>/<name>` を検証して project と基底名へ分ける。
// 共有名では project が空になる。
func ProfileNameParts(name string) (project, base string, err error) {
	if name == "" || strings.Contains(name, "\\") || strings.Contains(name, "..") ||
		strings.Count(name, "/") > 1 {
		return "", "", newError("profile", "プロファイル名が不正です: %s", name)
	}
	project, base, qualified := strings.Cut(name, "/")
	if !qualified {
		base = project
		project = ""
	}
	if project == "." || (project == "" && qualified) || base == "" || base == "." {
		return "", "", newError("profile", "プロファイル名が不正です: %s", name)
	}
	return project, base, nil
}

// ProfilePath は共有名または `<project>/<name>` 修飾名を実ファイルへ写す。
func ProfilePath(home, name string) (string, error) {
	project, base, err := ProfileNameParts(name)
	if err != nil {
		return "", err
	}
	if project == "" {
		return filepath.Join(profilesRoot(home), base+".json"), nil
	}
	return filepath.Join(profilesRoot(home), project, base+".json"), nil
}

// ListProfileNames は共有+全 project 固有プロファイルを並べる。
// project 固有は `<project>/<name>` 修飾名で返す(読み取りのみ)。
func ListProfileNames(home string) ([]string, error) {
	entries, err := os.ReadDir(profilesRoot(home))
	if err != nil {
		if os.IsNotExist(err) {
			return []string{}, nil
		}
		return nil, err
	}
	names := []string{}
	for _, entry := range entries {
		if !entry.IsDir() {
			if strings.HasSuffix(entry.Name(), ".json") {
				names = append(names, strings.TrimSuffix(entry.Name(), ".json"))
			}
			continue
		}
		project := entry.Name()
		projectEntries, err := os.ReadDir(filepath.Join(profilesRoot(home), project))
		if err != nil {
			return nil, err
		}
		for _, projectEntry := range projectEntries {
			if projectEntry.IsDir() || !strings.HasSuffix(projectEntry.Name(), ".json") {
				continue
			}
			names = append(names, project+"/"+strings.TrimSuffix(projectEntry.Name(), ".json"))
		}
	}
	sort.Strings(names)
	return names, nil
}

// LoadProfile は共有名または修飾名が指す 1 ファイルをそのまま読む(読み取りのみ)。
func LoadProfile(home, name string) (Profile, error) { return loadProfile(home, name) }

// ValidateProfile は生の JSON 値をプロファイルとして検証する(runner が start 時に通すのと同じ検証)。
// 書き込みは行わない — 呼び出し側が保存前の検証にだけ使う。
func ValidateProfile(raw any, source string) (Profile, error) { return normalizeProfile(raw, source) }

type profileResolution struct {
	Profile Profile
	Name    string
	Path    string
}

// resolveProfile は start の二層解決を行う。
// 未修飾名+project 指定なら project 固有→共有、未指定なら共有だけ。
// 修飾名は config / API からの明示参照としてそのファイルを直接読む。
func resolveProfile(home, name, project string) (profileResolution, error) {
	qualifiedProject, _, err := ProfileNameParts(name)
	if err != nil {
		return profileResolution{}, err
	}
	if qualifiedProject != "" {
		if project == "" {
			return profileResolution{}, newError("profile",
				"project 固有プロファイル %s には --project %s が必要です", name, qualifiedProject)
		}
		if project != qualifiedProject {
			return profileResolution{}, newError("profile",
				"プロファイル %s は project %s 固有です(--project=%s)", name, qualifiedProject, project)
		}
	}
	candidates := []string{name}
	if qualifiedProject == "" && project != "" {
		if _, _, err := ProfileNameParts(project + "/" + name); err != nil {
			return profileResolution{}, newError("profile", "project がプロファイル名前空間に使えません: %s", project)
		}
		candidates = []string{project + "/" + name, name}
	}
	for _, candidate := range candidates {
		path, err := ProfilePath(home, candidate)
		if err != nil {
			return profileResolution{}, err
		}
		var raw any
		found, err := readJSON(path, &raw)
		if err != nil {
			return profileResolution{}, err
		}
		if !found {
			continue
		}
		profile, err := normalizeProfile(raw, path)
		if err != nil {
			return profileResolution{}, err
		}
		return profileResolution{Profile: profile, Name: candidate, Path: path}, nil
	}
	paths := make([]string, 0, len(candidates))
	for _, candidate := range candidates {
		path, _ := ProfilePath(home, candidate)
		paths = append(paths, path)
	}
	return profileResolution{}, newError("profile", "プロファイルがありません: %s", strings.Join(paths, " / "))
}

// loadProfile は共有名または修飾名が指す 1 ファイルを読む。
func loadProfile(home, name string) (Profile, error) {
	path, err := ProfilePath(home, name)
	if err != nil {
		return Profile{}, err
	}
	var raw any
	found, err := readJSON(path, &raw)
	if err != nil {
		return Profile{}, err
	}
	if !found {
		return Profile{}, newError("profile", "プロファイルがありません: %s", path)
	}
	return normalizeProfile(raw, path)
}

func contains(list []string, value string) bool {
	for _, item := range list {
		if item == value {
			return true
		}
	}
	return false
}
