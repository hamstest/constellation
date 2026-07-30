package constellation

import (
	"bytes"
	"errors"
	"net/http"
	"os"
	"reflect"
	"testing"
	"time"

	"constellation/internal/forge"
	"constellation/internal/runner"
	"constellation/internal/tracker"
)

func TestSyncForgeRepoStateMatchesLoadStateOnPartialRefFailure(t *testing.T) {
	f := goldenFixture(t)
	cfg, err := LoadConfig(f.home)
	if err != nil {
		t.Fatal(err)
	}
	loaders := defaultDomainLoaders()
	baseSnapshot := loaders.snapshotChangeRefs
	loaders.snapshotChangeRefs = func(repo string) (forge.ChangeRefSnapshot, error) {
		snapshot, err := baseSnapshot(repo)
		if err != nil {
			return snapshot, err
		}
		// Simulate only the Change patchset for-each-ref failing. Branch tips
		// remain usable, matching SnapshotChangeRefs' partial-result contract.
		snapshot.CurrentPatchsets = map[int]forge.PatchsetPointer{}
		return snapshot, errors.New("change refs unavailable")
	}
	load := func() *State {
		tools := newTools(cfg)
		tools.loaders = loaders
		return loadState(tools)
	}

	want := load()
	got := load()
	hasBranchTip := false
	for _, change := range want.Changes {
		if change.CurrentPS != nil {
			t.Fatalf("failed patchset ref command still populated CurrentPS: %+v", change)
		}
		if change.BranchTip != nil {
			hasBranchTip = true
		}
	}
	if !hasBranchTip {
		t.Fatal("successful branch ref command did not contribute partial results")
	}
	if err := syncForgeRepoState(got, "demo"); err != nil {
		t.Fatalf("partial ref failure became a sync error: %v", err)
	}
	if err := got.readError(); err != nil {
		t.Fatalf("partial ref failure became a projection error: %v", err)
	}
	if !reflect.DeepEqual(got.Changes, want.Changes) {
		t.Fatalf("partial sync differs from loadState:\ngot=%+v\nwant=%+v", got.Changes, want.Changes)
	}
}

func TestSuccessfulStartTargetLoadFailuresFallBackToDomainLists(t *testing.T) {
	f := newFixture(t, "exit 0")
	f.track("new", "--title", "target fallback", "--project", "demo", "--level", "C")
	f.mustCst("approve", "T-000001")

	state := fixtureState(t, f)
	loaders := state.tools.loaders
	loaders.loadRequest = func(string, string) (tracker.Request, error) {
		return tracker.Request{}, errors.New("injected request load failure")
	}
	loaders.showRun = func(string, string) (runner.ShowResult, error) {
		return runner.ShowResult{}, errors.New("injected run load failure")
	}
	state.tools.loaders = loaders

	summary, err := Reconcile(state, &bytes.Buffer{}, ReconcileOptions{Once: true, UpdateState: true})
	if err != nil || summary.Failed != 0 || summary.Executed == 0 {
		t.Fatalf("summary=%+v err=%v", summary, err)
	}
	request, found := state.request("T-000001")
	if !found || request.Status != "in_progress" || len(request.Links.Runs) != 1 {
		t.Fatalf("tracker ListRequests fallback did not publish the successful start: %+v", request)
	}
	if len(state.Runs) != 1 || state.Runs[0].RunID != request.Links.Runs[0] {
		t.Fatalf("runner ListRuns fallback did not publish the successful start: %+v", state.Runs)
	}
	if err := state.readError(); err != nil {
		t.Fatalf("successful domain fallbacks became a projection error: %v", err)
	}
}

func TestSuccessfulStartReadDirFailureFallsBackToRunnerList(t *testing.T) {
	f := newFixture(t, "exit 0")
	f.track("new", "--title", "directory fallback", "--project", "demo", "--level", "C")
	f.mustCst("approve", "T-000001")

	state := fixtureState(t, f)
	loaders := state.tools.loaders
	baseListRuns := loaders.listRuns
	listCalls := 0
	loaders.readDir = func(string) ([]os.DirEntry, error) {
		return nil, errors.New("injected runs directory failure")
	}
	loaders.listRuns = func(home string) ([]runner.RunSummary, error) {
		listCalls++
		return baseListRuns(home)
	}
	state.tools.loaders = loaders

	summary, err := Reconcile(state, &bytes.Buffer{}, ReconcileOptions{Once: true, UpdateState: true})
	if err != nil || summary.Failed != 0 || summary.Executed == 0 {
		t.Fatalf("summary=%+v err=%v", summary, err)
	}
	if listCalls != 1 || len(state.Runs) != 1 {
		t.Fatalf("runner directory fallback calls=%d runs=%+v", listCalls, state.Runs)
	}
	if err := state.readError(); err != nil {
		t.Fatalf("successful runner fallback became a projection error: %v", err)
	}
}

