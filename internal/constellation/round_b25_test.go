package constellation

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"constellation/internal/forge"
)

func TestHealthStatusDerivation(t *testing.T) {
	now := time.Now().UTC()
	tests := []struct {
		name         string
		observations []healthObservation
		want         HealthStatus
	}{
		{"healthy", []healthObservation{healthyObservation("tracker"), healthyObservation("runner")}, HealthHealthy},
		{"degraded", []healthObservation{healthyObservation("tracker"), failedObservation("runner", "runner_unreachable", errors.New("down"))}, HealthDegraded},
		{"unavailable", []healthObservation{failedObservation("tracker", "tracker_unreachable", errors.New("down"))}, HealthUnavailable},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := reportFromObservations(test.observations, now).Status; got != test.want {
				t.Fatalf("status=%s want=%s", got, test.want)
			}
		})
	}
}

func TestHealthObservationRecovery(t *testing.T) {
	s := newServer(Config{}, nil)
	s.observeHealth(failedObservation("tracker", "tracker_unreachable", errors.New("down")))
	s.observeHealth(failedObservation("tracker", "tracker_unreachable", errors.New("still down")))
	failed := s.healthReport()
	if len(failed.Components) != 3 { // tracker + not-observed store / serve
		t.Fatalf("components=%+v", failed.Components)
	}
	var trackerHealth ComponentHealth
	for _, component := range failed.Components {
		if component.Component == "tracker" {
			trackerHealth = component
		}
	}
	if trackerHealth.ConsecutiveFailures != 2 || trackerHealth.LastFailureAt == nil {
		t.Fatalf("failure history=%+v", trackerHealth)
	}
	s.observeHealth(healthyObservation("tracker"))
	for _, component := range s.healthReport().Components {
		if component.Component == "tracker" {
			if component.Status != HealthHealthy || component.ConsecutiveFailures != 0 ||
				component.LastSuccessAt == nil || component.LastFailureAt == nil {
				t.Fatalf("recovered health=%+v", component)
			}
		}
	}
}

func TestDoctorJSONDiagnosticOutput(t *testing.T) {
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "config.json"), []byte(`{"tracker_home": 3}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	exit := RunCLI([]string{"--home", home, "doctor", "--json"}, strings.NewReader(""), &stdout, &stderr)
	if exit != 1 {
		t.Fatalf("exit=%d stdout=%s stderr=%s", exit, stdout.String(), stderr.String())
	}
	var report HealthReport
	if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
		t.Fatalf("doctor JSON=%q: %v", stdout.String(), err)
	}
	if report.Status != HealthUnavailable || len(report.Components) == 0 ||
		report.Components[0].Code != "config_invalid" {
		t.Fatalf("report=%+v", report)
	}
}

func TestListAPISeparatesEmptyFromReadFailure(t *testing.T) {
	s := newServer(Config{}, nil)
	s.mu.Lock()
	s.cache = projectionCache{
		computedAt: time.Now(), inbox: InboxResult{Items: []InboxItem{}, Warnings: []string{}},
		status: StatusResult{},
	}
	s.mu.Unlock()

	request := httptest.NewRequest(http.MethodGet, "/api/inbox", nil)
	response := httptest.NewRecorder()
	s.handler().ServeHTTP(response, request)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"items":[]`) {
		t.Fatalf("empty response: %d %s", response.Code, response.Body.String())
	}

	s.mu.Lock()
	s.cache.err = errors.New("tracker read failed")
	s.mu.Unlock()
	response = httptest.NewRecorder()
	s.handler().ServeHTTP(response, request)
	if response.Code != http.StatusInternalServerError ||
		!strings.Contains(response.Body.String(), `"code":"internal_error"`) {
		t.Fatalf("failure response: %d %s", response.Code, response.Body.String())
	}
}

func fixtureState(t *testing.T, f *fixture) *State {
	t.Helper()
	cfg, err := LoadConfig(f.home)
	if err != nil {
		t.Fatal(err)
	}
	return loadState(newTools(cfg))
}

