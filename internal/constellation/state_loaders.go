package constellation

import (
	"os"

	"constellation/internal/forge"
	"constellation/internal/runner"
	"constellation/internal/tracker"
)

// domainLoaders names the mutable-domain reads used by loadState and targeted
// post-mutation synchronization. Keeping them together permits per-server
// fault injection without replacing production implementations globally.
type domainLoaders struct {
	listRequests       func(string, tracker.ListOptions) ([]tracker.Request, error)
	listChanges        func(string) ([]forge.ChangeMeta, error)
	snapshotChangeRefs func(string) (forge.ChangeRefSnapshot, error)
	listRuns           func(string) ([]runner.RunSummary, error)
	loadRequest        func(string, string) (tracker.Request, error)
	loadChange         func(string, string) (*forge.ChangeMeta, error)
	showRun            func(string, string) (runner.ShowResult, error)
	readDir            func(string) ([]os.DirEntry, error)
}

func defaultDomainLoaders() domainLoaders {
	return domainLoaders{
		listRequests:       tracker.ListRequests,
		listChanges:        forge.ListChanges,
		snapshotChangeRefs: forge.SnapshotChangeRefs,
		listRuns:           runner.ListRuns,
		loadRequest:        tracker.LoadRequest,
		loadChange:         forge.LoadChange,
		showRun:            runner.ShowRun,
		readDir:            os.ReadDir,
	}
}
