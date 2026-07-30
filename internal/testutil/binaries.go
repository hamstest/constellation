// Package testutil provides process-E2E helpers shared by package TestMain functions.
package testutil

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"time"
)

// BuildBinary builds a command once into a directory shared by all test
// packages launched by the same `go test` parent process. A filesystem lock
// prevents concurrent package TestMain functions from linking the same command.
func BuildBinary(moduleRoot, name, packagePath string) (string, error) {
	suffix := ""
	if runtime.GOOS == "windows" {
		suffix = ".exe"
	}
	sessionDir := filepath.Join(moduleRoot, ".testbin", strconv.Itoa(os.Getppid()))
	if err := os.MkdirAll(sessionDir, 0o755); err != nil {
		return "", err
	}
	target := filepath.Join(sessionDir, name+suffix)
	lock := target + ".lock"
	deadline := time.Now().Add(3 * time.Minute)
	for {
		if info, err := os.Stat(target); err == nil && info.Size() > 0 {
			return target, nil
		}
		if err := os.Mkdir(lock, 0o755); err == nil {
			break
		} else if !os.IsExist(err) {
			return "", err
		}
		if time.Now().After(deadline) {
			return "", fmt.Errorf("test binary build lock timed out: %s", lock)
		}
		time.Sleep(50 * time.Millisecond)
	}
	defer os.RemoveAll(lock)
	if info, err := os.Stat(target); err == nil && info.Size() > 0 {
		return target, nil
	}

	temp := target + fmt.Sprintf(".tmp-%d", os.Getpid())
	defer os.Remove(temp)
	command := exec.Command("go", "build", "-buildvcs=false", "-o", temp, packagePath)
	command.Dir = moduleRoot
	if output, err := command.CombinedOutput(); err != nil {
		return "", fmt.Errorf("go build %s: %w\n%s", packagePath, err, output)
	}
	if err := os.Rename(temp, target); err != nil {
		return "", err
	}
	return target, nil
}
