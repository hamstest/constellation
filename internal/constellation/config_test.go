package constellation

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeValidationConfig(t *testing.T, home string, document map[string]any) {
	t.Helper()
	raw, err := json.MarshalIndent(document, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "config.json"), append(raw, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
}

func validValidationConfig(t *testing.T) (string, map[string]any) {
	t.Helper()
	home := t.TempDir()
	repo := filepath.Join(home, "repo")
	trackerHome := filepath.Join(home, "tracker")
	storePath := filepath.Join(home, "store")
	for _, dir := range []string{repo, trackerHome, storePath} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	binary := filepath.Join(home, "tool.exe")
	if err := os.WriteFile(binary, []byte("test"), 0o755); err != nil {
		t.Fatal(err)
	}
	return home, map[string]any{
		"tracker_home": trackerHome,
		"runner_home":  home,
		"store":        storePath,
		"repos":        map[string]any{"demo": repo},
		"bins":         map[string]any{"runner": binary},
		"profiles":     map[string]any{},
		"wip":          map[string]any{"global": 3, "per_project": 2},
		"serve":        map[string]any{"addr": "127.0.0.1:9700", "poll_interval": 3, "autopilot": false},
	}
}

func TestConfigValidateUnknownKeyWarningAndCLIExitZero(t *testing.T) {
	home, document := validValidationConfig(t)
	document["wpi"] = map[string]any{"global": 9}
	document["serve"].(map[string]any)["poll_intervl"] = 3
	writeValidationConfig(t, home, document)

	diagnostics := ValidateConfig(home)
	if !hasDiagnostic(diagnostics, "warning", "$.wpi", "未知") ||
		!hasDiagnostic(diagnostics, "warning", "$.serve.poll_intervl", "未知") {
		t.Fatalf("未知キーの診断: %+v", diagnostics)
	}
	var stdout, stderr bytes.Buffer
	code := RunCLI([]string{"--home", home, "config", "validate"}, strings.NewReader(""), &stdout, &stderr)
	if code != 0 || !strings.Contains(stdout.String(), "warning $.wpi") ||
		!strings.Contains(stdout.String(), "warning $.serve.poll_intervl") || stderr.Len() != 0 {
		t.Fatalf("config validate: exit=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
}

func TestConfigValidateTypeAndReferences(t *testing.T) {
	t.Run("type", func(t *testing.T) {
		home, document := validValidationConfig(t)
		document["wip"] = map[string]any{"global": "three", "per_project": 2}
		writeValidationConfig(t, home, document)
		diagnostics := ValidateConfig(home)
		if !hasDiagnostic(diagnostics, "error", "$.wip.global", "integer") {
			t.Fatalf("型違いの診断: %+v", diagnostics)
		}
		var stdout, stderr bytes.Buffer
		if code := RunCLI([]string{"--home", home, "config", "validate"}, strings.NewReader(""), &stdout, &stderr); code != 1 ||
			!strings.Contains(stderr.String(), "error $.wip.global") {
			t.Fatalf("型違いの CLI: exit=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
		}
	})

	t.Run("references", func(t *testing.T) {
		home, document := validValidationConfig(t)
		document["repos"] = map[string]any{"missing": filepath.Join(home, "no-repo")}
		document["bins"] = map[string]any{"runner": filepath.Join(home, "no-runner")}
		document["tracker_home"] = filepath.Join(home, "no-tracker")
		document["runner_home"] = filepath.Join(home, "no-runner-home")
		document["store"] = filepath.Join(home, "no-store")
		writeValidationConfig(t, home, document)
		diagnostics := ValidateConfig(home)
		for _, path := range []string{
			"$.repos.missing", "$.bins.runner", "$.tracker_home", "$.runner_home", "$.store",
		} {
			if !hasDiagnostic(diagnostics, "error", path, "参照先がありません") {
				t.Fatalf("%s の不存在診断がありません: %+v", path, diagnostics)
			}
		}
	})
}

func TestConfigValidateTrustedHosts(t *testing.T) {
	home, document := validValidationConfig(t)
	document["serve"].(map[string]any)["trusted_hosts"] = []any{"console.example", ""}
	writeValidationConfig(t, home, document)
	diagnostics := ValidateConfig(home)
	if !hasDiagnostic(diagnostics, "error", "$.serve.trusted_hosts[1]", "empty hostname") {
		t.Fatalf("trusted_hosts empty value diagnostic missing: %+v", diagnostics)
	}

	document["serve"].(map[string]any)["trusted_hosts"] = []any{"console.example", 1}
	writeValidationConfig(t, home, document)
	diagnostics = ValidateConfig(home)
	if !hasDiagnostic(diagnostics, "error", "$.serve.trusted_hosts[1]", "string") {
		t.Fatalf("trusted_hosts type diagnostic missing: %+v", diagnostics)
	}
}

func TestConfigValidateTerminalRequiresTokenWhenEnabled(t *testing.T) {
	home, document := validValidationConfig(t)
	document["terminal"] = map[string]any{
		"enabled": true,
		"token":   "",
		"shells": map[string]any{
			"shell": map[string]any{
				"command": []string{"powershell.exe", "-NoLogo"},
				"cwd":     home,
			},
		},
		"scrollback": 10000,
	}
	writeValidationConfig(t, home, document)
	diagnostics := ValidateConfig(home)
	if !hasDiagnostic(diagnostics, "error", "$.terminal.token", "enabled=true") {
		t.Fatalf("enabled + 空 token の診断がありません: %+v", diagnostics)
	}

	document["terminal"].(map[string]any)["token"] = "secret"
	writeValidationConfig(t, home, document)
	diagnostics = ValidateConfig(home)
	for _, diagnostic := range diagnostics {
		if strings.HasPrefix(diagnostic.Path, "$.terminal") && diagnostic.Level == "error" {
			t.Fatalf("正しい terminal 設定が拒否されました: %+v", diagnostics)
		}
	}
}

func TestServeRejectsEnabledTerminalWithoutTokenBeforeListen(t *testing.T) {
	err := Serve(Config{
		Terminal: TerminalConfig{Enabled: true},
	}, io.Discard, ServeOptions{})
	if err == nil || !strings.Contains(err.Error(), "terminal.token") {
		t.Fatalf("serve が enabled + 空 token を拒否しません: %v", err)
	}
}

func hasDiagnostic(diagnostics []ConfigDiagnostic, level, path, message string) bool {
	for _, diagnostic := range diagnostics {
		if diagnostic.Level == level && diagnostic.Path == path && strings.Contains(diagnostic.Message, message) {
			return true
		}
	}
	return false
}

func TestWriteConfigAtomicKeepsOneBackup(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, "config.json")
	if err := os.WriteFile(path, []byte("old\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writeConfigAtomic(path, []byte("new\n")); err != nil {
		t.Fatal(err)
	}
	current, err := os.ReadFile(path)
	if err != nil || string(current) != "new\n" {
		t.Fatalf("現在世代: %q %v", current, err)
	}
	backup, err := os.ReadFile(path + ".bak")
	if err != nil || string(backup) != "old\n" {
		t.Fatalf("backup: %q %v", backup, err)
	}
	if err := writeConfigAtomic(path, []byte("newer\n")); err != nil {
		t.Fatal(err)
	}
	backup, err = os.ReadFile(path + ".bak")
	if err != nil || string(backup) != "new\n" {
		t.Fatalf("1 世代 backup: %q %v", backup, err)
	}
	matches, err := filepath.Glob(filepath.Join(home, ".config.json.tmp-*"))
	if err != nil || len(matches) != 0 {
		t.Fatalf("一時ファイルが残っています: %v %v", matches, err)
	}
}