func countLeasedWorktrees(t *testing.T, repo string) int {
	t.Helper()
	worktrees, err := forge.RegisteredWorktrees(repo)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, worktree := range worktrees {
		if isLeasedWorktreePath(worktree.Path) {
			count++
		}
	}
	return count
}

func TestReconcileRow1FaultInjectionConverges(t *testing.T) {
	for step := 1; step <= 5; step++ {
		t.Run("step-"+itoa(step), func(t *testing.T) {
			f := newFixture(t, "exit 0")
			f.track("new", "--title", "fault row1", "--project", "demo", "--level", "C")
			f.mustCst("approve", "T-000001")

			summary, err := Reconcile(fixtureState(t, f), &bytes.Buffer{}, ReconcileOptions{
				Once: true,
				AfterStep: func(row int, _ string, current int) error {
					if row == rowStart && current == step {
						return errors.New("injected after step")
					}
					return nil
				},
			})
			if err != nil || summary.Failed != 1 {
				t.Fatalf("first pass summary=%+v err=%v", summary, err)
			}
			if step == 1 {
				inbox := Inbox(fixtureState(t, f))
				found := false
				for _, item := range inbox.Items {
					if item.Kind == KindPartial {
						found = strings.Contains(item.Command, "cst reconcile") &&
							strings.Contains(item.Command, "forge -C")
					}
				}
				if !found {
					t.Fatalf("部分進行が inbox にありません: %+v", inbox.Items)
				}
			}
			var convergence bytes.Buffer
			converged, err := Reconcile(fixtureState(t, f), &convergence, ReconcileOptions{Once: true})
			if err != nil {
				t.Fatal(err)
			}
			if converged.Failed != 0 {
				t.Fatalf("convergence failed: %+v\n%s", converged, convergence.String())
			}
			request := f.requestJSON("T-000001")
			runs := f.runsJSON()
			if len(runs) != 1 || len(request.Links.Runs) != 1 ||
				request.Links.Runs[0] != runs[0].RunID || request.Status != "in_progress" {
				t.Fatalf("request=%+v runs=%+v", request, runs)
			}
			if leases := countLeasedWorktrees(t, f.repo); leases != 1 {
				t.Fatalf("lease=%d want=1", leases)
			}
		})
	}
}

func TestReconcileRow2FaultInjectionConverges(t *testing.T) {
	for step := 1; step <= 3; step++ {
		t.Run("step-"+itoa(step), func(t *testing.T) {
			f := newFixture(t, "exit 0")
			f.track("new", "--title", "fault row2", "--project", "demo", "--level", "C")
			f.mustCst("approve", "T-000001")
			f.mustCst("reconcile", "--once")
			f.waitForRuns(30 * time.Second)

			summary, err := Reconcile(fixtureState(t, f), &bytes.Buffer{}, ReconcileOptions{
				Once: true,
				AfterStep: func(row int, _ string, current int) error {
					if row == rowChange && current == step {
						return errors.New("injected after step")
					}
					return nil
				},
			})
			if err != nil || summary.Failed != 1 {
				t.Fatalf("first pass summary=%+v err=%v", summary, err)
			}
			var convergence bytes.Buffer
			converged, err := Reconcile(fixtureState(t, f), &convergence, ReconcileOptions{Once: true})
			if err != nil {
				t.Fatal(err)
			}
			if converged.Failed != 0 {
				t.Fatalf("convergence failed: %+v\n%s", converged, convergence.String())
			}
			request := f.requestJSON("T-000001")
			changes := f.changesJSON()
			if len(changes) != 1 || len(request.Links.Changes) != 1 ||
				request.Links.Changes[0] != "repo:"+changes[0].ID {
				t.Fatalf("request=%+v changes=%+v", request, changes)
			}
		})
	}
}

