//go:build windows

package runner

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Job Object でプロセス木を束ねる(design-c2 の cancel を taskkill ではなく正実装する)。
//
//   - `_exec` は起動直後に「run-id + 自分の pid」で名前を付けた Job Object を作り、自分自身を割り当てる。
//     子(アダプタ)・孫は既定で同じ Job を継承するため、木全体が 1 個のカーネルオブジェクトで表現される。
//   - JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE を立てるので、`_exec` が異常終了してハンドルが閉じても
//     残った子孫はカーネルが始末する(孤児プロセスが残らない)。
//   - cancel は別プロセス(CLI)なので、pidfile の pid から同じ名前を組み立てて OpenJobObject し、
//     TerminateJobObject で木ごと停止する。taskkill の外部呼び出しは行わない。
const (
	jobObjectTerminate = 0x0008
	stillActive        = 259
)

var (
	kernel32          = windows.NewLazySystemDLL("kernel32.dll")
	procOpenJobObject = kernel32.NewProc("OpenJobObjectW")

	// currentJob は `_exec` が自分を割り当てた Job のハンドル。
	// プロセスが生きている間は決して閉じない(閉じると KILL_ON_JOB_CLOSE で木が落ちる)。
	currentJob windows.Handle
)

// jobObjectName は run-id と `_exec` の pid から Job Object 名を決める。
// pid を含めるので、同じ run を resume で再実行しても前回の Job と衝突しない。
func jobObjectName(runID string, pid int) string {
	return fmt.Sprintf(`Local\constellation-runner-%s-%d`, runID, pid)
}

// superviseGroup は `_exec` 自身をプロセス木の起点にする。
func superviseGroup(runID string) error {
	name, err := windows.UTF16PtrFromString(jobObjectName(runID, os.Getpid()))
	if err != nil {
		return newError("exec", "Job Object 名を作れません: %v", err)
	}
	job, err := windows.CreateJobObject(nil, name)
	if err != nil {
		return newError("exec", "Job Object を作れません: %v", err)
	}
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(
		job,
		windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)),
		uint32(unsafe.Sizeof(info)),
	); err != nil {
		windows.CloseHandle(job)
		return newError("exec", "Job Object を設定できません: %v", err)
	}
	if err := windows.AssignProcessToJobObject(job, windows.CurrentProcess()); err != nil {
		windows.CloseHandle(job)
		return newError("exec", "Job Object に割り当てられません: %v", err)
	}
	currentJob = job
	return nil
}

func openJobObject(desiredAccess uint32, name string) (windows.Handle, error) {
	pointer, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return 0, err
	}
	handle, _, callErr := procOpenJobObject.Call(
		uintptr(desiredAccess),
		0,
		uintptr(unsafe.Pointer(pointer)),
	)
	if handle == 0 {
		return 0, callErr
	}
	return windows.Handle(handle), nil
}

// killTree は Job Object 経由で子孫ごと停止する。
func killTree(runID string, pid int) error {
	job, err := openJobObject(jobObjectTerminate|windows.SYNCHRONIZE, jobObjectName(runID, pid))
	if err == nil {
		defer windows.CloseHandle(job)
		if err := windows.TerminateJobObject(job, 1); err != nil {
			return newError("cancel", "Job Object を停止できません: %v", err)
		}
		return nil
	}
	// Job がまだ作られていない(起動直後)か、既に消えている場合は当該プロセスだけを止める。
	return terminateProcess(pid)
}

func terminateProcess(pid int) error {
	handle, err := windows.OpenProcess(windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		if errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
			return nil // 既に終了している
		}
		return newError("cancel", "プロセスを開けません: pid %d: %v", pid, err)
	}
	defer windows.CloseHandle(handle)
	if err := windows.TerminateProcess(handle, 1); err != nil {
		return newError("cancel", "プロセスを停止できません: pid %d: %v", pid, err)
	}
	return nil
}

func isAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
			return true
		}
		handle, err = windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
		if err != nil {
			return errors.Is(err, windows.ERROR_ACCESS_DENIED)
		}
		defer windows.CloseHandle(handle)
		return exitCodeIsActive(handle)
	}
	defer windows.CloseHandle(handle)
	state, waitErr := windows.WaitForSingleObject(handle, 0)
	if waitErr != nil {
		return exitCodeIsActive(handle)
	}
	return state == uint32(windows.WAIT_TIMEOUT)
}

func exitCodeIsActive(handle windows.Handle) bool {
	var code uint32
	if err := windows.GetExitCodeProcess(handle, &code); err != nil {
		return true
	}
	return code == stillActive
}

// detachAttr は親 CLI が終了しても走り続ける `_exec` の起動属性。
func detachAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{
		CreationFlags: windows.CREATE_NEW_PROCESS_GROUP | windows.DETACHED_PROCESS,
	}
}

// newChildCommand はアダプタプロセスの起動コマンドを作る。
// COMSPEC 経由(`.cmd` / `.bat`)のときは cmd.exe の引用規則に合わせてコマンドラインを自前で組む
// (Go の既定の引数エスケープは CRT 規則で、cmd.exe の解釈とは一致しないため)。
func newChildCommand(launch Launch) *exec.Cmd {
	command := exec.Command(launch.File, launch.Args...)
	attr := &syscall.SysProcAttr{HideWindow: true}
	if isComspec(launch.File) {
		attr.CmdLine = comspecCmdLine(launch)
	}
	command.SysProcAttr = attr
	return command
}

func isComspec(file string) bool {
	base := strings.ToLower(filepath.Base(file))
	return base == "cmd" || base == "cmd.exe"
}

// comspecCmdLine は `cmd.exe /d /s /c "..."` を組み立てる。
// /s があるので全体を囲む引用符 1 組は cmd 側で取り除かれる。
func comspecCmdLine(launch Launch) string {
	options := []string{}
	rest := launch.Args
	for len(rest) > 0 && strings.HasPrefix(rest[0], "/") {
		options = append(options, rest[0])
		if strings.EqualFold(rest[0], "/c") || strings.EqualFold(rest[0], "/k") {
			rest = rest[1:]
			break
		}
		rest = rest[1:]
	}
	quoted := make([]string, 0, len(rest))
	for _, arg := range rest {
		quoted = append(quoted, quoteForCmd(arg))
	}
	line := quoteForCmd(launch.File)
	if len(options) > 0 {
		line += " " + strings.Join(options, " ")
	}
	return line + ` "` + strings.Join(quoted, " ") + `"`
}

func quoteForCmd(arg string) string {
	if arg != "" && !strings.ContainsAny(arg, " \t\"&|<>^()") {
		return arg
	}
	return `"` + strings.ReplaceAll(arg, `"`, `\"`) + `"`
}
