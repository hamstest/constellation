package store

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunCLIAgentSkillsLintExitCodes(t *testing.T) {
	storePath := t.TempDir()
	entryDir := filepath.Join(storePath, "entries", "long-body")
	if err := os.MkdirAll(entryDir, 0o755); err != nil {
		t.Fatal(err)
	}
	raw := "---\nname: long-body\nkind: skill\nscope: global\ninject: always\ndescription: Valid description\n---\n\n" + strings.Repeat("line\n", 500) + "line\n"
	if err := os.WriteFile(filepath.Join(entryDir, EntryFileName), []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	if code := RunCLI([]string{"--store", storePath, "lint"}, &stdout, &stderr, strings.NewReader("")); code != 0 {
		t.Fatalf("warning-only lint exit=%d, want 0; stderr=%q", code, stderr.String())
	}
	if stdout.String() != "lint green\n" || !strings.Contains(stderr.String(), "500 lines") {
		t.Fatalf("warning-only lint stdout=%q stderr=%q", stdout.String(), stderr.String())
	}

	invalidDir := filepath.Join(storePath, "entries", "claude-helper")
	if err := os.MkdirAll(invalidDir, 0o755); err != nil {
		t.Fatal(err)
	}
	raw = "---\nname: claude-helper\nkind: skill\nscope: global\ninject: always\ndescription: Valid description\n---\n\nbody\n"
	if err := os.WriteFile(filepath.Join(invalidDir, EntryFileName), []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	stderr.Reset()
	if code := RunCLI([]string{"--store", storePath, "lint"}, &stdout, &stderr, strings.NewReader("")); code != 1 {
		t.Fatalf("invalid lint exit=%d, want 1; stderr=%q", code, stderr.String())
	}
}

func TestLintStoreAgentSkillsConstraints(t *testing.T) {
	tests := []struct {
		name        string
		entryName   string
		description string
		body        string
		wantError   string
		wantWarning string
	}{
		{name: "valid", entryName: "valid-skill-1", description: "Valid description", body: "body"},
		{name: "valid limits", entryName: strings.Repeat("a", 64), description: strings.Repeat("a", 1024), body: strings.Repeat("line\n", 499) + "line"},
		{name: "invalid name characters", entryName: "Invalid_Skill", description: "Valid description", body: "body", wantError: "lowercase alphanumerics"},
		{name: "name too long", entryName: strings.Repeat("a", 65), description: "Valid description", body: "body", wantError: "at most 64 characters"},
		{name: "reserved name", entryName: "claude-helper", description: "Valid description", body: "body", wantError: "anthropic or claude"},
		{name: "empty description", entryName: "empty-description", description: "", body: "body", wantError: "description"},
		{name: "description too long", entryName: "long-description", description: strings.Repeat("a", 1025), body: "body", wantError: "at most 1024 characters"},
		{name: "description xml tag", entryName: "xml-description", description: "Use <tool> carefully", body: "body", wantError: "XML tags"},
		{name: "body too long", entryName: "long-body", description: "Valid description", body: strings.Repeat("line\n", 500) + "line", wantWarning: "at most 500 lines"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			storePath := t.TempDir()
			entryDir := filepath.Join(storePath, "entries", tt.entryName)
			if err := os.MkdirAll(entryDir, 0o755); err != nil {
				t.Fatal(err)
			}
			raw := "---\n" +
				"name: " + tt.entryName + "\n" +
				"kind: skill\n" +
				"scope: global\n" +
				"inject: always\n" +
				"description: " + tt.description + "\n" +
				"---\n\n" + tt.body + "\n"
			if err := os.WriteFile(filepath.Join(entryDir, EntryFileName), []byte(raw), 0o644); err != nil {
				t.Fatal(err)
			}

			errors, warnings, err := lintStoreReport(storePath)
			if err != nil {
				t.Fatal(err)
			}
			if tt.wantError == "" && len(errors) != 0 {
				t.Fatalf("errors=%v, want none", errors)
			}
			if tt.wantError != "" && !containsLintMessage(errors, tt.wantError) {
				t.Fatalf("errors=%v, want a message containing %q", errors, tt.wantError)
			}
			if tt.wantWarning == "" && len(warnings) != 0 {
				t.Fatalf("warnings=%v, want none", warnings)
			}
			if tt.wantWarning != "" && !containsLintMessage(warnings, tt.wantWarning) {
				t.Fatalf("warnings=%v, want a message containing %q", warnings, tt.wantWarning)
			}
		})
	}
}

func TestBodyLineCount(t *testing.T) {
	for _, tt := range []struct {
		body string
		want int
	}{
		{body: "", want: 0},
		{body: "one", want: 1},
		{body: "one\ntwo", want: 2},
	} {
		if got := bodyLineCount(tt.body); got != tt.want {
			t.Errorf("bodyLineCount(%q) = %d, want %d", tt.body, got, tt.want)
		}
	}
}

func containsLintMessage(messages []string, wanted string) bool {
	for _, message := range messages {
		if strings.Contains(message, wanted) {
			return true
		}
	}
	return false
}
