package runner

import (
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// run の状態。
const (
	StatusRunning       = "running"
	StatusSucceeded     = "succeeded"
	StatusFailed        = "failed"
	StatusBlocked       = "blocked"
	StatusCancelled     = "cancelled"
	StatusInvalidOutput = "invalid_output"
)

// ResumeMark は manifest 側の resume 履歴。
type ResumeMark struct {
	Attempt        int      `json:"attempt"`
	At             string   `json:"at"`
	ContractPath   string   `json:"contract_path"`
	ContractSHA256 string   `json:"contract_sha256"`
	Argv           []string `json:"argv"`
}

// StatusResume は status 側の resume 履歴。
type StatusResume struct {
	Attempt int    `json:"attempt"`
	At      string `json:"at"`
}

// Manifest は run が「何を知らされて走ったか」の完全な再現情報。
type Manifest struct {
	RunID     string `json:"run_id"`
	CreatedAt string `json:"created_at"`
	// RerunOf は cst rerun が複製元として指定した run。通常の start では省略する。
	RerunOf *string `json:"rerun_of,omitempty"`
	// Profile は解決後の表示名。project 固有なら `<project>/<name>`。
	Profile string `json:"profile"`
	// ProfilePath は実際に読み込んだ JSON ファイル。
	ProfilePath string `json:"profile_path"`
	// ProfileResolved は解決済みプロファイル。
	ProfileResolved Profile `json:"profile_resolved"`
	Adapter         string  `json:"adapter"`
	// Argv はアダプタが組み立てた実 argv。
	Argv []string `json:"argv"`
	// Exec は実際に spawn した実行ファイルと引数(Windows の .cmd は COMSPEC 経由になる)。
	Exec      Launch `json:"exec"`
	Workspace string `json:"workspace"`
	// Project は依頼側から渡された project label。未指定なら null。
	Project *string `json:"project"`
	// Task は上位(tracker / constellation)の参照。runner にとっては不透明。
	Task           *string          `json:"task"`
	ContractPath   string           `json:"contract_path"`
	ContractSHA256 string           `json:"contract_sha256"`
	InputSHA256    string           `json:"input_sha256"`
	Knowledge      *KnowledgeRecord `json:"knowledge"`
	// SkillsDir は skill のネイティブ配置先(I-0025)。持たないアダプタでは空。
	SkillsDir string `json:"skills_dir"`
	// PlacedSkills は run 開始前に runner 自身が配置した skill。
	// 終了時にこの記録の分だけを撤去する(既存ディレクトリのためスキップした分は含まない)。
	PlacedSkills     []PlacedSkill `json:"placed_skills"`
	Warnings         []string      `json:"warnings"`
	SessionID        *string       `json:"session_id"`
	SessionIDPattern *string       `json:"session_id_pattern"`
	OutputContract   []string      `json:"output_contract"`
	ResultSource     string        `json:"result_source"`
	Resumes          []ResumeMark  `json:"resumes"`
}

// Blocked は blocked の理由と選択肢。
type Blocked struct {
	Detail string `json:"detail"`
}

// RunStatus は `status.json` の内容。
type RunStatus struct {
	Status    string         `json:"status"`
	Exit      *int           `json:"exit"`
	Pid       *int           `json:"pid"`
	SessionID *string        `json:"session_id"`
	StartedAt string         `json:"started_at"`
	EndedAt   *string        `json:"ended_at"`
	Attempts  int            `json:"attempts"`
	Blocked   *Blocked       `json:"blocked"`
	Note      *string        `json:"note"`
	Resumes   []StatusResume `json:"resumes"`
}

// AttemptRecord は `_exec <run-id> --attempt <n>` が読む 1 回分の起動指示。
type AttemptRecord struct {
	Attempt          int      `json:"attempt"`
	Argv             []string `json:"argv"`
	File             string   `json:"file"`
	Args             []string `json:"args"`
	Cwd              string   `json:"cwd"`
	InputPath        string   `json:"input_path"`
	EnvAllowlist     []string `json:"env_allowlist"`
	SessionID        *string  `json:"session_id"`
	SessionIDPattern *string  `json:"session_id_pattern"`
	OutputContract   []string `json:"output_contract"`
}

func manifestPath(home, runID string) string {
	return filepath.Join(runRoot(home, runID), "manifest.json")
}

func statusPath(home, runID string) string {
	return filepath.Join(runRoot(home, runID), "status.json")
}

func pidPath(home, runID string) string {
	return filepath.Join(runRoot(home, runID), "pid")
}

func attemptPath(home, runID string, attempt int) string {
	return filepath.Join(runRoot(home, runID), "exec-"+strconv.Itoa(attempt)+".json")
}

func outputPath(home, runID string) string {
	return filepath.Join(runRoot(home, runID), "output.log")
}

func stderrPath(home, runID string) string {
	return filepath.Join(runRoot(home, runID), "stderr.log")
}

func sectionsPath(home, runID string) string {
	return filepath.Join(runRoot(home, runID), "sections.json")
}

func inputPath(home, runID string) string {
	return filepath.Join(runRoot(home, runID), "input.md")
}

func readManifest(home, runID string) (Manifest, error) {
	var manifest Manifest
	found, err := readJSON(manifestPath(home, runID), &manifest)
	if err != nil {
		return Manifest{}, err
	}
	if !found {
		return Manifest{}, newError("record", "run がありません: %s", runID)
	}
	return manifest, nil
}

func readStatus(home, runID string) (RunStatus, error) {
	var status RunStatus
	found, err := readJSON(statusPath(home, runID), &status)
	if err != nil {
		return RunStatus{}, err
	}
	if !found {
		return RunStatus{}, newError("record", "run がありません: %s", runID)
	}
	return status, nil
}

func writeStatus(home, runID string, status RunStatus) error {
	return writeJSON(statusPath(home, runID), status)
}

func readSections(home, runID string) (*SectionsRecord, error) {
	var record SectionsRecord
	found, err := readJSON(sectionsPath(home, runID), &record)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, nil
	}
	return &record, nil
}

