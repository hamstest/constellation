//go:build !windows

package runner

import (
	"errors"
	"os/exec"
	"syscall"
)

// Unix ではプロセスグループで木を束ねる。
// `_exec` は Setsid で起動されるため自分自身がプロセスグループのリーダーで、
// 子(アダプタ)・孫は同じグループに属する。cancel は kill(-pid) でグループごと止める。

// superviseGroup は `_exec` 側の起点化。Unix は起動時の Setsid で完了しているため何もしない。
func superviseGroup(runID string) error {
	_ = runID
	return nil
}

// killTree はプロセスグループごと停止する。
func killTree(runID string, pid int) error {
	_ = runID
	if err := syscall.Kill(-pid, syscall.SIGKILL); err != nil {
		if errors.Is(err, syscall.ESRCH) {
			return nil
		}
		if err := syscall.Kill(pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
			return newError("cancel", "プロセスを停止できません: pid %d: %v", pid, err)
		}
	}
	return nil
}

func isAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	if err == nil {
		return true
	}
	return errors.Is(err, syscall.EPERM)
}

// detachAttr は親 CLI が終了しても走り続ける `_exec` の起動属性。
// Setsid により pid がプロセスグループ ID になる。
func detachAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setsid: true}
}

// newChildCommand はアダプタプロセスの起動コマンドを作る。
func newChildCommand(launch Launch) *exec.Cmd {
	return exec.Command(launch.File, launch.Args...)
}
