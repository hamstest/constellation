package runner

import (
	"crypto/rand"
	"fmt"
	"regexp"
	"strings"
)

// AdapterContext はアダプタが argv を組み立てるための文脈。
type AdapterContext struct {
	Profile   Profile
	RunID     string
	RunDir    string
	InputPath string
	Workspace string
	Home      string
	// SkillsDir は skill のネイティブ配置先(I-0025)。`{skills_dir}` placeholder の解決に使う。
	// 配置先を持たないアダプタ(command で skills_dir 未指定)では空文字。
	SkillsDir string
	// Project は依頼側の project label。`{project}` placeholder の解決に使う。
	Project string
	// SessionID は start では claude / command が採番、codex は空(stderr から捕捉)。resume では必須。
	SessionID string
}

// AdapterPlan は 1 回分の起動計画。
type AdapterPlan struct {
	Argv      []string
	SessionID string
	// SessionIDPattern は stderr から session id を捕捉する正規表現(codex)。不要なら空。
	SessionIDPattern string
	Warnings         []string
}

// codexSessionIDPattern は codex exec の起動バナー(stderr)に出る session id。旧 akasha spec §2 から移植。
const codexSessionIDPattern = `session id:\s*(\S+)`

func placeholders(context AdapterContext, sessionID string) map[string]string {
	return map[string]string{
		"input":      context.InputPath,
		"run_dir":    context.RunDir,
		"run_id":     context.RunID,
		"workspace":  context.Workspace,
		"home":       context.Home,
		"skills_dir": context.SkillsDir,
		"project":    context.Project,
		"session_id": sessionID,
	}
}

// skillsDirPlaceholder は `{skills_dir}` を使っているのに配置先が無いときの警告を作る。
// 空文字に解決すること自体は仕様(黙って解決すると MCP の引数が壊れるので必ず告げる)。
func skillsDirWarnings(profile Profile, skillsDir string) []string {
	if skillsDir != "" || !usesSkillsDir(profile) {
		return nil
	}
	return []string{
		"{skills_dir} を使っていますが、このアダプタには skill の配置先がありません" +
			"(command は profile の skills_dir 未指定)。空文字に解決します",
	}
}

func usesSkillsDir(profile Profile) bool {
	return usesPlaceholder(profile, "{skills_dir}")
}

func usesProject(profile Profile) bool {
	return usesPlaceholder(profile, "{project}")
}

func usesPlaceholder(profile Profile, token string) bool {
	for _, value := range append(append([]string{}, profile.Command...), profile.ExtraArgs...) {
		if strings.Contains(value, token) {
			return true
		}
	}
	for _, name := range sortedServerNames(profile.MCPServers) {
		server := profile.MCPServers[name]
		if strings.Contains(server.Command, token) {
			return true
		}
		for _, arg := range server.Args {
			if strings.Contains(arg, token) {
				return true
			}
		}
		for _, value := range server.Env {
			if strings.Contains(value, token) {
				return true
			}
		}
	}
	return false
}

func projectWarnings(profile Profile, project string) []string {
	if project != "" || !usesProject(profile) {
		return nil
	}
	return []string{
		"{project} を使っていますが、project が指定されていません。空文字に解決します",
	}
}

func placeholderWarnings(context AdapterContext) []string {
	warnings := skillsDirWarnings(context.Profile, context.SkillsDir)
	return append(warnings, projectWarnings(context.Profile, context.Project)...)
}

var placeholderPattern = regexp.MustCompile(`\{([a-z_]+)\}`)

// substitute は `{name}` を vars で置換する。未知の名前はそのまま残す。
func substitute(value string, vars map[string]string) string {
	return placeholderPattern.ReplaceAllStringFunc(value, func(whole string) string {
		name := whole[1 : len(whole)-1]
		if replacement, ok := vars[name]; ok {
			return replacement
		}
		return whole
	})
}

func substituteAll(values []string, vars map[string]string) []string {
	result := make([]string, 0, len(values))
	for _, value := range values {
		result = append(result, substitute(value, vars))
	}
	return result
}