func TestSuccessfulChangeTargetLoadFailureFallsBackToForgeList(t *testing.T) {
	f := newFixture(t, "exit 0")
	f.track("new", "--title", "change target fallback", "--project", "demo", "--level", "C")
	f.mustCst("approve", "T-000001")
	f.mustCst("reconcile", "--once")
	f.waitForRuns(30 * time.Second)

	state := fixtureState(t, f)
	loaders := state.tools.loaders
	baseListChanges := loaders.listChanges
	listCalls := 0
	loaders.loadChange = func(string, string) (*forge.ChangeMeta, error) {
		return nil, errors.New("injected change load failure")
	}
	loaders.listChanges = func(repo string) ([]forge.ChangeMeta, error) {
		listCalls++
		return baseListChanges(repo)
	}
	state.tools.loaders = loaders

	summary, err := Reconcile(state, &bytes.Buffer{}, ReconcileOptions{Once: true, UpdateState: true})
	if err != nil || summary.Failed != 0 || summary.Executed == 0 {
		t.Fatalf("summary=%+v err=%v", summary, err)
	}
	request, found := state.request("T-000001")
	if !found || len(request.Links.Changes) != 1 || len(state.Changes) != 1 {
		t.Fatalf("forge ListChanges fallback did not publish the successful change: request=%+v changes=%+v",
			request, state.Changes)
	}
	if listCalls != 1 {
		t.Fatalf("forge ListChanges fallback calls=%d want=1", listCalls)
	}
	if err := state.readError(); err != nil {
		t.Fatalf("successful forge fallback became a projection error: %v", err)
	}
}

func TestTargetAndDomainLoadFailureDoesNotPublishHealthyProjection(t *testing.T) {
	f := newFixture(t, "exit 0")
	f.track("new", "--title", "failed fallback", "--project", "demo", "--level", "C")
	f.mustCst("approve", "T-000001")

	state := fixtureState(t, f)
	loaders := state.tools.loaders
	loaders.loadRequest = func(string, string) (tracker.Request, error) {
		return tracker.Request{}, errors.New("injected request load failure")
	}
	loaders.listRequests = func(string, tracker.ListOptions) ([]tracker.Request, error) {
		return nil, errors.New("injected tracker list failure")
	}
	state.tools.loaders = loaders

	summary, err := Reconcile(state, &bytes.Buffer{}, ReconcileOptions{Once: true, UpdateState: true})
	if err != nil || summary.Failed != 0 || summary.Executed == 0 {
		t.Fatalf("summary=%+v err=%v", summary, err)
	}
	if err := state.readError(); err == nil {
		t.Fatal("target and domain load failures left the projection healthy")
	}

	sf := newServeFixture(t, f)
	sf.server.refreshState(state)
	if code, body := sf.get("/api/status"); code == http.StatusOK {
		t.Fatalf("stale projection was published as a successful API value: %s", body)
	}
}

func TestRouteMetricsRequestOrderMatchesFreshLoad(t *testing.T) {
	f := newFixture(t, "exit 0")
	f.track("new", "--title", "route metrics order", "--project", "demo", "--level", "C")
	runID := "run-20260101000001-0001"
	f.fabricateRun(fakeRun{
		id: runID, status: "succeeded", task: "T-000001", workspace: f.repo,
		sections: map[string]string{
			"発見した問題": "- issue alpha\n- issue beta\n- issue gamma",
			"発見したバグ": "- bug alpha\n- bug beta\n- bug gamma",
		},
	})
	f.track("link", "T-000001", "--run", runID)

	sf := newServeFixture(t, f)
	loaders := sf.server.loaders
	baseListRequests := loaders.listRequests
	listCalls := 0
	loaders.listRequests = func(home string, options tracker.ListOptions) ([]tracker.Request, error) {
		listCalls++
		return baseListRequests(home, options)
	}
	sf.server.loaders = loaders

	sf.mustPost("/api/reconcile", map[string]any{"dry_run": false})
	if listCalls != 2 {
		t.Fatalf("ListRequests calls=%d want=2 (decision load plus post-route synchronization)", listCalls)
	}

	var got MetricsResult
	decodeJSON(t, sf.mustGet("/api/metrics"), &got)
	want := Metrics(fixtureState(t, f))
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("post-route HTTP metrics differ from a fresh load:\ngot=%+v\nwant=%+v", got, want)
	}
}
