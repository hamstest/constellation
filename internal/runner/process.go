package runner

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const isWindows = runtime.GOOS == "windows"

// 子プロセスへ渡す環境変数(旧 akasha spec §2 の最小セットを移植)。
// allowlist に書くのは変数「名」だけで、値は OS 環境変数からのみ取る。
var baseEnvWindows = []string{
	"USERPROFILE",
	"PATH",
	"PATHEXT",
	"SYSTEMROOT",
	"COMSPEC",
	"APPDATA",
	"LOCALAPPDATA",
	"TEMP",
	"TMP",
}

var baseEnvUnix = []string{"HOME", "PATH", "TERM", "LANG", "LC_ALL"}

func baseEnvNames() []string {
	if isWindows {
		return baseEnvWindows
	}
	return baseEnvUnix
}

// buildEnv は allowlist(+ 基底セット)に載る環境変数だけを "K=V" 形式で返す。
func buildEnv(allowlist []string) []string {
	key := func(name string) string {
		if isWindows {
			return strings.ToUpper(name)
		}
		return name
	}
	wanted := map[string]bool{}
	for _, name := range baseEnvNames() {
		wanted[key(name)] = true
	}
	for _, name := range allowlist {
		wanted[key(name)] = true
	}
	env := []string{}
	for _, entry := range os.Environ() {
		index := strings.IndexByte(entry, '=')
		if index <= 0 {
			continue
		}
		if wanted[key(entry[:index])] {
			env = append(env, entry)
		}
	}
	return env
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// which は PATH / PATHEXT で実行ファイルを解決する(Windows の npm 系 CLI は .cmd 実体)。
// 見つからなければ空文字を返す。
func which(command string) (string, error) {
	hasSeparator := strings.ContainsAny(command, `/\`)
	extensions := []string{""}
	if isWindows {
		raw := os.Getenv("PATHEXT")
		if raw == "" {
			raw = ".COM;.EXE;.BAT;.CMD"
		}
		extensions = nil
		for _, item := range strings.Split(raw, ";") {
			if item != "" {
				extensions = append(extensions, item)
			}
		}
	}
	bases := []string{}
	if hasSeparator || filepath.IsAbs(command) {
		bases = append(bases, command)
	} else {
		for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
			if dir != "" {
				bases = append(bases, filepath.Join(dir, command))
			}
		}
	}
	candidates := []string{}
	for _, base := range bases {
		// Windows は拡張子付きの実体を先に見る。npm 系 CLI は同じディレクトリに
		// 拡張子無しの sh スクリプトと `.cmd` を並べて置くため、拡張子無しを先に拾うと
		// CreateProcess できない実体を選んでしまい、`.cmd` 用の COMSPEC 経路にも入らない(実測: codex)。
		if isWindows {
			for _, extension := range extensions {
				candidates = append(candidates, base+strings.ToLower(extension))
			}
			candidates = append(candidates, base)
			continue
		}
		candidates = append(candidates, base)
		for _, extension := range extensions {
			candidates = append(candidates, base+strings.ToLower(extension))
		}
	}
	for _, candidate := range candidates {
		if exists(candidate) {
			return candidate, nil
		}
	}
	return "", nil
}

// Launch は実際に spawn する実行ファイルと引数。
type Launch struct {
	File string   `json:"file"`
	Args []string `json:"args"`
}

// resolveLaunch は argv を実際に spawn できる形へ落とす。
// Windows では `.cmd` / `.bat`(npm 系 CLI の実体)を直接 CreateProcess できないため COMSPEC 経由にする。
func resolveLaunch(argv []string) (Launch, error) {
	if len(argv) == 0 {
		return Launch{}, newError("exec", "argv が空です")
	}
	command := argv[0]
	args := append([]string{}, argv[1:]...)
	resolved, err := which(command)
	if err != nil {
		return Launch{}, err
	}
	if resolved == "" {
		return Launch{File: command, Args: args}, nil
	}
	if isWindows && isShellScript(resolved) {
		shell := os.Getenv("COMSPEC")
		if shell == "" {
			shell = "cmd.exe"
		}
		return Launch{File: shell, Args: append([]string{"/d", "/s", "/c", resolved}, args...)}, nil
	}
	return Launch{File: resolved, Args: args}, nil
}

func isShellScript(path string) bool {
	lower := strings.ToLower(path)
	return strings.HasSuffix(lower, ".cmd") || strings.HasSuffix(lower, ".bat")
}

// waitForDeath は pid が消えるまで待つ。
func waitForDeath(pid int, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if !isAlive(pid) {
			return true
		}
		time.Sleep(50 * time.Millisecond)
	}
	return !isAlive(pid)
}
