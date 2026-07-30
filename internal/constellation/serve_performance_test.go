package constellation

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"constellation/internal/forge"
	"constellation/internal/runner"
	"constellation/internal/tracker"
)

type domainLoadCounts struct {
	mu      sync.Mutex
	tracker int
	changes int
	refs    int
	runner  int
}

func countingDomainLoaders(counts *domainLoadCounts) domainLoaders {
	loaders := defaultDomainLoaders()
	base := loaders
	loaders.listRequests = func(home string, options tracker.ListOptions) ([]tracker.Request, error) {
		counts.mu.Lock()
		counts.tracker++
		counts.mu.Unlock()
		return base.listRequests(home, options)
	}
	loaders.listChanges = func(repo string) ([]forge.ChangeMeta, error) {
		counts.mu.Lock()
		counts.changes++
		counts.mu.Unlock()
		return base.listChanges(repo)
	}
	loaders.snapshotChangeRefs = func(repo string) (forge.ChangeRefSnapshot, error) {
		counts.mu.Lock()
		counts.refs++
		counts.mu.Unlock()
		return base.snapshotChangeRefs(repo)
	}
	loaders.listRuns = func(home string) ([]runner.RunSummary, error) {
		counts.mu.Lock()
		counts.runner++
		counts.mu.Unlock()
		return base.listRuns(home)
	}
	return loaders
}

func (c *domainLoadCounts) snapshot() domainLoadCounts {
	c.mu.Lock()
	defer c.mu.Unlock()
	return domainLoadCounts{
		tracker: c.tracker, changes: c.changes, refs: c.refs, runner: c.runner,
	}
}

func TestServeReconcileAndAutopilotPerformOneFullDomainLoad(t *testing.T) {
	for _, tc := range []struct {
		name      string
		autopilot bool
	}{
		{name: "reconcile"},
		{name: "autopilot", autopilot: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, "exit 0")
			f.track("new", "--title", tc.name+" loader count", "--project", "demo", "--level", "C")
			f.track("approve", "T-000001")
			sf := newServeFixture(t, f)
			counts := &domainLoadCounts{}
			sf.server.loaders = countingDomainLoaders(counts)

			if tc.autopilot {
				sf.server.setAutopilotHuman(true)
				sf.server.tick()
			} else {
				sf.mustPost("/api/reconcile", map[string]any{"dry_run": false})
			}

			got := counts.snapshot()
			if got.tracker != 1 || got.changes != 1 || got.refs != 1 || got.runner != 1 {
				t.Fatalf("full-domain loaders were not called exactly once: tracker=%d changes=%d refs=%d runner=%d",
					got.tracker, got.changes, got.refs, got.runner)
			}
			cache := sf.server.cachedProjection(false)
			request, found := cache.state.request("T-000001")
			if !found || request.Status != "in_progress" || len(request.Links.Runs) != 1 ||
				len(cache.state.Runs) != 1 {
				t.Fatalf("targeted reconciliation state was not published: request=%+v runs=%+v",
					request, cache.state.Runs)
			}
		})
	}
}

func TestLoadStateGitStartsDoNotScaleWithItemCount(t *testing.T) {
	f := newFixture(t, "exit 0")
	f.sh(f.repo, "git", "checkout", "-b", "perf-load")
	f.write(f.repo+"/perf-load.txt", "performance\n")
	f.sh(f.repo, "git", "add", "perf-load.txt")
	f.sh(f.repo, "git", "-c", "user.name=tester", "-c", "user.email=tester@example.com",
		"commit", "-m", "performance fixture")
	f.sh(f.repo, "git", "checkout", "main")

	addItems := func(from, to int) {
		t.Helper()
		for index := from; index < to; index++ {
			if _, err := tracker.CreateRequest(f.tracker, tracker.NewOptions{
				Title:   fmt.Sprintf("performance request %02d", index),
				Project: "demo", Level: "C", Kind: tracker.KindRequest,
			}); err != nil {
				t.Fatal(err)
			}
			title := fmt.Sprintf("performance change %02d", index)
			task := fmt.Sprintf("T-%06d", index+1)
			level := "C"
			if _, err := forge.CreateChange(f.repo, forge.CreateChangeOptions{
				Branch: "perf-load", Title: &title, Task: &task, Level: &level,
			}); err != nil {
				t.Fatal(err)
			}
		}
	}

	countLoadStateGit := func() int {
		t.Helper()
		count := 0
		restore := forge.SetGitCommandObserverForTesting(func(string, []string) {
			count++
		})
		defer restore()
		cfg, err := LoadConfig(f.home)
		if err != nil {
			t.Fatal(err)
		}
		_ = loadState(newTools(cfg))
		return count
	}

	addItems(0, 20)
	twenty := countLoadStateGit()
	addItems(20, 40)
	forty := countLoadStateGit()
	if forty != twenty {
		t.Fatalf("loadState git starts scaled with item count: 20 items=%d, 40 items=%d", twenty, forty)
	}
	t.Logf("loadState git starts: 20 items=%d, 40 items=%d", twenty, forty)

	sf := newServeFixture(t, f)
	measureRequest := func() time.Duration {
		started := time.Now()
		sf.mustGet("/api/request?id=T-000001")
		return time.Since(started)
	}
	first := measureRequest()
	elapsed := first
	if first >= 300*time.Millisecond {
		elapsed = measureRequest()
	}
	if elapsed >= 300*time.Millisecond {
		t.Fatalf("GET /api/request with 40 work items and 40 changes exceeded 300ms: first=%s retry=%s",
			first, elapsed)
	}
	t.Logf("GET /api/request with 40 work items and 40 changes: first=%s accepted=%s", first, elapsed)
}
