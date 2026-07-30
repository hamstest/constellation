package runner

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

// TS 版 packages/runner/src/adapter.test.ts の全ケースを移植したもの
// (旧 akasha spec §7・§12 からの argv 組立)。実 CLI は起動せず組立結果だけを検証する。

const (
	testRunID     = "run-20260725120000-0001"
	testRunDir    = "C:/home/runs/run-20260725120000-0001"
	testInputPath = "C:/home/runs/run-20260725120000-0001/input.md"
	testWorkspace = "C:/work/repo"
	testHome      = "C:/home"
	testSession   = "11111111-2222-3333-4444-555555555555"
)

const akashaMcpJSON = `{"akasha": {"command": "know", "args": ["mcp", "--log", "{run_dir}/mcp.jsonl"]}}`

func testContext(profile Profile, sessionID string) AdapterContext {
	return AdapterContext{
		Profile:   profile,
		RunID:     testRunID,
		RunDir:    testRunDir,
		InputPath: testInputPath,
		Workspace: testWorkspace,
		Home:      testHome,
		SessionID: sessionID,
	}
}

func testProfile(t *testing.T, raw string) Profile {
	t.Helper()
	profile, err := parseProfileJSON(raw)
	if err != nil {
		t.Fatalf("プロファイルを解決できません: %v", err)
	}
	return profile
}

func parseProfileJSON(raw string) (Profile, error) {
	var value any
	if err := json.Unmarshal([]byte(raw), &value); err != nil {
		return Profile{}, err
	}
	return normalizeProfile(value, "<test>")
}

func assertArgv(t *testing.T, got, want []string) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("argv が違います\n got: %#v\nwant: %#v", got, want)
	}
}

func TestClaudeStartPlan(t *testing.T) {
	// claude: -p / --model / effort / acceptEdits / mcp-config+allowedTools / settings deny / extra_args
	plan := buildStartPlan(testContext(testProfile(t, `{
		"adapter": "claude",
		"model": "sonnet",
		"effort": "high",
		"sandbox": "workspace-write",
		"write_deny": ["packages/**/*.test.ts"],
		"mcp_servers": `+akashaMcpJSON+`,
		"extra_args": ["--verbose"]
	}`), testSession))

	assertArgv(t, plan.Argv, []string{
		"claude",
		"-p",
		"--model",
		"sonnet",
		"--effort",
		"high",
		"--permission-mode",
		"acceptEdits",
		"--mcp-config",
		`{"mcpServers":{"akasha":{"command":"know","args":["mcp","--log","` + testRunDir + `/mcp.jsonl"]}}}`,
		// headless (-p) では MCP ツールを明示しないと使えない。
		"--allowedTools",
		"mcp__akasha",
		// パス規則として効くのは Edit だけ(Write / NotebookEdit は claude 側で無視される)。
		"--settings",
		`{"permissions":{"deny":["Edit(packages/**/*.test.ts)"]}}`,
		"--session-id",
		testSession,
		"--verbose",
	})
	if plan.SessionID != testSession {
		t.Fatalf("session id: %q", plan.SessionID)
	}
	if plan.SessionIDPattern != "" {
		t.Fatalf("session id pattern は空のはず: %q", plan.SessionIDPattern)
	}
	if len(plan.Warnings) != 0 {
		t.Fatalf("警告は無いはず: %v", plan.Warnings)
	}
}

