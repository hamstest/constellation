//go:build windows

package runner

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// I-0006 の回帰試験。
//
// Windows では npm 系のモデル CLI が `.cmd` 実体で入るため、アダプタが組み立てた argv は
// cmd.exe のコマンドラインへ畳まれてから子へ渡る。claude の `--mcp-config` / `--settings` や
// codex の `-c` は JSON/TOML を 1 引数に詰めるので、この往復で引用が壊れると
// 「設定が黙って無視される」形で失敗する(claude は -p で不正な settings を無警告で捨てる)。
// 実 CLI を起動せず、引数をそのまま返すヘルパを `.cmd` 越しに呼んで往復を検査する。

// writeCmdShim は引数をそのまま helper へ渡す `.cmd` を作る。
func writeCmdShim(t *testing.T, dir string) string {
	t.Helper()
	path := filepath.Join(dir, "shim.cmd")
	body := "@echo off\r\n\"" + helperBinary + "\" %*\r\n"
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("shim を書けません: %v", err)
	}
	return path
}

func TestWhichPrefersExtensionOverExtensionlessScript(t *testing.T) {
	// npm は `codex`(sh スクリプト・拡張子無し)と `codex.cmd` を同じディレクトリに置く。
	// 拡張子無しを選ぶと CreateProcess できず、`.cmd` 用の COMSPEC 経路にも入らない。
	dir := t.TempDir()
	for _, name := range []string{"probe-cli", "probe-cli.cmd"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("@echo off\r\n"), 0o644); err != nil {
			t.Fatalf("ダミーを書けません: %v", err)
		}
	}
	t.Setenv("PATH", dir)
	t.Setenv("PATHEXT", ".COM;.EXE;.BAT;.CMD")

	resolved, err := which("probe-cli")
	if err != nil {
		t.Fatalf("which が失敗しました: %v", err)
	}
	if want := filepath.Join(dir, "probe-cli.cmd"); resolved != want {
		t.Fatalf("拡張子付きを優先していません\n got: %s\nwant: %s", resolved, want)
	}

	launch, err := resolveLaunch([]string{"probe-cli", "-x"})
	if err != nil {
		t.Fatalf("resolveLaunch が失敗しました: %v", err)
	}
	if !isComspec(launch.File) {
		t.Fatalf(".cmd は COMSPEC 経由になるはず: %s", launch.File)
	}
}

func TestComspecPreservesJSONArguments(t *testing.T) {
	env := setup(t)
	shim := writeCmdShim(t, env.home)

	// 実アダプタが出す形そのまま(claude の --mcp-config / --settings、codex の -c)。
	wanted := []string{
		`{"mcpServers":{"know":{"command":"C:\\bin\\know.exe","args":["--store","C:\\store","mcp","--log","C:\\runs\\r1\\mcp.jsonl"]}}}`,
		`{"permissions":{"deny":["Edit(secret.txt)","Edit(**/secret.txt)"]}}`,
		`mcp_servers.know.command="C:\\bin\\know.exe"`,
		`mcp_servers.know.args=["mcp","--log","C:\\runs\\r1\\mcp.jsonl"]`,
		`mcp_servers.know.default_tools_approval_mode="approve"`,
		"空白 を 含む 引数",
	}
	commandProfile(t, env, "echoargs", append([]string{shim, "args"}, wanted...)...)
	input := writeContract(t, env, "引数の往復を見る")

	runID, _ := startCLI(t, env, "start", "--profile", "echoargs", "--input", input, "--workspace", env.workspace)
	status := mustWait(t, env, runID, 30*time.Second)
	if status.Status != StatusSucceeded {
		t.Fatalf("succeeded のはず: %s / %s", status.Status, readFileText(t, stderrPath(env.home, runID)))
	}

	var got []string
	raw := strings.TrimSpace(readFileText(t, outputPath(env.home, runID)))
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatalf("ヘルパの出力を読めません(%s): %v", raw, err)
	}
	if len(got) != len(wanted) {
		t.Fatalf("引数の数が違います\n got: %#v\nwant: %#v", got, wanted)
	}
	for index := range wanted {
		if got[index] != wanted[index] {
			t.Fatalf("引数 %d が壊れました\n got: %s\nwant: %s", index, got[index], wanted[index])
		}
	}
}