func resolveServers(servers map[string]MCPServer, vars map[string]string) map[string]MCPServer {
	resolved := make(map[string]MCPServer, len(servers))
	for name, server := range servers {
		env := make(map[string]string, len(server.Env))
		for key, value := range server.Env {
			env[key] = substitute(value, vars)
		}
		resolved[name] = MCPServer{
			Command: substitute(server.Command, vars),
			Args:    substituteAll(server.Args, vars),
			Env:     env,
			Tools:   server.Tools,
		}
	}
	return resolved
}

// allowedTools は claude headless(`-p`)用の許可ツール名を作る。
// headless では MCP ツールを `--allowedTools` で明示しないと使えない(旧 akasha spec §12.1)。
// profile が tools を列挙していればツール単位、していなければサーバ単位で許可する。
//
// extra はプロファイルの `allowed_tools`(書込許可の一級化・I-0018)。mcp_servers 由来の
// `mcp__<name>` 系と重複なく合成する(同じ名前を二度書いても argv には 1 度しか出さない)。
// 順序は「mcp 由来 → プロファイル記載順」で決定的。
func allowedTools(servers map[string]MCPServer, extra []string) []string {
	names := []string{}
	seen := map[string]bool{}
	add := func(name string) {
		if name == "" || seen[name] {
			return
		}
		seen[name] = true
		names = append(names, name)
	}
	for _, name := range sortedServerNames(servers) {
		server := servers[name]
		if len(server.Tools) == 0 {
			add("mcp__" + name)
			continue
		}
		for _, tool := range server.Tools {
			add(fmt.Sprintf("mcp__%s__%s", name, tool))
		}
	}
	for _, name := range extra {
		add(name)
	}
	return names
}

type claudeMcpServer struct {
	Command string            `json:"command"`
	Args    []string          `json:"args"`
	Env     map[string]string `json:"env,omitempty"`
}

// claudeMcpArgs は `--mcp-config` だけを組み立てる。
// `--allowedTools` は mcp_servers 由来とプロファイルの allowed_tools の合成なので claudeCommon 側で出す。
func claudeMcpArgs(servers map[string]MCPServer) []string {
	if len(servers) == 0 {
		return nil
	}
	mcpServers := map[string]claudeMcpServer{}
	for name, server := range servers {
		entry := claudeMcpServer{Command: server.Command, Args: server.Args}
		if len(server.Env) > 0 {
			entry.Env = server.Env
		}
		mcpServers[name] = entry
	}
	config := map[string]any{"mcpServers": mcpServers}
	return []string{"--mcp-config", marshalCompact(config)}
}

// claudeSettings は write_deny を claude の `--settings` (permissions.deny) へ変換する。
//
// パス規則として効くのは `Edit(<glob>)` だけ。claude 2.1.220 の実測では
// `Write(<glob>)` / `NotebookEdit(<glob>)` を書くと
// 「is not matched by file permission checks — only Edit(path) rules are」と警告され無視される
// (Edit 規則が Write/NotebookEdit を含む全ての編集ツールを覆う)。
func claudeSettings(writeDeny []string) string {
	if len(writeDeny) == 0 {
		return ""
	}
	deny := make([]string, 0, len(writeDeny))
	for _, glob := range writeDeny {
		deny = append(deny, fmt.Sprintf("Edit(%s)", glob))
	}
	settings := map[string]any{"permissions": map[string]any{"deny": deny}}
	return marshalCompact(settings)
}

// claudePermissionMode は `--permission-mode` の値を決める。
// プロファイルの permission_mode(一級の設定・I-0018)が最優先。
// 省略時は共通 sandbox=workspace-write を Claude の acceptEdits に対応させる。
func claudePermissionMode(profile Profile) string {
	if mode := profile.permissionModeName(); mode != "" {
		return mode
	}
	if profile.sandboxName() == "workspace-write" {
		return "acceptEdits"
	}
	return ""
}

