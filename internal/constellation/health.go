package constellation

import (
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	"constellation/internal/forge"
	"constellation/internal/runner"
	"constellation/internal/tracker"
)

// HealthStatus はコンポーネントの到達性。専用プロセスの状態ではなく、直近の読み取りから導出する。
type HealthStatus string

const (
	HealthHealthy     HealthStatus = "healthy"
	HealthDegraded    HealthStatus = "degraded"
	HealthUnavailable HealthStatus = "unavailable"
)

// ComponentHealth は 1 コンポーネントの直近観測と連続失敗を表す。
type ComponentHealth struct {
	Component           string       `json:"component"`
	Status              HealthStatus `json:"status"`
	Code                string       `json:"code"`
	Message             string       `json:"message,omitempty"`
	LastSuccessAt       *time.Time   `json:"last_success_at,omitempty"`
	LastFailureAt       *time.Time   `json:"last_failure_at,omitempty"`
	ConsecutiveFailures int          `json:"consecutive_failures"`
}

// HealthReport は doctor / GET /api/health の共通モデル。
type HealthReport struct {
	Status      HealthStatus      `json:"status"`
	GeneratedAt time.Time         `json:"generated_at"`
	Components  []ComponentHealth `json:"components"`
}

type healthObservation struct {
	component string
	status    HealthStatus
	code      string
	message   string
}

func healthyObservation(component string) healthObservation {
	return healthObservation{component: component, status: HealthHealthy, code: "ok"}
}

func failedObservation(component, code string, err error) healthObservation {
	message := ""
	if err != nil {
		message = err.Error()
	}
	return healthObservation{
		component: component, status: HealthUnavailable, code: code, message: message,
	}
}

func degradedObservation(component, code, message string) healthObservation {
	return healthObservation{
		component: component, status: HealthDegraded, code: code, message: message,
	}
}

func deriveHealthStatus(components []ComponentHealth) HealthStatus {
	if len(components) == 0 {
		return HealthDegraded
	}
	healthy := 0
	nonHealthy := 0
	unavailable := 0
	for _, component := range components {
		switch component.Status {
		case HealthHealthy:
			healthy++
		default:
			nonHealthy++
			if component.Status == HealthUnavailable {
				unavailable++
			}
		}
	}
	if nonHealthy == 0 {
		return HealthHealthy
	}
	if healthy == 0 && unavailable == len(components) {
		return HealthUnavailable
	}
	return HealthDegraded
}

func reportFromObservations(observations []healthObservation, now time.Time) HealthReport {
	components := make([]ComponentHealth, 0, len(observations))
	for _, observation := range observations {
		item := ComponentHealth{
			Component: observation.component,
			Status:    observation.status,
			Code:      observation.code,
			Message:   observation.message,
		}
		if observation.status == HealthHealthy {
			success := now
			item.LastSuccessAt = &success
		} else {
			failure := now
			item.LastFailureAt = &failure
			item.ConsecutiveFailures = 1
		}
		components = append(components, item)
	}
	sort.SliceStable(components, func(i, j int) bool {
		return components[i].Component < components[j].Component
	})
	return HealthReport{
		Status: deriveHealthStatus(components), GeneratedAt: now, Components: components,
	}
}

// Doctor は config の共通検証と全コンポーネントの read-only probe を 1 回だけ行う。
func Doctor(home string) HealthReport {
	now := time.Now().UTC()
	observations := []healthObservation{}

	diagnostics := ValidateConfig(home)
	configStatus := healthyObservation("config")
	for _, diagnostic := range diagnostics {
		if diagnostic.Level == "error" {
			configStatus = failedObservation("config", "config_invalid", fmt.Errorf("%s", diagnostic.String()))
			break
		}
		if diagnostic.Level == "warning" && configStatus.status == HealthHealthy {
			configStatus = degradedObservation("config", "config_warning", diagnostic.String())
		}
	}
	observations = append(observations, configStatus)

	cfg, err := LoadConfig(home)
	if err != nil {
		observations = append(observations, failedObservation("serve", "config_unreadable", err))
		return reportFromObservations(observations, now)
	}

	t := newTools(cfg)
	for _, name := range []string{"track", "forge", "runner", "know"} {
		if path, ok := t.bin(name); ok {
			observations = append(observations,
				degradedObservation("binary:"+name, "binary_resolved", path))
			// 解決済みは正常。message だけを残すためここで status/code を正規化する。
			observations[len(observations)-1].status = HealthHealthy
			observations[len(observations)-1].code = "ok"
		} else {
			observations = append(observations,
				failedObservation("binary:"+name, "binary_not_found", fmt.Errorf("%s", lastWarning(t.warnings))))
		}
	}

	if _, err := tracker.ListRequests(cfg.TrackerHome, tracker.ListOptions{}); err != nil {
		observations = append(observations, failedObservation("tracker", "tracker_unreachable", err))
	} else {
		observations = append(observations, healthyObservation("tracker"))
	}
	for _, label := range cfg.RepoLabels() {
		component := "forge:" + label
		path, _ := cfg.RepoPath(label)
		if _, err := forge.LoadConfig(path); err != nil {
			observations = append(observations, failedObservation(component, "forge_config_unreadable", err))
			continue
		}
		if _, err := forge.ListChanges(path); err != nil {
			observations = append(observations, failedObservation(component, "forge_unreachable", err))
			continue
		}
		observations = append(observations, healthyObservation(component))
	}
	if _, err := runner.ListRuns(cfg.RunnerHome); err != nil {
		observations = append(observations, failedObservation("runner", "runner_unreachable", err))
	} else {
		observations = append(observations, healthyObservation("runner"))
	}
	if _, err := forge.Git(cfg.StorePath(), []string{"rev-parse", "--git-dir"}); err != nil {
		observations = append(observations, failedObservation("store", "store_unreachable", err))
	} else {
		observations = append(observations, healthyObservation("store"))
	}
	observations = append(observations, healthyObservation("serve"))
	return reportFromObservations(observations, now)
}