// readPid は pidfile を読む。無ければ 0。
func readPid(home, runID string) (int, error) {
	raw, err := os.ReadFile(pidPath(home, runID))
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		return 0, nil
	}
	return pid, nil
}

func listRunIDs(home string) ([]string, error) {
	entries, err := os.ReadDir(runsRoot(home))
	if err != nil {
		if os.IsNotExist(err) {
			return []string{}, nil
		}
		return nil, err
	}
	ids := []string{}
	for _, entry := range entries {
		if runIDPattern.MatchString(entry.Name()) {
			ids = append(ids, entry.Name())
		}
	}
	sort.Strings(ids)
	return ids, nil
}

// orphanGrace は pid がまだ記録されていない起動直後を「消えた」と誤判定しないための猶予。
const orphanGrace = 60 * time.Second

// reconcileRun は running のまま `_exec` が消えている run を failed へ落とす。
// pid 検査の後に status.json を読み直し、終了直後の正常な書き込みを潰さない。
func reconcileRun(home, runID string) (RunStatus, error) {
	status, err := readStatus(home, runID)
	if err != nil {
		return RunStatus{}, err
	}
	if status.Status != StatusRunning {
		return status, nil
	}
	pid, err := readPid(home, runID)
	if err != nil {
		return RunStatus{}, err
	}
	if pid == 0 && status.Pid != nil {
		pid = *status.Pid
	}
	if pid == 0 {
		started, parseErr := time.Parse(time.RFC3339, status.StartedAt)
		if parseErr != nil || time.Since(started) < orphanGrace {
			return status, nil
		}
	} else if isAlive(pid) {
		return status, nil
	}
	latest, err := readStatus(home, runID)
	if err != nil {
		return RunStatus{}, err
	}
	if latest.Status != StatusRunning {
		return latest, nil
	}
	latest.Status = StatusFailed
	latest.Exit = nil
	latest.EndedAt = stringPtr(nowStamp())
	latest.Note = stringPtr("_exec プロセスが記録を残さずに消えました")
	if err := writeStatus(home, runID, latest); err != nil {
		return RunStatus{}, err
	}
	return latest, nil
}

func countRunning(home string) (int, error) {
	ids, err := listRunIDs(home)
	if err != nil {
		return 0, err
	}
	running := 0
	for _, runID := range ids {
		status, err := reconcileRun(home, runID)
		if err != nil {
			continue
		}
		if status.Status == StatusRunning {
			running++
		}
	}
	return running, nil
}

// RunSummary は list の 1 行。
type RunSummary struct {
	RunID     string  `json:"run_id"`
	Status    string  `json:"status"`
	Exit      *int    `json:"exit"`
	Adapter   string  `json:"adapter"`
	Profile   string  `json:"profile"`
	Project   *string `json:"project"`
	Task      *string `json:"task"`
	StartedAt string  `json:"started_at"`
	EndedAt   *string `json:"ended_at"`
}

// ListRuns returns the same run summaries used by `runner list`.
func ListRuns(home string) ([]RunSummary, error) {
	ids, err := listRunIDs(home)
	if err != nil {
		return nil, err
	}
	summaries := []RunSummary{}
	for _, runID := range ids {
		var manifest Manifest
		found, err := readJSON(manifestPath(home, runID), &manifest)
		if err != nil || !found {
			continue
		}
		status, err := reconcileRun(home, runID)
		if err != nil {
			continue
		}
		summaries = append(summaries, RunSummary{
			RunID:     runID,
			Status:    status.Status,
			Exit:      status.Exit,
			Adapter:   manifest.Adapter,
			Profile:   manifest.Profile,
			Project:   manifest.Project,
			Task:      manifest.Task,
			StartedAt: status.StartedAt,
			EndedAt:   status.EndedAt,
		})
	}
	return summaries, nil
}

func listRuns(home string) ([]RunSummary, error) { return ListRuns(home) }

// TailStreamOut / TailStreamErr は TailRun が読む捕捉ログの別(`runner tail` の既定 / --stderr)。
const (
	TailStreamOut = "out"
	TailStreamErr = "err"
)

// TailRun returns the same tail text used by `runner tail`(読み取りのみ)。
// stream は "out"(既定)/ "err"。lines が 1 未満なら CLI と同じ既定 40 行。
func TailRun(home, runID, stream string, lines int) (string, error) {
	if _, err := assertRunID(runID); err != nil {
		return "", err
	}
	if lines < 1 {
		lines = 40
	}
	path := outputPath(home, runID)
	if stream == TailStreamErr {
		path = stderrPath(home, runID)
	}
	return tailFile(path, lines)
}

func tailFile(path string, lines int) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", err
	}
	all := strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n")
	if len(all) > 0 && all[len(all)-1] == "" {
		all = all[:len(all)-1]
	}
	if len(all) > lines {
		all = all[len(all)-lines:]
	}
	return strings.Join(all, "\n"), nil
}

func stringPtr(value string) *string {
	return &value
}

func intPtr(value int) *int {
	return &value
}