func claudeCommon(profile Profile, servers map[string]MCPServer) []string {
	argv := []string{}
	if profile.Effort != nil {
		argv = append(argv, "--effort", profile.effortName())
	}
	if mode := claudePermissionMode(profile); mode != "" {
		argv = append(argv, "--permission-mode", mode)
	}
	argv = append(argv, claudeMcpArgs(servers)...)
	// allow(`--allowedTools`)と deny(`--settings` の permissions.deny)は独立に渡す。
	// claude 側の仕様として **deny は allow より常に優先される** ので、allowed_tools に
	// 広い許可(例: Edit)を書いても write_deny のパスは弾かれる。
	// したがって deny は allow の有無にかかわらず常に生成する(fail-safe 側に倒す)。
	if tools := allowedTools(servers, profile.AllowedTools); len(tools) > 0 {
		argv = append(argv, "--allowedTools", strings.Join(tools, ","))
	}
	if settings := claudeSettings(profile.WriteDeny); settings != "" {
		argv = append(argv, "--settings", settings)
	}
	return argv
}

// codexMcpArgs は codex の MCP 設定を組み立てる。
// `default_tools_approval_mode="approve"` が必須で、`auto` は自動承認ではなく
// `approval_policy=never` 単独でも承認されない(旧 akasha spec §12.1 の実測)。
func codexMcpArgs(servers map[string]MCPServer) []string {
	argv := []string{}
	for _, name := range sortedServerNames(servers) {
		server := servers[name]
		// JSON の文字列引用はそのまま TOML の basic string として通る(Windows のバックスラッシュも安全にエスケープされる)。
		argv = append(argv, "-c", fmt.Sprintf("mcp_servers.%s.command=%s", name, marshalCompact(server.Command)))
		argv = append(argv, "-c", fmt.Sprintf("mcp_servers.%s.args=%s", name, marshalCompact(server.Args)))
		if len(server.Env) > 0 {
			argv = append(argv, "-c", fmt.Sprintf("mcp_servers.%s.env=%s", name, marshalCompact(server.Env)))
		}
		argv = append(argv, "-c", fmt.Sprintf("mcp_servers.%s.default_tools_approval_mode=%q", name, "approve"))
	}
	return argv
}

func codexSandbox(profile Profile) string {
	if profile.Sandbox == nil {
		return "read-only"
	}
	return profile.sandboxName()
}

// codexWarnings は codex では反映されない設定を警告として残す。
// codex の書込許可は `sandbox` が一級で、claude 側の permission_mode / allowed_tools に相当する
// 引数を持たない(design-c2 §書込許可の一級化)。黙って捨てると fail-open になるため必ず告げる。
func codexWarnings(profile Profile) []string {
	warnings := []string{}
	if len(profile.WriteDeny) > 0 {
		warnings = append(warnings,
			"codex には claude の permissions.deny に相当するパス単位の書込禁止設定がないため、"+
				fmt.Sprintf("write_deny(%s)は sandbox=%s だけでは強制されない",
					strings.Join(profile.WriteDeny, ", "), codexSandbox(profile)))
	}
	ignored := []string{}
	if profile.permissionModeName() != "" {
		ignored = append(ignored, "permission_mode")
	}
	if len(profile.AllowedTools) > 0 {
		ignored = append(ignored, "allowed_tools")
	}
	if len(ignored) > 0 {
		warnings = append(warnings, fmt.Sprintf(
			"%s は claude 専用の設定のため codex では無視される(codex の書込許可は sandbox=%s のみ)",
			strings.Join(ignored, " / "), codexSandbox(profile)))
	}
	return warnings
}

func commandPlan(context AdapterContext, sessionID string) AdapterPlan {
	vars := placeholders(context, sessionID)
	return AdapterPlan{
		Argv:      substituteAll(context.Profile.Command, vars),
		SessionID: sessionID,
		Warnings:  placeholderWarnings(context),
	}
}