func TestClaudePermissionModeAndAllowedTools(t *testing.T) {
	// I-0018: permission_mode / allowed_tools が一級の設定として argv に出る。
	// allowed_tools は mcp_servers 由来の mcp__* と重複なく合成される。
	plan := buildStartPlan(testContext(testProfile(t, `{
		"adapter": "claude",
		"model": "sonnet",
		"permission_mode": "bypassPermissions",
		"allowed_tools": ["Edit", "Bash(go test:*)", "mcp__akasha"],
		"write_deny": ["secret/**"],
		"mcp_servers": `+akashaMcpJSON+`
	}`), testSession))

	assertArgv(t, plan.Argv, []string{
		"claude",
		"-p",
		"--model",
		"sonnet",
		"--permission-mode",
		"bypassPermissions",
		"--mcp-config",
		`{"mcpServers":{"akasha":{"command":"know","args":["mcp","--log","` + testRunDir + `/mcp.jsonl"]}}}`,
		// mcp 由来の mcp__akasha が先。プロファイルの重複指定は 1 度だけ出る。
		"--allowedTools",
		"mcp__akasha,Edit,Bash(go test:*)",
		// deny は allow の有無に関わらず常に生成する(claude 側で deny が allow に優先する)。
		"--settings",
		`{"permissions":{"deny":["Edit(secret/**)"]}}`,
		"--session-id",
		testSession,
	})
}

func TestClaudePermissionModeOverridesSandbox(t *testing.T) {
	// permission_mode の明示はプロファイル側が最優先。sandbox=workspace-write からの
	// acceptEdits 補完は permission_mode 省略時だけ適用する。
	explicit := testProfile(t, `{
		"adapter": "claude",
		"model": "sonnet",
		"sandbox": "workspace-write",
		"permission_mode": "plan"
	}`)
	assertArgv(t, buildStartPlan(testContext(explicit, testSession)).Argv, []string{
		"claude", "-p", "--model", "sonnet", "--permission-mode", "plan", "--session-id", testSession,
	})

	// mcp_servers が空でも allowed_tools だけで --allowedTools が出る(resume でも同じ)。
	toolsOnly := testProfile(t, `{
		"adapter": "claude",
		"model": "sonnet",
		"allowed_tools": ["Read", "Edit"]
	}`)
	assertArgv(t, buildResumePlan(testContext(toolsOnly, testSession)).Argv, []string{
		"claude", "-p", "--resume", testSession, "--model", "sonnet", "--allowedTools", "Read,Edit",
	})
}

func TestCodexIgnoresClaudePermissionFields(t *testing.T) {
	// codex の書込許可は sandbox が一級。claude 専用フィールドは argv に出さず、警告として残す。
	plan := buildStartPlan(testContext(testProfile(t, `{
		"adapter": "codex",
		"model": "gpt-5.6-terra",
		"sandbox": "workspace-write",
		"permission_mode": "acceptEdits",
		"allowed_tools": ["Edit"]
	}`), ""))
	for _, forbidden := range []string{"--permission-mode", "--allowedTools", "acceptEdits"} {
		if contains(plan.Argv, forbidden) {
			t.Fatalf("codex の argv に %s が出ている: %v", forbidden, plan.Argv)
		}
	}
	if len(plan.Warnings) != 1 {
		t.Fatalf("警告は 1 件のはず: %v", plan.Warnings)
	}
	for _, fragment := range []string{"permission_mode", "allowed_tools"} {
		if !strings.Contains(plan.Warnings[0], fragment) {
			t.Fatalf("警告に %q が含まれない: %s", fragment, plan.Warnings[0])
		}
	}
}

func TestClaudeMinimalAndResume(t *testing.T) {
	// claude: read-only・MCP 無し・write_deny 無しなら該当引数を出さない。resume は --resume で同じ session id
	target := testProfile(t, `{"adapter": "claude", "model": "opus"}`)
	assertArgv(t, buildStartPlan(testContext(target, testSession)).Argv, []string{
		"claude", "-p", "--model", "opus", "--session-id", testSession,
	})
	assertArgv(t, buildResumePlan(testContext(target, testSession)).Argv, []string{
		"claude", "-p", "--resume", testSession, "--model", "opus",
	})
}