func TestReconcileFailedChangePublishesOrphanChange(t *testing.T) {
	f := newFixture(t, "exit 0")
	f.track("new", "--title", "failed change projection", "--project", "demo", "--level", "C")
	f.mustCst("approve", "T-000001")
	f.mustCst("reconcile", "--once")
	f.waitForRuns(30 * time.Second)

	state := fixtureState(t, f)
	summary, err := Reconcile(state, &bytes.Buffer{}, ReconcileOptions{
		Once:        true,
		UpdateState: true,
		AfterStep: func(row int, _ string, current int) error {
			if row == rowChange && current == 2 {
				return errors.New("injected after change creation")
			}
			return nil
		},
	})
	if err != nil || summary.Failed != 1 {
		t.Fatalf("summary=%+v err=%v", summary, err)
	}

	sf := newServeFixture(t, f)
	sf.server.refreshState(state)
	var status StatusResult
	decodeJSON(t, sf.mustGet("/api/status"), &status)
	var change *Change
	for index := range status.Rows {
		if status.Rows[index].Request.ID == "T-000001" && len(status.Rows[index].Changes) == 1 {
			change = &status.Rows[index].Changes[0]
			break
		}
	}
	if change == nil {
		t.Fatalf("status rows=%+v, want the unlinked change created before tracker link failed", status.Rows)
	}
	if change.Task == nil || *change.Task != "T-000001" {
		t.Fatalf("unlinked change=%+v, want task T-000001", change)
	}
	request, found := state.request("T-000001")
	if !found || len(request.Links.Changes) != 0 {
		t.Fatalf("request should remain unlinked after injected failure: %+v", request)
	}
}

func TestRerunCopiesInputManifestAndAllowsProfileChange(t *testing.T) {
	f := newFixture(t, "exit 0")
	for _, name := range []string{"auto", "alternate"} {
		f.write(filepath.Join(f.home, "profiles", name+".json"), mustJSON(map[string]any{
			"adapter":       "command",
			"command":       []string{helperBinary, "quiet", "{workspace}"},
			"env_allowlist": []string{},
			"mcp_servers":   map[string]any{},
			"knowledge":     nil,
		}))
	}
	f.track("new", "--title", "rerun contract", "--project", "demo", "--level", "C")
	f.mustCst("approve", "T-000001")
	f.mustCst("reconcile", "--once")
	f.waitForRuns(30 * time.Second)
	original := f.runsJSON()[0]
	originalInput, err := os.ReadFile(filepath.Join(f.home, "runs", original.RunID, "input.md"))
	if err != nil {
		t.Fatal(err)
	}

	f.mustCst("rerun", original.RunID)
	f.waitForRuns(30 * time.Second)
	f.mustCst("rerun", original.RunID, "--profile", "alternate")
	f.waitForRuns(30 * time.Second)

	runs := f.runsJSON()
	if len(runs) != 3 {
		t.Fatalf("runs=%+v", runs)
	}
	profiles := map[string]bool{}
	for _, run := range runs {
		if run.RunID == original.RunID {
			continue
		}
		input, err := os.ReadFile(filepath.Join(f.home, "runs", run.RunID, "input.md"))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(input, originalInput) {
			t.Fatalf("%s の input.md が元 run と異なります", run.RunID)
		}
		var manifest struct {
			RerunOf   string  `json:"rerun_of"`
			Project   *string `json:"project"`
			Task      *string `json:"task"`
			Profile   string  `json:"profile"`
			Workspace string  `json:"workspace"`
		}
		raw, err := os.ReadFile(filepath.Join(f.home, "runs", run.RunID, "manifest.json"))
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, &manifest); err != nil {
			t.Fatal(err)
		}
		if manifest.RerunOf != original.RunID || taskOf(manifest.Project) != "demo" ||
			taskOf(manifest.Task) != "T-000001" {
			t.Fatalf("manifest=%+v", manifest)
		}
		profiles[manifest.Profile] = true
	}
	if !profiles["auto"] || !profiles["alternate"] {
		t.Fatalf("profiles=%+v", profiles)
	}
	request := f.requestJSON("T-000001")
	if len(request.Links.Runs) != 3 {
		t.Fatalf("run links=%+v", request.Links.Runs)
	}
	if leases := countLeasedWorktrees(t, f.repo); leases != 1 {
		t.Fatalf("pristine lease を再利用していません: %d", leases)
	}
}