// buildStartPlan は start 時の argv を組み立てる。
func buildStartPlan(context AdapterContext) AdapterPlan {
	profile := context.Profile
	sessionID := context.SessionID
	if sessionID == "" {
		sessionID = uuidV4()
	}
	switch profile.Adapter {
	case AdapterCommand:
		return commandPlan(context, sessionID)
	case AdapterClaude:
		// claude は起動側が session id を指定できる。resume は同じ id を渡す。
		vars := placeholders(context, sessionID)
		servers := resolveServers(profile.MCPServers, vars)
		argv := []string{"claude", "-p", "--model", profile.modelName()}
		argv = append(argv, claudeCommon(profile, servers)...)
		argv = append(argv, "--session-id", sessionID)
		argv = append(argv, substituteAll(profile.ExtraArgs, vars)...)
		return AdapterPlan{
			Argv:      argv,
			SessionID: sessionID,
			Warnings:  placeholderWarnings(context),
		}
	}
	vars := placeholders(context, "")
	servers := resolveServers(profile.MCPServers, vars)
	argv := []string{"codex", "exec", "-m", profile.modelName()}
	if profile.Effort != nil {
		argv = append(argv, "-c", "model_reasoning_effort="+profile.effortName())
	}
	argv = append(argv, "-s", codexSandbox(profile), "--skip-git-repo-check", "--color", "never")
	argv = append(argv, codexMcpArgs(servers)...)
	argv = append(argv, substituteAll(profile.ExtraArgs, vars)...)
	// codex は末尾の "-" で stdin 読み取りを明示する。
	argv = append(argv, "-")
	return AdapterPlan{
		Argv:             argv,
		SessionID:        "",
		SessionIDPattern: codexSessionIDPattern,
		Warnings:         append(codexWarnings(profile), placeholderWarnings(context)...),
	}
}

// buildResumePlan は resume 時の argv を組み立てる。SessionID は必須。
func buildResumePlan(context AdapterContext) AdapterPlan {
	profile := context.Profile
	sessionID := context.SessionID
	switch profile.Adapter {
	case AdapterCommand:
		return commandPlan(context, sessionID)
	case AdapterClaude:
		vars := placeholders(context, sessionID)
		servers := resolveServers(profile.MCPServers, vars)
		argv := []string{"claude", "-p", "--resume", sessionID, "--model", profile.modelName()}
		argv = append(argv, claudeCommon(profile, servers)...)
		argv = append(argv, substituteAll(profile.ExtraArgs, vars)...)
		return AdapterPlan{
			Argv:      argv,
			SessionID: sessionID,
			Warnings:  placeholderWarnings(context),
		}
	}
	vars := placeholders(context, sessionID)
	servers := resolveServers(profile.MCPServers, vars)
	argv := []string{"codex", "exec", "resume", sessionID, "-m", profile.modelName()}
	if profile.Effort != nil {
		argv = append(argv, "-c", "model_reasoning_effort="+profile.effortName())
	}
	// codex の resume サブコマンドは -s / --color 非対応。
	argv = append(argv, codexMcpArgs(servers)...)
	argv = append(argv, substituteAll(profile.ExtraArgs, vars)...)
	argv = append(argv, "-")
	return AdapterPlan{
		Argv:             argv,
		SessionID:        sessionID,
		SessionIDPattern: codexSessionIDPattern,
		Warnings:         append(codexWarnings(profile), placeholderWarnings(context)...),
	}
}

// captureSessionID は stderr から session id を捕捉する。
func captureSessionID(pattern, stderr string) string {
	if pattern == "" {
		return ""
	}
	expression, err := regexp.Compile(pattern)
	if err != nil {
		return ""
	}
	match := expression.FindStringSubmatch(stderr)
	if match == nil || len(match) < 2 {
		return ""
	}
	return match[1]
}

func requireSessionID(sessionID, adapter string) (string, error) {
	if sessionID == "" {
		return "", newError("resume", "session id が記録されていないため resume できません(adapter=%s)", adapter)
	}
	return sessionID, nil
}

// uuidV4 は claude の `--session-id` に渡す UUID を採番する。
func uuidV4() string {
	var buffer [16]byte
	if _, err := rand.Read(buffer[:]); err != nil {
		// 乱数が取れない環境は想定しない。取れなければ時刻由来の値で代替する。
		return fmt.Sprintf("00000000-0000-4000-8000-%012x", len(buffer))
	}
	buffer[6] = (buffer[6] & 0x0f) | 0x40
	buffer[8] = (buffer[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", buffer[0:4], buffer[4:6], buffer[6:8], buffer[8:10], buffer[10:16])
}
