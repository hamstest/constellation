package constellation

import (
	"fmt"
	"strings"

	"constellation/internal/forge"
	"constellation/internal/runner"
)

// RerunResult は cst rerun / API の共通応答。
type RerunResult struct {
	RunID     string `json:"run_id"`
	RerunOf   string `json:"rerun_of"`
	Request   string `json:"request"`
	Project   string `json:"project"`
	Profile   string `json:"profile"`
	Workspace string `json:"workspace"`
	Reused    bool   `json:"workspace_reused"`
}

func linkedValue(values []string, value string) bool {
	for _, current := range values {
		if strings.TrimSpace(current) == value {
			return true
		}
	}
	return false
}

// Rerun は元 run を変更せず、同じ input.md と manifest の project/task/knowledge で新しい run を起動する。
func Rerun(state *State, runID, profile string) (RerunResult, error) {
	if err := guardWorker("rerun"); err != nil {
		return RerunResult{}, err
	}
	runID = strings.TrimSpace(runID)
	if runID == "" {
		return RerunResult{}, newError("rerun", "run-id が必要です")
	}
	original, err := runner.ShowRun(state.cfg.RunnerHome, runID)
	if err != nil {
		return RerunResult{}, domainError(err)
	}
	requestID := taskOf(original.Manifest.Task)
	if requestID == "" {
		return RerunResult{}, newError("rerun", "元 run の manifest.task がありません: %s", runID)
	}
	request, ok := state.request(requestID)
	if !ok {
		return RerunResult{}, newError("rerun", "依頼がありません: %s", requestID)
	}
	project := taskOf(original.Manifest.Project)
	if project == "" {
		return RerunResult{}, newError("rerun", "元 run の manifest.project がありません: %s", runID)
	}
	_, repoPath, ok := state.cfg.RepoFor(project)
	if !ok {
		return RerunResult{}, newError("rerun", "project のリポジトリを解決できません: %s", project)
	}
	repoConfig, err := forge.LoadConfig(repoPath)
	if err != nil {
		return RerunResult{}, domainError(err)
	}
	if c, ok := state.tools.forge(repoPath, "lease"); !ok {
		return RerunResult{}, requireTool(c, ok, "forge")
	}
	if c, ok := state.tools.track("link", requestID, "--run", "<run-id>"); !ok {
		return RerunResult{}, requireTool(c, ok, "track")
	}

	// runner 成功後・track link 前の再試行では、未リンクの rerun を見つけて link だけを収束させる。
	for _, candidate := range state.Runs {
		if linkedValue(request.Links.Runs, candidate.RunID) {
			continue
		}
		detail := state.runDetail(candidate.RunID)
		if detail == nil || detail.Manifest.RerunOf == nil || *detail.Manifest.RerunOf != runID {
			continue
		}
		if err := linkRerun(state, requestID, candidate.RunID); err != nil {
			return RerunResult{}, err
		}
		resolvedProfile := candidate.Profile
		return RerunResult{
			RunID: candidate.RunID, RerunOf: runID, Request: requestID, Project: project,
			Profile: resolvedProfile, Workspace: detail.Manifest.Workspace, Reused: true,
		}, nil
	}

	workspace, reused, err := requestWorkspace(
		repoPath, requestID, original.Manifest.Workspace, repoConfig.DefaultBranch)
	if err != nil {
		return RerunResult{}, err
	}
	args := []string{"rerun", runID, "--workspace", workspace}
	if strings.TrimSpace(profile) != "" {
		args = append(args, "--profile", strings.TrimSpace(profile))
	}
	command, ok := state.tools.runner(args...)
	if err := requireTool(command, ok, "runner"); err != nil {
		return RerunResult{}, err
	}
	output, err := relay(command)
	if err != nil {
		return RerunResult{}, err
	}
	newRunID := strings.TrimSpace(output)
	if newRunID == "" {
		return RerunResult{}, newError("rerun", "runner rerun が run-id を返しませんでした")
	}
	if err := linkRerun(state, requestID, newRunID); err != nil {
		return RerunResult{}, err
	}
	resolvedProfile := strings.TrimSpace(profile)
	if resolvedProfile == "" {
		resolvedProfile = original.Manifest.Profile
	}
	return RerunResult{
		RunID: newRunID, RerunOf: runID, Request: requestID, Project: project,
		Profile: resolvedProfile, Workspace: workspace, Reused: reused,
	}, nil
}

func linkRerun(state *State, requestID, runID string) error {
	display, ok := state.tools.track("link", requestID, "--run", runID)
	if err := requireTool(display, ok, "track"); err != nil {
		return err
	}
	_, err := linkRequest(state.cfg.TrackerHome, requestID, "run", runID)
	return err
}

func WriteRerun(result RerunResult) string {
	reuse := "new lease"
	if result.Reused {
		reuse = "reused lease"
	}
	return fmt.Sprintf("rerun: %s (of %s, profile %s, %s)\n",
		result.RunID, result.RerunOf, result.Profile, reuse)
}