func TestCodexStartPlan(t *testing.T) {
	// codex: exec / -s / --skip-git-repo-check / --color never と approve 必須の MCP 設定、末尾 '-'
	plan := buildStartPlan(testContext(testProfile(t, `{
		"adapter": "codex",
		"model": "gpt-5.6-terra",
		"effort": "medium",
		"sandbox": "workspace-write",
		"mcp_servers": `+akashaMcpJSON+`,
		"extra_args": ["--json"]
	}`), ""))

	assertArgv(t, plan.Argv, []string{
		"codex",
		"exec",
		"-m",
		"gpt-5.6-terra",
		"-c",
		"model_reasoning_effort=medium",
		"-s",
		"workspace-write",
		"--skip-git-repo-check",
		"--color",
		"never",
		"-c",
		`mcp_servers.akasha.command="know"`,
		"-c",
		`mcp_servers.akasha.args=["mcp","--log","` + testRunDir + `/mcp.jsonl"]`,
		// "auto" は自動承認ではなく、approval_policy=never 単独でも承認されない(実測)。
		"-c",
		`mcp_servers.akasha.default_tools_approval_mode="approve"`,
		"--json",
		"-",
	})
	if plan.SessionID != "" {
		t.Fatalf("codex の start は session id を採番しない: %q", plan.SessionID)
	}
	if plan.SessionIDPattern != codexSessionIDPattern {
		t.Fatalf("session id pattern: %q", plan.SessionIDPattern)
	}
}

func TestCodexResumePlan(t *testing.T) {
	// codex resume: exec resume <session_id> で -s / --color を付けない
	plan := buildResumePlan(testContext(testProfile(t,
		`{"adapter": "codex", "model": "gpt-5.6-terra", "sandbox": "workspace-write"}`), testSession))
	assertArgv(t, plan.Argv, []string{"codex", "exec", "resume", testSession, "-m", "gpt-5.6-terra", "-"})
	for _, forbidden := range []string{"-s", "--color"} {
		if contains(plan.Argv, forbidden) {
			t.Fatalf("resume に %s は付かない: %v", forbidden, plan.Argv)
		}
	}
}

func TestCodexWriteDenyWarning(t *testing.T) {
	// codex: write_deny はパス単位で強制できないため警告として残す
	plan := buildStartPlan(testContext(testProfile(t, `{
		"adapter": "codex",
		"model": "gpt-5.6-terra",
		"sandbox": "workspace-write",
		"write_deny": ["packages/**/*.test.ts"]
	}`), ""))
	if len(plan.Warnings) != 1 {
		t.Fatalf("警告は 1 件のはず: %v", plan.Warnings)
	}
	if !strings.Contains(plan.Warnings[0], "packages/**/*.test.ts") {
		t.Fatalf("警告に write_deny の内容が含まれない: %s", plan.Warnings[0])
	}
}

func TestCommandPlanSubstitutesPlaceholders(t *testing.T) {
	// command: placeholder を置換して argv をそのまま使う
	plan := buildStartPlan(testContext(testProfile(t, `{
		"adapter": "command",
		"command": ["fake-cli", "--input", "{input}", "--log", "{run_dir}/x.log", "--cwd", "{workspace}"]
	}`), testSession))
	assertArgv(t, plan.Argv, []string{
		"fake-cli", "--input", testInputPath, "--log", testRunDir + "/x.log", "--cwd", testWorkspace,
	})
	if plan.SessionID != testSession {
		t.Fatalf("session id: %q", plan.SessionID)
	}
}

