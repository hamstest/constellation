package forge

import (
	"bytes"
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

// GitResult is the result of running a git subcommand.
type GitResult struct {
	ExitCode int
	Stdout   string
	Stderr   string
}

const outputTailBytes = 8 * 1024

// OutputTail returns the trailing outputTailBytes bytes of stdout+stderr
// (joined with "\n", empty parts dropped, trailing whitespace trimmed) as a
// valid UTF-8 string. If the byte cut lands in the middle of a multi-byte
// rune, the leading partial bytes are dropped rather than turned into U+FFFD
// replacement characters.
func OutputTail(stdout, stderr string) string {
	parts := make([]string, 0, 2)
	if stdout != "" {
		parts = append(parts, stdout)
	}
	if stderr != "" {
		parts = append(parts, stderr)
	}
	combined := strings.TrimRightFunc(strings.Join(parts, "\n"), unicode.IsSpace)
	b := []byte(combined)
	if len(b) <= outputTailBytes {
		return combined
	}
	tail := b[len(b)-outputTailBytes:]
	tail = trimLeadingInvalidUTF8(tail)
	return string(tail)
}

func trimLeadingInvalidUTF8(b []byte) []byte {
	for len(b) > 0 {
		r, size := utf8.DecodeRune(b)
		if r == utf8.RuneError && size <= 1 {
			b = b[1:]
			continue
		}
		break
	}
	return b
}

// GIT_IDENTITY are the -c flags used for forge's own commits (config,
// meta.json, submit merges). Agent commits during collect use a distinct
// identity (forge-agent) — see lease.go.
var GIT_IDENTITY = []string{
	"-c", "user.name=forge",
	"-c", "user.email=forge@constellation.local",
	"-c", "commit.gpgsign=false",
}

var gitCommandObserver struct {
	sync.RWMutex
	fn func(string, []string)
}

// SetGitCommandObserverForTesting installs a process-local observer for git
// process starts and returns a restore function. It is intended for
// deterministic performance-contract tests.
func SetGitCommandObserverForTesting(observer func(string, []string)) func() {
	gitCommandObserver.Lock()
	previous := gitCommandObserver.fn
	gitCommandObserver.fn = observer
	gitCommandObserver.Unlock()
	return func() {
		gitCommandObserver.Lock()
		gitCommandObserver.fn = previous
		gitCommandObserver.Unlock()
	}
}

func observeGitCommand(cwd string, args []string) {
	gitCommandObserver.RLock()
	observer := gitCommandObserver.fn
	gitCommandObserver.RUnlock()
	if observer != nil {
		observer(cwd, append([]string(nil), args...))
	}
}

func containsInt(xs []int, v int) bool {
	for _, x := range xs {
		if x == v {
			return true
		}
	}
	return false
}

func gitExec(cwd string, args []string, accepted []int, input string, hasInput bool) (GitResult, error) {
	observeGitCommand(cwd, args)
	cmd := exec.Command("git", args...)
	cmd.Dir = cwd
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	if hasInput {
		cmd.Stdin = strings.NewReader(input)
	}
	runErr := cmd.Run()
	exitCode := 0
	if runErr != nil {
		if ee, ok := runErr.(*exec.ExitError); ok {
			exitCode = ee.ExitCode()
		} else {
			return GitResult{}, fmt.Errorf("git %s: %w", strings.Join(args, " "), runErr)
		}
	}
	stdout := outBuf.String()
	stderr := errBuf.String()
	if !containsInt(accepted, exitCode) {
		detail := OutputTail(stdout, stderr)
		msg := fmt.Sprintf("git %s が失敗しました", strings.Join(args, " "))
		if detail != "" {
			msg += ":\n" + detail
		}
		return GitResult{}, &ForgeError{Kind: "git", Msg: msg, Exit: 1}
	}
	return GitResult{ExitCode: exitCode, Stdout: stdout, Stderr: stderr}, nil
}

// Git runs git with the default accepted exit code {0}.
func Git(cwd string, args []string) (GitResult, error) {
	return gitExec(cwd, args, []int{0}, "", false)
}

// GitAccept runs git accepting any of the given exit codes without error.
func GitAccept(cwd string, args []string, accepted []int) (GitResult, error) {
	return gitExec(cwd, args, accepted, "", false)
}

// GitInput runs git feeding input on stdin.
func GitInput(cwd string, args []string, accepted []int, input string) (GitResult, error) {
	return gitExec(cwd, args, accepted, input, true)
}
