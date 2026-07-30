package constellation

import (
	"fmt"
	"io"
	"regexp"
	"sort"
	"strings"
	"time"

	"constellation/internal/forge"
)

// RequestMetric は依頼 1 件の時刻とゲート待ち(tracker home の git 履歴が遷移時刻の正)。
type RequestMetric struct {
	ID      string `json:"id"`
	Kind    string `json:"kind"`
	Title   string `json:"title"`
	Project string `json:"project"`
	Level   string `json:"level"`
	Status  string `json:"status"`

	CreatedAt   string `json:"created_at,omitempty"`
	ApprovedAt  string `json:"approved_at,omitempty"`
	StartedAt   string `json:"started_at,omitempty"`
	DoneAt      string `json:"done_at,omitempty"`
	CancelledAt string `json:"cancelled_at,omitempty"`

	// LeadTimeSeconds は起票 → done。
	LeadTimeSeconds *float64 `json:"lead_time_seconds,omitempty"`
	// ApproveWaitSeconds は起票 → 実行承認(実行承認ゲートの待ち)。
	ApproveWaitSeconds *float64 `json:"approve_wait_seconds,omitempty"`
	// AcceptWaitSeconds は最後の run 終了 → done(受入ゲートの待ち)。
	AcceptWaitSeconds *float64 `json:"accept_wait_seconds,omitempty"`
}

// RunMetric は run 1 本の所要時間。
type RunMetric struct {
	RunID           string   `json:"run_id"`
	Status          string   `json:"status"`
	Profile         string   `json:"profile"`
	Task            string   `json:"task,omitempty"`
	DurationSeconds *float64 `json:"duration_seconds,omitempty"`
}

// Aggregate は集計値。
type Aggregate struct {
	Count                    int      `json:"count"`
	LeadTimeAvg              *float64 `json:"lead_time_avg_seconds,omitempty"`
	ApproveWaitAvg           *float64 `json:"approve_wait_avg_seconds,omitempty"`
	AcceptWaitAvg            *float64 `json:"accept_wait_avg_seconds,omitempty"`
	leads, approves, accepts []float64
}

// MetricsResult は `cst metrics` の出力。
type MetricsResult struct {
	Requests   []RequestMetric      `json:"requests"`
	Runs       []RunMetric          `json:"runs"`
	Total      Aggregate            `json:"total"`
	ByLevel    map[string]Aggregate `json:"by_level"`
	ByProject  map[string]Aggregate `json:"by_project"`
	ByStatus   map[string]int       `json:"by_status"`
	RunsByKind map[string]int       `json:"runs_by_status"`
	Warnings   []string             `json:"warnings"`
}

var trackerCommit = regexp.MustCompile(`^([TIB]-\d+):\s*(.+)$`)

func parseStamp(text string) (time.Time, bool) {
	text = strings.TrimSpace(text)
	if text == "" {
		return time.Time{}, false
	}
	if at, err := time.Parse(time.RFC3339, text); err == nil {
		return at, true
	}
	return time.Time{}, false
}

func seconds(from, to time.Time) *float64 {
	value := to.Sub(from).Seconds()
	return &value
}

func average(values []float64) *float64 {
	if len(values) == 0 {
		return nil
	}
	total := 0.0
	for _, value := range values {
		total += value
	}
	result := total / float64(len(values))
	return &result
}

func (a *Aggregate) add(metric RequestMetric) {
	a.Count++
	if metric.LeadTimeSeconds != nil {
		a.leads = append(a.leads, *metric.LeadTimeSeconds)
	}
	if metric.ApproveWaitSeconds != nil {
		a.approves = append(a.approves, *metric.ApproveWaitSeconds)
	}
	if metric.AcceptWaitSeconds != nil {
		a.accepts = append(a.accepts, *metric.AcceptWaitSeconds)
	}
}

func (a *Aggregate) finish() {
	a.LeadTimeAvg = average(a.leads)
	a.ApproveWaitAvg = average(a.approves)
	a.AcceptWaitAvg = average(a.accepts)
}

// trackerHistory は tracker home の git 履歴から遷移時刻を復元する
// (tracker はタイムスタンプを持たず、コミットが操作単位)。
func trackerHistory(t *tools) map[string]map[string]time.Time {
	history := map[string]map[string]time.Time{}
	result, err := forge.Git(t.cfg.TrackerHome, []string{"log", "--reverse", "--format=%aI%x09%s"})
	if err != nil {
		t.warn("tracker home の git 履歴を読めません: " + t.cfg.TrackerHome)
		return history
	}
	for _, line := range strings.Split(strings.ReplaceAll(result.Stdout, "\r\n", "\n"), "\n") {
		fields := strings.SplitN(strings.TrimSpace(line), "\t", 2)
		if len(fields) != 2 {
			continue
		}
		at, ok := parseStamp(fields[0])
		if !ok {
			continue
		}
		match := trackerCommit.FindStringSubmatch(strings.TrimSpace(fields[1]))
		if match == nil {
			continue
		}
		id, operation := match[1], strings.Fields(match[2])[0]
		if history[id] == nil {
			history[id] = map[string]time.Time{}
		}
		if _, seen := history[id][operation]; !seen {
			history[id][operation] = at
		}
	}
	return history
}

