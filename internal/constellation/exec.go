package constellation

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// command は 1 本の子プロセス起動。display() が dry-run と実行ログに出る「人間が手で叩ける形」。
type command struct {
	name  string // 表示名(forge / track / runner / know / git)
	bin   string // 実際に起動する実行ファイル
	args  []string
	dir   string
	stdin string
}

type execResult struct {
	stdout string
	stderr string
	exit   int
}

func quoteArg(arg string) string {
	if arg == "" {
		return `""`
	}
	if !strings.ContainsAny(arg, " \t\"") {
		return arg
	}
	return `"` + strings.ReplaceAll(arg, `"`, `\"`) + `"`
}

func (c command) display() string {
	parts := make([]string, 0, len(c.args)+1)
	parts = append(parts, c.name)
	for _, arg := range c.args {
		parts = append(parts, quoteArg(arg))
	}
	return strings.Join(parts, " ")
}

func (c command) exec() (execResult, error) {
	child := exec.Command(c.bin, c.args...)
	if c.dir != "" {
		child.Dir = c.dir
	}
	if c.stdin != "" {
		child.Stdin = strings.NewReader(c.stdin)
	}
	var stdout, stderr bytes.Buffer
	child.Stdout = &stdout
	child.Stderr = &stderr
	err := child.Run()
	result := execResult{stdout: stdout.String(), stderr: stderr.String()}
	if err != nil {
		var exitError *exec.ExitError
		if errors.As(err, &exitError) {
			result.exit = exitError.ExitCode()
			return result, nil
		}
		return result, newError("exec", "%s を起動できません: %v", c.name, err)
	}
	return result, nil
}

// message は失敗した子コマンドの説明(stderr 優先)。
func (r execResult) message() string {
	if text := strings.TrimSpace(r.stderr); text != "" {
		return text
	}
	return strings.TrimSpace(r.stdout)
}

// tools は CLI 等価表示と、プロセス境界が必要な runner 操作用のバイナリ解決を持つ。
// 解決順は config の明示パス > PATH。見つからないドメインは tolerant に扱う(あるものだけで動作)。
type tools struct {
	cfg      Config
	resolved map[string]string
	missing  map[string]bool
	warnings []string
	loaders  domainLoaders
}

func newTools(cfg Config) *tools {
	return &tools{
		cfg: cfg, resolved: map[string]string{}, missing: map[string]bool{},
		loaders: defaultDomainLoaders(),
	}
}

func (t *tools) warn(message string) {
	if !containsString(t.warnings, message) {
		t.warnings = append(t.warnings, message)
	}
}

// bin は名前からバイナリを解決する。見つからなければ ok=false(警告を 1 度だけ積む)。
func (t *tools) bin(name string) (string, bool) {
	if path, ok := t.resolved[name]; ok {
		return path, true
	}
	if t.missing[name] {
		return "", false
	}
	if explicit := t.cfg.Bins[name]; explicit != "" {
		path := absolute(expandUser(explicit))
		if _, err := os.Stat(path); err == nil {
			t.resolved[name] = path
			return path, true
		}
		t.missing[name] = true
		t.warn(name + " バイナリがありません(config.bins): " + path)
		return "", false
	}
	path, err := exec.LookPath(name)
	if err != nil {
		t.missing[name] = true
		t.warn(name + " バイナリが PATH にありません(このドメインは集計から外します)")
		return "", false
	}
	t.resolved[name] = path
	return path, true
}

func (t *tools) command(name string, args ...string) (command, bool) {
	path, ok := t.bin(name)
	if !ok {
		return command{}, false
	}
	return command{name: name, bin: path, args: args}, true
}

// track は tracker home を常に明示する(呼び出し元の cwd に依存しない)。
func (t *tools) track(args ...string) (command, bool) {
	return t.command("track", append([]string{"--home", t.cfg.TrackerHome}, args...)...)
}

// forge は対象リポジトリを -C で明示する。
func (t *tools) forge(repo string, args ...string) (command, bool) {
	return t.command("forge", append([]string{"-C", repo}, args...)...)
}

// runner は runner home を常に明示する。
func (t *tools) runner(args ...string) (command, bool) {
	return t.command("runner", append([]string{"--home", t.cfg.RunnerHome}, args...)...)
}

func writeFileAll(path, content string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(content), 0o644)
}
