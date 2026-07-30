package runner

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// StartOptions は `runner start` の入力。
type StartOptions struct {
	Home      string
	Profile   string
	Input     string
	Project   string
	Knowledge []string
	Workspace string
	Task      string
	// rerun 用の内部入力。通常の runner start はゼロ値のまま使う。
	RerunOf            string
	PrecomposedInput   bool
	InheritedKnowledge *KnowledgeRecord
	ContractSHA256     string
}

// StartResult は start の結果。
type StartResult struct {
	RunID     string
	RunDir    string
	Warnings  []string
	SessionID string
}

func readContract(path string) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", newError("cli", "契約ファイルがありません: %s", path)
		}
		return "", err
	}
	return string(raw), nil
}

func assertEntry() (string, error) {
	entry, err := runnerEntry()
	if err != nil {
		return "", err
	}
	if _, statErr := os.Stat(entry); statErr != nil {
		return "", newError("exec", "runner の実行エントリがありません: %s", entry)
	}
	return entry, nil
}

// spawnExec は `_exec <run-id>` を detach 起動する。
// stdio はファイルへ落とすので、親(CLI)が終了しても走り続ける。
// Unix は Setsid で pid がプロセスグループ ID になり、Windows は `_exec` 側が Job Object を作る。
func spawnExec(home, runID string, attempt int) (int, error) {
	entry, err := assertEntry()
	if err != nil {
		return 0, err
	}
	log, err := os.OpenFile(filepath.Join(runRoot(home, runID), "exec.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return 0, err
	}
	defer log.Close()

	command := exec.Command(entry, "_exec", runID, "--attempt", strconv.Itoa(attempt), "--home", home)
	command.Dir = home
	command.Stdin = nil
	command.Stdout = log
	command.Stderr = log
	command.Env = os.Environ()
	command.SysProcAttr = detachAttr()
	if err := command.Start(); err != nil {
		return 0, newError("exec", "_exec を起動できませんでした: %v", err)
	}
	pid := command.Process.Pid
	// 親は待たない(detach)。ハンドルだけ解放する。
	_ = command.Process.Release()
	if err := os.WriteFile(pidPath(home, runID), []byte(strconv.Itoa(pid)+"\n"), 0o644); err != nil {
		return 0, err
	}
	return pid, nil
}

func newRunDir(home string) (string, string, error) {
	if err := os.MkdirAll(runsRoot(home), 0o755); err != nil {
		return "", "", err
	}
	for attempt := 0; attempt < 20; attempt++ {
		runID := newRunID(time.Now())
		dir := runRoot(home, runID)
		err := os.Mkdir(dir, 0o755)
		if err == nil {
			return runID, dir, nil
		}
		if !os.IsExist(err) {
			return "", "", err
		}
	}
	return "", "", newError("run", "run-id を採番できませんでした")
}

type attemptInput struct {
	home             string
	runID            string
	profile          Profile
	argv             []string
	workspace        string
	sessionID        string
	sessionIDPattern string
	attempt          int
	inputPath        string
}

func buildAttempt(options attemptInput) (AttemptRecord, error) {
	launch, err := resolveLaunch(options.argv)
	if err != nil {
		return AttemptRecord{}, err
	}
	record := AttemptRecord{
		Attempt:          options.attempt,
		Argv:             options.argv,
		File:             launch.File,
		Args:             launch.Args,
		Cwd:              options.workspace,
		InputPath:        options.inputPath,
		EnvAllowlist:     options.profile.EnvAllowlist,
		SessionID:        optionalString(options.sessionID),
		SessionIDPattern: optionalString(options.sessionIDPattern),
		OutputContract:   options.profile.OutputContract,
	}
	if err := writeJSON(attemptPath(options.home, options.runID, options.attempt), record); err != nil {
		return AttemptRecord{}, err
	}
	return record, nil
}

// startRun は入力を合成して `_exec` を detach 起動する。
func startRun(options StartOptions) (StartResult, error) {
	home := options.Home
	resolvedProfile, err := resolveProfile(home, options.Profile, options.Project)
	if err != nil {
		return StartResult{}, err
	}
	profile := resolvedProfile.Profile
	config, err := loadRunnerConfig(home)
	if err != nil {
		return StartResult{}, err
	}
	running, err := countRunning(home)
	if err != nil {
		return StartResult{}, err
	}
	if running >= config.MaxConcurrent {
		return StartResult{}, newHoldError("concurrency",
			"同時実行上限に達しています(%d/%d)。キューは持たないので、完了を待つか cancel してください",
			running, config.MaxConcurrent)
	}
	if _, err := assertEntry(); err != nil {
		return StartResult{}, err
	}

	contractPath, err := filepath.Abs(options.Input)
	if err != nil {
		return StartResult{}, err
	}
	contract, err := readContract(contractPath)
	if err != nil {
		return StartResult{}, err
	}
	workspaceInput := options.Workspace
	if workspaceInput == "" {
		workspaceInput, err = os.Getwd()
		if err != nil {
			return StartResult{}, err
		}
	}
	workspace, err := filepath.Abs(workspaceInput)
	if err != nil {
		return StartResult{}, err
	}

	warnings := []string{}
	var knowledge *KnowledgeRecord
	knowledgeBodies := map[string]string{}
	if options.InheritedKnowledge != nil {
		inherited := *options.InheritedKnowledge
		knowledge = &inherited
	} else if profile.Knowledge != nil {
		knowledgeArgs := composeKnowledgeArgs(
			*profile.Knowledge,
			options.Project,
			contractPath,
			options.Knowledge,
			profile.KnowledgeBase,
		)
		selected := selectKnowledge(knowledgeArgs, workspace)
		knowledge = selected.Knowledge
		if selected.Warning != "" {
			warnings = append(warnings, selected.Warning)
		}
		bodies, bodyWarnings := resolveKnowledgeBodies(knowledge, workspace)
		knowledgeBodies = bodies
		warnings = append(warnings, bodyWarnings...)
	}

	runID, dir, err := newRunDir(home)
	if err != nil {
		return StartResult{}, err
	}
	input := contract
	if !options.PrecomposedInput {
		input = composeInput(contract, profile.OutputContract, knowledge, knowledgeBodies)
	}
	if err := os.WriteFile(inputPath(home, runID), []byte(input), 0o644); err != nil {
		return StartResult{}, err
	}
	// 起動直後から tail できるよう空ファイルを先に作る。
	if err := os.WriteFile(outputPath(home, runID), nil, 0o644); err != nil {
		return StartResult{}, err
	}
	if err := os.WriteFile(stderrPath(home, runID), nil, 0o644); err != nil {
		return StartResult{}, err
	}

	// skill の起動前ネイティブ配置(I-0025)。argv 組立の前に配置先を決め、`{skills_dir}` の
	// 解決に使う。配置自体も run を起動する前に済ませる(アダプタは起動時に skill を読む)。
	skillsDir := skillsDestination(profile, workspace)
	placedSkills, skillWarnings := placeSkills(knowledge, workspace, skillsDir)
	warnings = append(warnings, skillWarnings...)
	// 配置後の失敗は撤去してから返す(誰も撤去しない置きっぱなしを作らない)。
	fail := func(err error) (StartResult, error) {
		removePlacedSkills(placedSkills)
		return StartResult{}, err
	}

	plan := buildStartPlan(AdapterContext{
		Profile:   profile,
		RunID:     runID,
		RunDir:    dir,
		InputPath: inputPath(home, runID),
		Workspace: workspace,
		Home:      home,
		SkillsDir: skillsDir,
		Project:   options.Project,
	})
	warnings = append(warnings, plan.Warnings...)
	attempt, err := buildAttempt(attemptInput{
		home:             home,
		runID:            runID,
		profile:          profile,
		argv:             plan.Argv,
		workspace:        workspace,
		sessionID:        plan.SessionID,
		sessionIDPattern: plan.SessionIDPattern,
		attempt:          0,
		inputPath:        inputPath(home, runID),
	})
	if err != nil {
		return fail(err)
	}

	now := nowStamp()
	manifest := Manifest{
		RunID:            runID,
		CreatedAt:        now,
		RerunOf:          optionalString(options.RerunOf),
		Profile:          resolvedProfile.Name,
		ProfilePath:      resolvedProfile.Path,
		ProfileResolved:  profile,
		Adapter:          profile.Adapter,
		Argv:             plan.Argv,
		Exec:             Launch{File: attempt.File, Args: attempt.Args},
		Workspace:        workspace,
		Project:          optionalString(options.Project),
		Task:             optionalString(options.Task),
		ContractPath:     contractPath,
		ContractSHA256:   options.ContractSHA256,
		InputSHA256:      sha256Hex(input),
		Knowledge:        knowledge,
		SkillsDir:        skillsDir,
		PlacedSkills:     placedSkills,
		Warnings:         warnings,
		SessionID:        optionalString(plan.SessionID),
		SessionIDPattern: optionalString(plan.SessionIDPattern),
		OutputContract:   profile.OutputContract,
		ResultSource:     ResultSourceNone,
		Resumes:          []ResumeMark{},
	}
	if manifest.ContractSHA256 == "" {
		manifest.ContractSHA256 = sha256Hex(contract)
	}
	if err := writeJSON(manifestPath(home, runID), manifest); err != nil {
		return fail(err)
	}

	status := RunStatus{
		Status:    StatusRunning,
		SessionID: optionalString(plan.SessionID),
		StartedAt: now,
		Attempts:  1,
		Resumes:   []StatusResume{},
	}
	if err := writeStatus(home, runID, status); err != nil {
		return fail(err)
	}

	// pid は pidfile が正。status.json は `_exec` だけが更新する(終了直後の書き込みを親が潰さないため)。
	if _, err := spawnExec(home, runID, 0); err != nil {
		return fail(err)
	}
	return StartResult{RunID: runID, RunDir: dir, Warnings: warnings, SessionID: plan.SessionID}, nil
}

// rerunRun は元 run の input.md と manifest の再現情報を引き継ぎ、新しい run を起動する。
func rerunRun(home, runID, profile, workspace string) (StartResult, error) {
	manifest, err := readManifest(home, runID)
	if err != nil {
		return StartResult{}, err
	}
	if strings.TrimSpace(profile) == "" {
		profile = manifest.Profile
	}
	return startRun(StartOptions{
		Home:               home,
		Profile:            profile,
		Input:              inputPath(home, runID),
		Project:            valueOrEmpty(manifest.Project),
		Workspace:          workspace,
		Task:               valueOrEmpty(manifest.Task),
		RerunOf:            runID,
		PrecomposedInput:   true,
		InheritedKnowledge: manifest.Knowledge,
		ContractSHA256:     manifest.ContractSHA256,
	})
}

// ResumeResult は resume の結果。
type ResumeResult struct {
	RunID    string
	Attempt  int
	Warnings []string
}

// resumeRun は同一 run ディレクトリに追記する。新しい run-id は作らない。
func resumeRun(home, runID, inputFile string) (ResumeResult, error) {
	manifest, err := readManifest(home, runID)
	if err != nil {
		return ResumeResult{}, err
	}
	status, err := reconcileRun(home, runID)
	if err != nil {
		return ResumeResult{}, err
	}
	if status.Status == StatusRunning {
		return ResumeResult{}, newHoldError("resume", "まだ running です: %s", runID)
	}
	recorded := ""
	if status.SessionID != nil {
		recorded = *status.SessionID
	} else if manifest.SessionID != nil {
		recorded = *manifest.SessionID
	}
	sessionID, err := requireSessionID(recorded, manifest.Adapter)
	if err != nil {
		return ResumeResult{}, err
	}
	config, err := loadRunnerConfig(home)
	if err != nil {
		return ResumeResult{}, err
	}
	running, err := countRunning(home)
	if err != nil {
		return ResumeResult{}, err
	}
	if running >= config.MaxConcurrent {
		return ResumeResult{}, newHoldError("concurrency", "同時実行上限に達しています(%d/%d)", running, config.MaxConcurrent)
	}

	contractPath, err := filepath.Abs(inputFile)
	if err != nil {
		return ResumeResult{}, err
	}
	contract, err := readContract(contractPath)
	if err != nil {
		return ResumeResult{}, err
	}
	attempt := status.Attempts
	appended, err := os.OpenFile(inputPath(home, runID), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return ResumeResult{}, err
	}
	if _, err := appended.WriteString(composeResumeInput(contract, attempt)); err != nil {
		appended.Close()
		return ResumeResult{}, err
	}
	appended.Close()

	// 配置は attempt ごと(`_exec` が終了時に撤去するため、追送でも同じ規約で置き直す)。
	skillsDir := skillsDestination(manifest.ProfileResolved, manifest.Workspace)
	placedSkills, skillWarnings := placeSkills(manifest.Knowledge, manifest.Workspace, skillsDir)
	manifest.SkillsDir = skillsDir
	manifest.PlacedSkills = placedSkills
	manifest.Warnings = append(manifest.Warnings, skillWarnings...)
	failResume := func(err error) (ResumeResult, error) {
		removePlacedSkills(placedSkills)
		return ResumeResult{}, err
	}

	plan := buildResumePlan(AdapterContext{
		Profile:   manifest.ProfileResolved,
		RunID:     runID,
		RunDir:    runRoot(home, runID),
		InputPath: inputPath(home, runID),
		Workspace: manifest.Workspace,
		Home:      home,
		SkillsDir: skillsDir,
		Project:   valueOrEmpty(manifest.Project),
		SessionID: sessionID,
	})
	manifest.Warnings = append(manifest.Warnings, plan.Warnings...)
	// resume では追送分だけを stdin に渡す(既存の input.md 全文を再送しない)。
	resumeInput := filepath.Join(runRoot(home, runID), fmt.Sprintf("input-%d.md", attempt))
	if err := os.WriteFile(resumeInput, []byte(strings.TrimSpace(contract)+"\n"), 0o644); err != nil {
		return failResume(err)
	}
	if _, err := buildAttempt(attemptInput{
		home:             home,
		runID:            runID,
		profile:          manifest.ProfileResolved,
		argv:             plan.Argv,
		workspace:        manifest.Workspace,
		sessionID:        sessionID,
		sessionIDPattern: plan.SessionIDPattern,
		attempt:          attempt,
		inputPath:        resumeInput,
	}); err != nil {
		return failResume(err)
	}

	at := nowStamp()
	manifest.SessionID = stringPtr(sessionID)
	manifest.Resumes = append(manifest.Resumes, ResumeMark{
		Attempt:        attempt,
		At:             at,
		ContractPath:   contractPath,
		ContractSHA256: sha256Hex(contract),
		Argv:           plan.Argv,
	})
	if err := writeJSON(manifestPath(home, runID), manifest); err != nil {
		return failResume(err)
	}

	status.Status = StatusRunning
	status.Exit = nil
	status.EndedAt = nil
	status.Blocked = nil
	status.Note = nil
	status.Attempts = attempt + 1
	status.SessionID = stringPtr(sessionID)
	status.Resumes = append(status.Resumes, StatusResume{Attempt: attempt, At: at})
	if err := writeStatus(home, runID, status); err != nil {
		return failResume(err)
	}

	if _, err := spawnExec(home, runID, attempt); err != nil {
		return failResume(err)
	}
	return ResumeResult{RunID: runID, Attempt: attempt, Warnings: plan.Warnings}, nil
}

// CancelResult は cancel の結果。
type CancelResult struct {
	RunID  string
	Pid    int
	Killed bool
}

// cancelRun は子孫プロセスまで確実に停止する。
func cancelRun(home, runID string) (CancelResult, error) {
	status, err := readStatus(home, runID)
	if err != nil {
		return CancelResult{}, err
	}
	pid, err := readPid(home, runID)
	if err != nil {
		return CancelResult{}, err
	}
	if pid == 0 && status.Pid != nil {
		pid = *status.Pid
	}
	if status.Status != StatusRunning && !isAlive(pid) {
		return CancelResult{}, newHoldError("cancel", "running ではありません: %s(%s)", runID, status.Status)
	}
	killed := false
	if pid > 0 && isAlive(pid) {
		if err := killTree(runID, pid); err != nil {
			return CancelResult{}, err
		}
		killed = waitForDeath(pid, 10*time.Second)
		if !killed {
			return CancelResult{}, newError("cancel", "プロセスを停止できませんでした: pid %d", pid)
		}
	}
	latest, err := readStatus(home, runID)
	if err != nil {
		return CancelResult{}, err
	}
	latest.Status = StatusCancelled
	if pid > 0 {
		latest.Pid = intPtr(pid)
	} else {
		latest.Pid = nil
	}
	latest.EndedAt = stringPtr(nowStamp())
	latest.Note = nil
	if !killed {
		latest.Note = stringPtr("プロセスは既に終了していました")
	}
	if err := writeStatus(home, runID, latest); err != nil {
		return CancelResult{}, err
	}
	// cancel では `_exec` を木ごと殺すので、`_exec` 自身の撤去処理は走らない(Windows の Job Object も
	// Unix のプロセスグループ kill も、後始末の機会を与えない)。配置分の撤去はここで肩代わりする
	// (design-c2.md §skill の起動前ネイティブ配置「終了時に自分が配置した分だけ撤去」)。
	if manifest, err := readManifest(home, runID); err == nil {
		removePlacedSkills(manifest.PlacedSkills)
	}
	return CancelResult{RunID: runID, Pid: pid, Killed: killed}, nil
}

// ShowResult は show の結果。
type ShowResult struct {
	Manifest Manifest        `json:"manifest"`
	Status   RunStatus       `json:"status"`
	Sections *SectionsRecord `json:"sections,omitempty"`
}

// ShowRun returns the same run detail used by `runner show`.
func ShowRun(home, runID string) (ShowResult, error) {
	manifest, err := readManifest(home, runID)
	if err != nil {
		return ShowResult{}, err
	}
	status, err := reconcileRun(home, runID)
	if err != nil {
		return ShowResult{}, err
	}
	sections, err := readSections(home, runID)
	if err != nil {
		return ShowResult{}, err
	}
	return ShowResult{Manifest: manifest, Status: status, Sections: sections}, nil
}

func showRun(home, runID string) (ShowResult, error) { return ShowRun(home, runID) }

// waitForRun は status が terminal になるまでポーリングで待つ(テスト・上位からの完了待ち)。
func waitForRun(home, runID string, timeout time.Duration) (RunStatus, error) {
	deadline := time.Now().Add(timeout)
	for {
		status, err := reconcileRun(home, runID)
		if err != nil {
			return RunStatus{}, err
		}
		if status.Status != StatusRunning {
			return status, nil
		}
		if !time.Now().Before(deadline) {
			return RunStatus{}, newError("run", "run が終わりません: %s", runID)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func readAttempt(home, runID string, attempt int) (*AttemptRecord, error) {
	var record AttemptRecord
	found, err := readJSON(attemptPath(home, runID, attempt), &record)
	if err != nil || !found {
		return nil, err
	}
	return &record, nil
}
