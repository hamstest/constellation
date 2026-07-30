package constellation

import (
	"fmt"
	"io"
	"strings"
)

// StatusResult は `cst status` の結合ビュー(Board・依頼詳細の元データ)。
type StatusResult struct {
	Rows          []Joined `json:"rows"`
	OrphanChanges []Change `json:"orphan_changes"`
	OrphanRuns    []Run    `json:"orphan_runs"`
	StageCodes    []string `json:"stage_codes"`
	BoardSeen     []string `json:"board_seen"`
	Warnings      []string `json:"warnings"`
}

// Status は Request × Change × Run の結合表を作る。
func Status(state *State, project string) StatusResult {
	result := StatusResult{
		Rows: []Joined{}, OrphanChanges: []Change{}, OrphanRuns: []Run{},
		StageCodes: stageCodes(), BoardSeen: []string{},
	}
	rows := state.join()
	for _, row := range rows {
		if project != "" && row.Request.Project != project {
			continue
		}
		// ステージ(C6.3)は応答を作るここで付ける(join() は結合だけに保つ)。
		result.Rows = append(result.Rows, state.withStage(row))
	}
	if project == "" {
		result.OrphanChanges = state.orphanChanges(rows)
		result.OrphanRuns = state.orphanRuns(rows)
	}
	result.Warnings = state.tools.warnings
	if result.Warnings == nil {
		result.Warnings = []string{}
	}
	if ledger, err := loadBoardSeen(state.cfg); err == nil {
		result.BoardSeen = ledger.IDs
	} else {
		result.Warnings = append(result.Warnings, err.Error())
	}
	return result
}

func changeLine(change Change) string {
	marks := []string{}
	if change.verifyRun() {
		if change.verifyGreen() {
			marks = append(marks, "verify green")
		} else {
			marks = append(marks, "verify red")
		}
	}
	if change.reviewPassed([]string{"human", "operator", "agent"}) {
		marks = append(marks, "review pass")
	}
	suffix := ""
	if len(marks) > 0 {
		suffix = "  " + strings.Join(marks, " / ")
	}
	return fmt.Sprintf("change %-22s %-9s %s  %s%s", change.Ref, change.Status, change.Level, change.Branch, suffix)
}

func runLine(run Run) string {
	exit := ""
	if run.Exit != nil {
		exit = fmt.Sprintf(" (exit %d)", *run.Exit)
	}
	return fmt.Sprintf("run    %-22s %-9s %s%s", run.RunID, run.Status, run.Profile, exit)
}

// WriteStatus は人間向けの結合表。
func WriteStatus(out io.Writer, result StatusResult) {
	if len(result.Rows) == 0 {
		fmt.Fprintln(out, "依頼がありません")
	}
	for _, row := range result.Rows {
		request := row.Request
		backlog := ""
		if request.Backlog {
			backlog = " backlog"
		}
		fmt.Fprintf(out, "%s  %-11s  %s  %s%s  %s\n", request.ID, request.Status, request.Level, request.Project, backlog, request.Title)
		for _, change := range row.Changes {
			fmt.Fprintf(out, "  %s\n", changeLine(change))
		}
		for _, run := range row.Runs {
			fmt.Fprintf(out, "  %s\n", runLine(run))
		}
		for _, dangling := range row.Dangling {
			fmt.Fprintf(out, "  宙ぶらりん: %s\n", dangling)
		}
		for _, missing := range row.Missing {
			fmt.Fprintf(out, "  設定不足: %s\n", missing)
		}
	}
	if len(result.OrphanChanges) > 0 || len(result.OrphanRuns) > 0 {
		fmt.Fprintln(out, "\n(依頼に紐づかないもの)")
		for _, change := range result.OrphanChanges {
			fmt.Fprintf(out, "  %s\n", changeLine(change))
		}
		for _, run := range result.OrphanRuns {
			fmt.Fprintf(out, "  %s\n", runLine(run))
		}
	}
	for _, warning := range result.Warnings {
		fmt.Fprintf(out, "警告: %s\n", warning)
	}
}

// ShowResult は `cst show <ref>` の出力(依頼 / Change / run のいずれか)。
type ShowResult struct {
	Kind      string     `json:"kind"`
	Request   *Joined    `json:"request,omitempty"`
	Change    *Change    `json:"change,omitempty"`
	Run       *Run       `json:"run,omitempty"`
	RunDetail *RunDetail `json:"run_detail,omitempty"`
	Warnings  []string   `json:"warnings"`
}