func lastWarning(warnings []string) string {
	if len(warnings) == 0 {
		return "バイナリを解決できません"
	}
	return warnings[len(warnings)-1]
}

// WriteDoctor は人向けの doctor 表示。
func WriteDoctor(out io.Writer, report HealthReport) {
	fmt.Fprintf(out, "system: %s\n", report.Status)
	for _, component := range report.Components {
		line := fmt.Sprintf("%-18s %-11s %s", component.Component, component.Status, component.Code)
		if strings.TrimSpace(component.Message) != "" {
			line += " - " + component.Message
		}
		if component.LastSuccessAt != nil {
			line += " (last success: " + component.LastSuccessAt.Format(time.RFC3339) + ")"
		}
		if component.LastFailureAt != nil {
			line += fmt.Sprintf(" (last failure: %s, consecutive: %d)",
				component.LastFailureAt.Format(time.RFC3339), component.ConsecutiveFailures)
		}
		fmt.Fprintln(out, line)
	}
}

func healthError(component string, observation healthObservation) error {
	message := observation.message
	if message == "" {
		message = observation.code
	}
	return newError("read", "%s の取得に失敗しました [%s]: %s", component, observation.code, message)
}

func unavailableObservation(component, code, message string) healthObservation {
	return failedObservation(component, code, fmt.Errorf("%s", message))
}

func (s *server) observeHealth(observations ...healthObservation) {
	now := time.Now().UTC()
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, observation := range observations {
		if observation.component == "" {
			continue
		}
		previous := s.health[observation.component]
		next := previous
		next.Component = observation.component
		next.Status = observation.status
		next.Code = observation.code
		next.Message = observation.message
		if observation.status == HealthHealthy {
			success := now
			next.LastSuccessAt = &success
			next.ConsecutiveFailures = 0
		} else {
			failure := now
			next.LastFailureAt = &failure
			if previous.Status == HealthHealthy || previous.ConsecutiveFailures == 0 {
				next.ConsecutiveFailures = 1
			} else {
				next.ConsecutiveFailures = previous.ConsecutiveFailures + 1
			}
		}
		s.health[observation.component] = next
	}
}

func (s *server) healthReport() HealthReport {
	s.mu.Lock()
	components := make([]ComponentHealth, 0, len(s.health)+1)
	for _, component := range s.health {
		components = append(components, component)
	}
	s.mu.Unlock()

	seenStore := false
	seenServe := false
	for _, component := range components {
		if component.Component == "store" {
			seenStore = true
		}
		if component.Component == "serve" {
			seenServe = true
		}
	}
	if !seenStore {
		components = append(components, ComponentHealth{
			Component: "store", Status: HealthDegraded, Code: "not_observed",
			Message: "serve 起動後に store の読み取りはまだありません",
		})
	}
	if !seenServe {
		components = append(components, ComponentHealth{
			Component: "serve", Status: HealthDegraded, Code: "not_observed",
			Message: "serve 起動後に投影の読み取りはまだありません",
		})
	}
	sort.SliceStable(components, func(i, j int) bool {
		return components[i].Component < components[j].Component
	})
	return HealthReport{
		Status: deriveHealthStatus(components), GeneratedAt: time.Now().UTC(), Components: components,
	}
}

func (s *server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	respondValue(w, s.healthReport(), nil)
}
