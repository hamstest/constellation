//go:build windows

package runner

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const jobObjectQuery = 0x0004

// jobBasicProcessIDList は JOBOBJECT_BASIC_PROCESS_ID_LIST(x/sys/windows には型定義が無い)。
type jobBasicProcessIDList struct {
	NumberOfAssignedProcesses uint32
	NumberOfProcessIDsInList  uint32
	ProcessIDList             [256]uintptr
}

// cancel が「木を殺せた」だけでなく、実際に Job Object へ木が入っていることを確かめる。
// (プロセスだけを Terminate しても KILL_ON_JOB_CLOSE で子孫は落ちるため、
// 生存検査だけでは Job 経路を通ったことの証明にならない。)
func TestJobObjectHoldsProcessTree(t *testing.T) {
	env := setup(t)
	commandProfile(t, env, "tree", helperBinary, "tree", "{run_dir}")
	input := writeContract(t, env, "木を作る依頼")

	runID, _ := startCLI(t, env, "start", "--profile", "tree", "--input", input, "--workspace", env.workspace)

	grandchild := 0
	waitUntil(30*time.Second, func() bool {
		raw, err := os.ReadFile(filepath.Join(runRoot(env.home, runID), "child.pid"))
		if err != nil {
			return false
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
		if err != nil {
			return false
		}
		grandchild = pid
		return true
	})
	if grandchild <= 0 {
		t.Fatalf("孫プロセスの pid が取れません")
	}
	execPid, err := readPid(env.home, runID)
	if err != nil || execPid == 0 {
		t.Fatalf("_exec の pid が取れません: %v", err)
	}

	// cancel と同じ手順(pidfile の pid から名前を組み立てて OpenJobObject)で Job を掴む。
	job, err := openJobObject(jobObjectQuery|windows.SYNCHRONIZE, jobObjectName(runID, execPid))
	if err != nil {
		t.Fatalf("Job Object を開けません(%s): %v", jobObjectName(runID, execPid), err)
	}
	defer windows.CloseHandle(job)

	var list jobBasicProcessIDList
	var returned uint32
	if err := windows.QueryInformationJobObject(
		job,
		windows.JobObjectBasicProcessIdList,
		uintptr(unsafe.Pointer(&list)),
		uint32(unsafe.Sizeof(list)),
		&returned,
	); err != nil {
		t.Fatalf("Job Object を照会できません: %v", err)
	}
	assigned := map[int]bool{}
	for index := uint32(0); index < list.NumberOfProcessIDsInList; index++ {
		assigned[int(list.ProcessIDList[index])] = true
	}
	// `_exec`(木の起点)・アダプタ・孫の 3 プロセスが同じ Job に入っている。
	if !assigned[execPid] {
		t.Fatalf("_exec が Job に入っていません: pid %d / %v", execPid, assigned)
	}
	if !assigned[grandchild] {
		t.Fatalf("孫プロセスが Job に入っていません: pid %d / %v", grandchild, assigned)
	}
	if list.NumberOfAssignedProcesses < 3 {
		t.Fatalf("Job に木が入っていません: %d プロセス", list.NumberOfAssignedProcesses)
	}

	if err := killTree(runID, execPid); err != nil {
		t.Fatalf("Job 経由で停止できません: %v", err)
	}
	for _, pid := range []int{execPid, grandchild} {
		if !waitUntil(10*time.Second, func() bool { return !isAlive(pid) }) {
			t.Fatalf("プロセスが残っています: %d", pid)
		}
	}
}