// Show は ID 形式(architecture §4)から対象を判別して詳細を返す。
func Show(state *State, ref string) (ShowResult, error) {
	ref = strings.TrimSpace(ref)
	result := ShowResult{Warnings: state.tools.warnings}
	if result.Warnings == nil {
		result.Warnings = []string{}
	}
	switch {
	case strings.HasPrefix(ref, "run-"):
		run, ok := state.run(ref)
		if !ok {
			return result, newError("show", "run がありません: %s", ref)
		}
		result.Kind = "run"
		result.Run = &run
		result.RunDetail = state.runDetail(ref)
		if task := taskOf(run.Task); task != "" {
			for _, row := range state.join() {
				if row.Request.ID == task {
					joined := state.withStage(row)
					result.Request = &joined
				}
			}
		}
		return result, nil
	case strings.Contains(ref, "CH-"):
		change, ok := state.changeByRef(ref)
		if !ok {
			return result, newError("show", "Change がありません: %s", ref)
		}
		result.Kind = "change"
		result.Change = &change
		if task := taskOf(change.Task); task != "" {
			for _, row := range state.join() {
				if row.Request.ID == task {
					joined := state.withStage(row)
					result.Request = &joined
				}
			}
		}
		return result, nil
	default:
		for _, row := range state.join() {
			if row.Request.ID == ref {
				joined := state.withStage(row)
				result.Kind = "request"
				result.Request = &joined
				return result, nil
			}
		}
		return result, newError("show", "依頼がありません: %s", ref)
	}
}

// WriteShow は人間向けの詳細表示。
func WriteShow(out io.Writer, result ShowResult) {
	if result.Request != nil {
		request := result.Request.Request
		fmt.Fprintf(out, "%s  %s\n", request.ID, request.Title)
		fmt.Fprintf(out, "status: %s  level: %s  project: %s\n", request.Status, request.Level, request.Project)
		if result.Request.RepoLabel != "" {
			fmt.Fprintf(out, "repo: %s (%s)  profile: %s\n", result.Request.RepoLabel, result.Request.RepoPath, result.Request.Profile)
		}
		for _, change := range result.Request.Changes {
			fmt.Fprintf(out, "  %s\n", changeLine(change))
		}
		for _, run := range result.Request.Runs {
			fmt.Fprintf(out, "  %s\n", runLine(run))
		}
		if result.Kind == "request" && strings.TrimSpace(request.Body) != "" {
			fmt.Fprintf(out, "\n%s\n", strings.TrimSpace(request.Body))
		}
	}
	if result.Change != nil {
		fmt.Fprintf(out, "\n%s\n", changeLine(*result.Change))
		for _, verify := range result.Change.Verify {
			state := "red"
			if verify.Ok {
				state = "green"
			}
			fmt.Fprintf(out, "  verify ps%d: %s (%s)\n", verify.Ps, state, verify.Command)
		}
		for _, review := range result.Change.Reviews {
			fmt.Fprintf(out, "  review ps%d: %s by %s (%s)\n", review.Ps, review.Verdict, review.By, review.Kind)
		}
	}
	if result.Run != nil {
		fmt.Fprintf(out, "\n%s\n", runLine(*result.Run))
		if result.RunDetail != nil {
			fmt.Fprintf(out, "  workspace: %s\n", result.RunDetail.Manifest.Workspace)
			fmt.Fprintf(out, "  result_source: %s\n", result.RunDetail.Manifest.ResultSource)
			if result.RunDetail.Status.Blocked != nil {
				fmt.Fprintf(out, "  blocked:\n%s\n", result.RunDetail.Status.Blocked.Detail)
			}
			if result.RunDetail.Sections != nil {
				for _, harvest := range harvestSections {
					if body := result.RunDetail.Sections.Sections[harvest.section]; strings.TrimSpace(body) != "" {
						fmt.Fprintf(out, "  ## %s\n%s\n", harvest.section, body)
					}
				}
			}
		}
	}
	for _, warning := range result.Warnings {
		fmt.Fprintf(out, "警告: %s\n", warning)
	}
}