// Metrics は git 履歴+run 記録の read-only 再走査。
func Metrics(state *State) MetricsResult {
	result := MetricsResult{
		Requests:   []RequestMetric{},
		Runs:       []RunMetric{},
		ByLevel:    map[string]Aggregate{},
		ByProject:  map[string]Aggregate{},
		ByStatus:   map[string]int{},
		RunsByKind: map[string]int{},
	}
	history := trackerHistory(state.tools)

	lastRunEnd := map[string]time.Time{}
	for _, run := range state.Runs {
		metric := RunMetric{RunID: run.RunID, Status: run.Status, Profile: run.Profile, Task: taskOf(run.Task)}
		started, okStart := parseStamp(run.StartedAt)
		if run.EndedAt != nil {
			if ended, okEnd := parseStamp(*run.EndedAt); okEnd {
				if okStart {
					metric.DurationSeconds = seconds(started, ended)
				}
				task := taskOf(run.Task)
				if task != "" && ended.After(lastRunEnd[task]) {
					lastRunEnd[task] = ended
				}
			}
		}
		result.RunsByKind[run.Status]++
		result.Runs = append(result.Runs, metric)
	}

	total := Aggregate{}
	byLevel := map[string]*Aggregate{}
	byProject := map[string]*Aggregate{}
	for _, request := range state.Requests {
		metric := RequestMetric{
			ID: request.ID, Kind: request.Kind, Title: request.Title, Project: request.Project,
			Level: request.Level, Status: request.Status,
		}
		events := history[request.ID]
		created, hasCreated := events["new"]
		approved, hasApproved := events["approve"]
		started, hasStarted := events["start"]
		done, hasDone := events["accept"]
		cancelled, hasCancelled := events["cancel"]
		if hasCreated {
			metric.CreatedAt = created.Format(time.RFC3339)
		}
		if hasApproved {
			metric.ApprovedAt = approved.Format(time.RFC3339)
			if hasCreated {
				metric.ApproveWaitSeconds = seconds(created, approved)
			}
		}
		if hasStarted {
			metric.StartedAt = started.Format(time.RFC3339)
		}
		if hasDone {
			metric.DoneAt = done.Format(time.RFC3339)
			if hasCreated {
				metric.LeadTimeSeconds = seconds(created, done)
			}
			if end, ok := lastRunEnd[request.ID]; ok {
				metric.AcceptWaitSeconds = seconds(end, done)
			}
		}
		if hasCancelled {
			metric.CancelledAt = cancelled.Format(time.RFC3339)
		}
		result.ByStatus[request.Status]++
		total.add(metric)
		if byLevel[request.Level] == nil {
			byLevel[request.Level] = &Aggregate{}
		}
		byLevel[request.Level].add(metric)
		if byProject[request.Project] == nil {
			byProject[request.Project] = &Aggregate{}
		}
		byProject[request.Project].add(metric)
		result.Requests = append(result.Requests, metric)
	}
	total.finish()
	result.Total = total
	for level, aggregate := range byLevel {
		aggregate.finish()
		result.ByLevel[level] = *aggregate
	}
	for project, aggregate := range byProject {
		aggregate.finish()
		result.ByProject[project] = *aggregate
	}
	result.Warnings = state.tools.warnings
	if result.Warnings == nil {
		result.Warnings = []string{}
	}
	return result
}

func formatSeconds(value *float64) string {
	if value == nil {
		return "-"
	}
	duration := time.Duration(*value * float64(time.Second))
	if duration < time.Minute {
		return fmt.Sprintf("%.0fs", duration.Seconds())
	}
	if duration < time.Hour {
		return fmt.Sprintf("%.1fm", duration.Minutes())
	}
	return fmt.Sprintf("%.1fh", duration.Hours())
}

func sortedKeys[V any](values map[string]V) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// WriteMetrics は人間向けの集計表示。
func WriteMetrics(out io.Writer, result MetricsResult) {
	fmt.Fprintf(out, "依頼: %d 件\n", result.Total.Count)
	for _, status := range sortedKeys(result.ByStatus) {
		fmt.Fprintf(out, "  %-11s %d\n", status, result.ByStatus[status])
	}
	fmt.Fprintf(out, "リードタイム(起票→done)平均: %s\n", formatSeconds(result.Total.LeadTimeAvg))
	fmt.Fprintf(out, "実行承認ゲート待ち平均: %s\n", formatSeconds(result.Total.ApproveWaitAvg))
	fmt.Fprintf(out, "受入ゲート待ち平均: %s\n", formatSeconds(result.Total.AcceptWaitAvg))

	if len(result.ByLevel) > 0 {
		fmt.Fprintln(out, "\n水準別")
		for _, level := range sortedKeys(result.ByLevel) {
			aggregate := result.ByLevel[level]
			fmt.Fprintf(out, "  %s  %d 件  lead %s  approve %s  accept %s\n", level, aggregate.Count,
				formatSeconds(aggregate.LeadTimeAvg), formatSeconds(aggregate.ApproveWaitAvg), formatSeconds(aggregate.AcceptWaitAvg))
		}
	}
	if len(result.ByProject) > 0 {
		fmt.Fprintln(out, "\nproject 別")
		for _, project := range sortedKeys(result.ByProject) {
			aggregate := result.ByProject[project]
			label := project
			if label == "" {
				label = "(なし)"
			}
			fmt.Fprintf(out, "  %s  %d 件  lead %s  approve %s  accept %s\n", label, aggregate.Count,
				formatSeconds(aggregate.LeadTimeAvg), formatSeconds(aggregate.ApproveWaitAvg), formatSeconds(aggregate.AcceptWaitAvg))
		}
	}
	if len(result.Runs) > 0 {
		fmt.Fprintf(out, "\nrun: %d 本\n", len(result.Runs))
		for _, status := range sortedKeys(result.RunsByKind) {
			fmt.Fprintf(out, "  %-9s %d\n", status, result.RunsByKind[status])
		}
	}
	for _, warning := range result.Warnings {
		fmt.Fprintf(out, "警告: %s\n", warning)
	}
}
