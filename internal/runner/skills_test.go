package runner

import (
	"path/filepath"
	"strings"
	"testing"
)

// I-0025: 配置先はアダプタ規約で決まる(design-c2.md §skill の起動前ネイティブ配置)。
func TestSkillsDestinationPerAdapter(t *testing.T) {
	workspace := filepath.Join("C:", "work", "repo")
	cases := []struct {
		name    string
		profile string
		want    string
	}{
		{
			name:    "claude",
			profile: `{"adapter": "claude", "model": "sonnet"}`,
			want:    filepath.Join(workspace, ".claude", "skills"),
		},
		{
			name:    "codex",
			profile: `{"adapter": "codex", "model": "gpt-5.6-terra"}`,
			want:    filepath.Join(workspace, ".agents", "skills"),
		},
		{
			name:    "command with skills_dir",
			profile: `{"adapter": "command", "command": ["x"], "skills_dir": ".claude/skills"}`,
			want:    filepath.Join(workspace, ".claude", "skills"),
		},
		{
			// 配置先を持たないアダプタ。配置もせず、{skills_dir} は空文字に解決される。
			name:    "command without skills_dir",
			profile: `{"adapter": "command", "command": ["x"]}`,
			want:    "",
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if got := skillsDestination(testProfile(t, testCase.profile), workspace); got != testCase.want {
				t.Fatalf("skillsDestination=%q, want %q", got, testCase.want)
			}
		})
	}
}

// `{skills_dir}` は `{run_dir}` と同じ機構で解決される(command argv でも mcp_servers の args でも)。
func TestSkillsDirPlaceholder(t *testing.T) {
	skillsDir := testWorkspace + "/.claude/skills"

	profile := testProfile(t, `{
		"adapter": "command",
		"command": ["fake-cli", "--skills", "{skills_dir}"],
		"skills_dir": ".claude/skills"
	}`)
	context := testContext(profile, testSession)
	context.SkillsDir = skillsDir
	plan := buildStartPlan(context)
	assertArgv(t, plan.Argv, []string{"fake-cli", "--skills", skillsDir})
	if len(plan.Warnings) != 0 {
		t.Fatalf("警告は無いはず: %v", plan.Warnings)
	}

	// 配置先が無ければ空文字に解決し、必ず警告する(黙って壊れた引数を渡さない)。
	empty := buildStartPlan(testContext(profile, testSession))
	assertArgv(t, empty.Argv, []string{"fake-cli", "--skills", ""})
	if len(empty.Warnings) != 1 || !strings.Contains(empty.Warnings[0], "{skills_dir}") {
		t.Fatalf("警告: %v", empty.Warnings)
	}

	// mcp_servers の args でも同じく解決される(know mcp の --skills-dir へ渡す想定)。
	claude := testProfile(t, `{
		"adapter": "claude",
		"model": "sonnet",
		"mcp_servers": {"akasha": {"command": "know", "args": ["mcp", "--skills-dir", "{skills_dir}"]}}
	}`)
	claudeContext := testContext(claude, testSession)
	claudeContext.SkillsDir = skillsDir
	claudePlan := buildStartPlan(claudeContext)
	if !strings.Contains(strings.Join(claudePlan.Argv, " "), skillsDir) {
		t.Fatalf("mcp_servers の args が解決されていない: %v", claudePlan.Argv)
	}
	if len(claudePlan.Warnings) != 0 {
		t.Fatalf("警告は無いはず: %v", claudePlan.Warnings)
	}
}

// 配置対象は kind=skill のエントリだけ。name/path が取れないものは警告して飛ばす。
func TestSkillEntriesFiltersByKind(t *testing.T) {
	knowledge := &KnowledgeRecord{Entries: []KnowledgeEntry{
		{"name": "ctx-a", "kind": "context", "path": "entries/ctx-a/SKILL.md"},
		{"name": "skill-a", "kind": "skill", "path": "entries/skill-a/SKILL.md"},
		{"name": "skill-b", "kind": "skill"},
		{"name": "../escape", "kind": "skill", "path": "entries/escape/SKILL.md"},
	}}
	skills, warnings := skillEntries(knowledge)
	if len(skills) != 1 || skills[0].name != "skill-a" {
		t.Fatalf("配置対象: %+v", skills)
	}
	if len(warnings) != 2 {
		t.Fatalf("警告は 2 件のはず: %v", warnings)
	}
}
