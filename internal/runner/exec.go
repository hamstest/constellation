package runner

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
)

const stderrCaptureBytes = 64 * 1024

// headCapture は stderr の先頭だけを溜める(codex の session id 捕捉用)。
type headCapture struct {
	limit int
	text  []byte
}

func (h *headCapture) Write(chunk []byte) (int, error) {
	if len(h.text) < h.limit {
		h.text = append(h.text, chunk...)
	}
	return len(chunk), nil
}

// runExec は detach された `_exec` の本体。アダプタプロセスを子として起動・監視し、
// 終了時に status / sections を書く。このプロセスがプロセス木の起点で、cancel はこの木ごと止める。
func runExec(home, runID string, attempt int) error {
	// 木の起点化(Windows: Job Object、Unix: Setsid 済み)は子を起動する前に済ませる。
	if err := superviseGroup(runID); err != nil {
		return err
	}

	var record AttemptRecord
	found, err := readJSON(attemptPath(home, runID, attempt), &record)
	if err != nil {
		return err
	}
	if !found {
		return newError("exec", "起動指示がありません: %s", attemptPath(home, runID, attempt))
	}
	manifest, err := readManifest(home, runID)
	if err != nil {
		return err
	}
	// 起動前に配置した skill は、成功・失敗・途中の異常のいずれでも撤去する(I-0025)。
	// 消すのは manifest に記録した「自分が配置した分」だけ — 既存ディレクトリのため
	// スキップした分は記録されていないので残る。cancel は木ごと殺されてここへ来ないので
	// cancelRun 側が肩代わりする。
	defer func() { removePlacedSkills(manifest.PlacedSkills) }()

	before, err := readStatus(home, runID)
	if err != nil {
		return err
	}
	before.Status = StatusRunning
	before.Pid = intPtr(os.Getpid())
	before.Exit = nil
	before.EndedAt = nil
	before.Note = nil
	if err := writeStatus(home, runID, before); err != nil {
		return err
	}

	out, err := os.OpenFile(outputPath(home, runID), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	errorLog, err := os.OpenFile(stderrPath(home, runID), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		out.Close()
		return err
	}

	capture := &headCapture{limit: stderrCaptureBytes}
	exitCode := (*int)(nil)
	failure := ""

	stdin, openErr := os.Open(record.InputPath)
	if openErr != nil {
		failure = fmt.Sprintf("アダプタプロセスを起動できません: %v", openErr)
		fmt.Fprintf(errorLog, "%s\n", failure)
	} else {
		command := newChildCommand(Launch{File: record.File, Args: record.Args})
		command.Dir = record.Cwd
		command.Env = buildEnv(record.EnvAllowlist)
		command.Stdin = stdin
		command.Stdout = out
		command.Stderr = io.MultiWriter(errorLog, capture)
		if startErr := command.Start(); startErr != nil {
			failure = fmt.Sprintf("アダプタプロセスを起動できません: %v", startErr)
			fmt.Fprintf(errorLog, "%s\n", failure)
		} else {
			waitErr := command.Wait()
			code := command.ProcessState.ExitCode()
			if code >= 0 {
				exitCode = intPtr(code)
			} else {
				reason := "不明"
				var exitError *exec.ExitError
				if errors.As(waitErr, &exitError) {
					reason = exitError.String()
				} else if waitErr != nil {
					reason = waitErr.Error()
				}
				failure = fmt.Sprintf("アダプタプロセスが異常終了しました: %s", reason)
			}
		}
		stdin.Close()
	}

	out.Close()
	errorLog.Close()

	sessionID := ""
	if record.SessionID != nil {
		sessionID = *record.SessionID
	}
	if sessionID == "" && record.SessionIDPattern != nil {
		sessionID = captureSessionID(*record.SessionIDPattern, string(capture.text))
	}
	if sessionID == "" && manifest.SessionID != nil {
		sessionID = *manifest.SessionID
	}
	if !sameString(manifest.SessionID, sessionID) {
		manifest.SessionID = optionalString(sessionID)
		if err := writeJSON(manifestPath(home, runID), manifest); err != nil {
			return err
		}
	}

	rawOutput, readErr := os.ReadFile(outputPath(home, runID))
	if readErr != nil {
		rawOutput = nil
	}
	collected := collectResult(record.Cwd, string(rawOutput), record.OutputContract)
	sections := collected.Record
	if err := writeJSON(sectionsPath(home, runID), sections); err != nil {
		return err
	}
	manifest.ResultSource = collected.Source
	if len(sections.Diagnostics) > 0 {
		for _, diagnostic := range sections.Diagnostics {
			message := "result.json: " + diagnostic
			manifest.Warnings = append(manifest.Warnings, message)
			if appendErr := appendLine(stderrPath(home, runID), message); appendErr != nil {
				return appendErr
			}
		}
	}
	if err := writeJSON(manifestPath(home, runID), manifest); err != nil {
		return err
	}
	verdict := judgeBlocked(sections)

	current, err := readStatus(home, runID)
	if err != nil {
		return err
	}
	status := StatusSucceeded
	switch {
	case failure != "" || exitCode == nil || *exitCode != 0:
		status = StatusFailed
	case collected.StructuredInvalid && collected.Source == ResultSourceNone:
		status = StatusInvalidOutput
	case verdict.Blocked:
		status = StatusBlocked
	}
	current.Status = status
	current.Exit = exitCode
	current.Pid = intPtr(os.Getpid())
	current.SessionID = optionalString(sessionID)
	current.EndedAt = stringPtr(nowStamp())
	current.Blocked = nil
	if verdict.Blocked {
		current.Blocked = &Blocked{Detail: verdict.Detail}
	}
	current.Note = optionalString(failure)
	return writeStatus(home, runID, current)
}

func appendLine(path, line string) error {
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer file.Close()
	_, err = fmt.Fprintln(file, line)
	return err
}

func optionalString(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

func valueOrEmpty(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func sameString(pointer *string, value string) bool {
	if pointer == nil {
		return value == ""
	}
	return *pointer == value
}
