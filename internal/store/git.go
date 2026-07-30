package store

import (
	"bytes"
	"fmt"
	"os/exec"
	"strings"
)

const outputTailBytes = 8 * 1024

var gitIdentity = []string{
	"-c", "user.name=know",
	"-c", "user.email=know@constellation.local",
	"-c", "commit.gpgsign=false",
}

type gitResult struct {
	ExitCode int
	Stdout   string
	Stderr   string
}

func outputTail(stdout, stderr string) string {
	combined := strings.TrimRight(strings.Join(nonemptyStrings(stdout, stderr), "\n"), "\r\n")
	if len(combined) <= outputTailBytes {
		return combined
	}
	return combined[len(combined)-outputTailBytes:]
}

func nonemptyStrings(values ...string) []string {
	result := make([]string, 0, len(values))
	for _, value := range values {
		if value != "" {
			result = append(result, value)
		}
	}
	return result
}

func runGit(cwd string, args []string, accepted ...int) (gitResult, error) {
	if len(accepted) == 0 {
		accepted = []int{0}
	}
	command := exec.Command("git", args...)
	command.Dir = cwd
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	command.Stdout = &stdout
	command.Stderr = &stderr
	err := command.Run()
	exitCode := 0
	if err != nil {
		if exitError, ok := err.(*exec.ExitError); ok {
			exitCode = exitError.ExitCode()
		} else {
			return gitResult{}, wrapError("git", "git を起動できません", err)
		}
	}
	result := gitResult{ExitCode: exitCode, Stdout: stdout.String(), Stderr: stderr.String()}
	for _, code := range accepted {
		if exitCode == code {
			return result, nil
		}
	}
	detail := outputTail(result.Stdout, result.Stderr)
	message := fmt.Sprintf("git %s が失敗しました", strings.Join(args, " "))
	if detail != "" {
		message += ":\n" + detail
	}
	return gitResult{}, newError("git", message)
}