func TestProjectPlaceholderStartResumeAndMissingWarning(t *testing.T) {
	commandProfile := testProfile(t, `{
		"adapter": "command",
		"command": ["fake-cli", "--project", "{project}"]
	}`)
	commandContext := testContext(commandProfile, testSession)
	commandContext.Project = "demo"
	assertArgv(t, buildStartPlan(commandContext).Argv, []string{"fake-cli", "--project", "demo"})
	assertArgv(t, buildResumePlan(commandContext).Argv, []string{"fake-cli", "--project", "demo"})

	claudeProfile := testProfile(t, `{
		"adapter": "claude",
		"model": "sonnet",
		"mcp_servers": {
			"context": {
				"command": "know-{project}",
				"args": ["mcp", "--project", "{project}"],
				"env": {"PROJECT": "{project}"}
			}
		},
		"extra_args": ["--label={project}"]
	}`)
	claudeContext := testContext(claudeProfile, testSession)
	claudeContext.Project = "demo"
	for _, plan := range []AdapterPlan{buildStartPlan(claudeContext), buildResumePlan(claudeContext)} {
		joined := strings.Join(plan.Argv, "\n")
		if strings.Contains(joined, "{project}") {
			t.Fatalf("{project} が未解決です: %v", plan.Argv)
		}
		for _, want := range []string{"know-demo", `"--project","demo"`, `"PROJECT":"demo"`, "--label=demo"} {
			if !strings.Contains(joined, want) {
				t.Fatalf("project の解決結果 %q が argv にありません: %v", want, plan.Argv)
			}
		}
		if len(plan.Warnings) != 0 {
			t.Fatalf("project 指定時に警告が出ています: %v", plan.Warnings)
		}
	}

	missingContext := testContext(commandProfile, testSession)
	missing := buildStartPlan(missingContext)
	assertArgv(t, missing.Argv, []string{"fake-cli", "--project", ""})
	if len(missing.Warnings) != 1 ||
		!strings.Contains(missing.Warnings[0], "{project}") ||
		!strings.Contains(missing.Warnings[0], "空文字") {
		t.Fatalf("project 未指定時の警告が不正です: %v", missing.Warnings)
	}
}

func TestAllowedToolsSettingsSubstituteAndSessionCapture(t *testing.T) {
	// allowedTools / claudeSettings / substitute / session id 捕捉
	servers := map[string]MCPServer{
		"akasha": {Command: "know", Args: []string{}, Env: map[string]string{}, Tools: []string{"search_knowledge", "get_entry"}},
		"other":  {Command: "x", Args: []string{}, Env: map[string]string{}, Tools: []string{}},
	}
	tools := allowedTools(servers, nil)
	if !reflect.DeepEqual(tools, []string{"mcp__akasha__search_knowledge", "mcp__akasha__get_entry", "mcp__other"}) {
		t.Fatalf("allowedTools: %#v", tools)
	}
	merged := allowedTools(servers, []string{"Edit", "mcp__other", "Edit"})
	if !reflect.DeepEqual(merged, []string{
		"mcp__akasha__search_knowledge", "mcp__akasha__get_entry", "mcp__other", "Edit",
	}) {
		t.Fatalf("allowedTools(合成): %#v", merged)
	}
	if claudeSettings(nil) != "" {
		t.Fatalf("write_deny が空なら settings は出さない")
	}
	if got := substitute("{run_dir}/{unknown}", map[string]string{"run_dir": "R"}); got != "R/{unknown}" {
		t.Fatalf("substitute: %q", got)
	}
	if got := captureSessionID(codexSessionIDPattern, "codex\nsession id: abc-123\nworking"); got != "abc-123" {
		t.Fatalf("session id 捕捉: %q", got)
	}
	if got := captureSessionID(codexSessionIDPattern, "no id here"); got != "" {
		t.Fatalf("該当なしは空: %q", got)
	}
	if got := captureSessionID("", "session id: abc"); got != "" {
		t.Fatalf("パターン無しは空: %q", got)
	}
}

func TestProfileValidation(t *testing.T) {
	// プロファイル検証: 不明 adapter / command 欠落 / model 欠落を拒否する
	cases := []struct {
		raw      string
		contains string
	}{
		{`{"adapter": "gemini"}`, "adapter"},
		{`{"adapter": "command"}`, "command"},
		{`{"adapter": "claude"}`, "model"},
	}
	for _, testCase := range cases {
		_, err := parseProfileJSON(testCase.raw)
		if err == nil {
			t.Fatalf("%s は拒否されるはず", testCase.raw)
		}
		if !strings.Contains(err.Error(), testCase.contains) {
			t.Fatalf("エラーに %q が含まれない: %v", testCase.contains, err)
		}
	}
	profile := testProfile(t, `{"adapter": "claude", "model": "sonnet"}`)
	if !contains(profile.OutputContract, blockedSection) {
		t.Fatalf("既定の output_contract に %s が無い: %v", blockedSection, profile.OutputContract)
	}
}
