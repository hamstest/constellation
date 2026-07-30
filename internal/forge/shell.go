package forge

import (
	"bytes"
	"context"
	"os/exec"
	"runtime"
	"time"
)

// runShell runs command through the OS shell in dir, capturing stdout/stderr
// separately and never returning a Go error for a nonzero/failed exit — the
// caller (verify) always wants a result record, never a panic. exit is -1 if
// the process could not be run at all or was killed by a signal (mirrors
// execa's exitCode ?? -1).
func runShell(dir, command string) (stdout, stderr string, exit int) {
	return runShellContext(context.Background(), dir, command)
}

// runShellTimeout runs command through the OS shell and terminates it after
// timeout. A timed out command has exit code -1.
func runShellTimeout(dir, command string, timeout time.Duration) (stdout, stderr string, exit int) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return runShellContext(ctx, dir, command)
}

func runShellContext(ctx context.Context, dir, command string) (stdout, stderr string, exit int) {
	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		cmd = exec.CommandContext(ctx, "cmd", "/C", command)
	} else {
		cmd = exec.CommandContext(ctx, "sh", "-c", command)
	}
	cmd.Dir = dir
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	runErr := cmd.Run()
	exit = 0
	if runErr != nil {
		if ee, ok := runErr.(*exec.ExitError); ok {
			exit = ee.ExitCode()
		} else {
			exit = -1
		}
	}
	return outBuf.String(), errBuf.String(), exit
}
