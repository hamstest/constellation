package constellation

import (
	"errors"
	"strings"

	"constellation/internal/forge"
	"constellation/internal/tracker"
)

// resetDerivedState invalidates values memoized from the three mutable
// domains. Callers update Requests, Changes, or Runs before publishing State.
func resetDerivedState(state *State) {
	state.joined = nil
	state.noOutcome = nil
}

func requestFromTracker(request tracker.Request) Request {
	return Request{
		ID: request.ID, Kind: string(request.Kind), Title: request.Title, Status: request.Status,
		Backlog: request.Backlog, Project: request.Project, Level: request.Level,
		Knowledge: append([]string{}, request.Knowledge...),
		Links: Links{
			Changes: request.Links.Changes, Runs: request.Links.Runs,
			Issues: request.Links.Issues, Parent: request.Links.Parent,
			DependsOn: request.Links.DependsOn,
		},
		Origin: request.Origin, Body: request.Body,
	}
}

func syncTrackerState(state *State) error {
	requests, err := state.tools.loaders.listRequests(state.cfg.TrackerHome, tracker.ListOptions{})
	if err != nil {
		recordStateSyncError(state, "tracker", "tracker_unreachable", err)
		return err
	}
	state.Requests = make([]Request, 0, len(requests))
	for _, request := range requests {
		state.Requests = append(state.Requests, requestFromTracker(request))
	}
	resetDerivedState(state)
	return nil
}

func changeFromForge(meta forge.ChangeMeta, label, forgeName string, refs forge.ChangeRefSnapshot) Change {
	change := Change{
		ID: meta.ID, Number: meta.Number, Title: meta.Title, Branch: meta.Branch,
		Status: meta.Status, Level: meta.Level, Task: meta.Task, MergedCommit: meta.MergedCommit,
		Repo: label, Ref: forgeName + ":" + meta.ID,
	}
	if current, ok := refs.CurrentPatchsets[meta.Number]; ok {
		change.CurrentPS = &current
	}
	if tip, ok := refs.BranchTips[meta.Branch]; ok {
		change.BranchTip = &tip
	}
	for _, review := range meta.Reviews {
		change.Reviews = append(change.Reviews, ReviewRecord{
			Ps: review.Ps, By: review.By, Kind: normalizedReviewKind(review.Kind),
			Verdict: review.Verdict, Notes: review.Notes,
		})
	}
	for _, verify := range meta.Verify {
		change.Verify = append(change.Verify, VerifyRecord{
			Ps: verify.Ps, Command: verify.Command, Ok: verify.Ok, Exit: verify.Exit,
		})
	}
	return change
}

func syncForgeRepoState(state *State, label string) error {
	repoPath, ok := state.cfg.RepoPath(label)
	if !ok {
		return nil
	}
	metas, err := state.tools.loaders.listChanges(repoPath)
	if err != nil {
		component := "forge:" + label
		recordStateSyncError(state, component, "forge_unreachable", err)
		return err
	}
	refs, _ := state.tools.loaders.snapshotChangeRefs(repoPath)
	forgeName := state.forgeName(label)
	updated := make([]Change, 0, len(metas))
	for _, meta := range metas {
		updated = append(updated, changeFromForge(meta, label, forgeName, refs))
	}

	changes := make([]Change, 0, len(state.Changes)-changesForRepo(state.Changes, label)+len(updated))
	inserted := false
	for _, change := range state.Changes {
		if change.Repo == label {
			if !inserted {
				changes = append(changes, updated...)
				inserted = true
			}
			continue
		}
		changes = append(changes, change)
	}
	if !inserted {
		changes = append(changes, updated...)
	}
	state.Changes = changes
	resetDerivedState(state)
	return nil
}

func changesForRepo(changes []Change, label string) int {
	count := 0
	for _, change := range changes {
		if change.Repo == label {
			count++
		}
	}
	return count
}

func syncAllForgeState(state *State) error {
	var errs []error
	for _, label := range state.cfg.RepoLabels() {
		if err := syncForgeRepoState(state, label); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func syncRunnerState(state *State) error {
	runs, err := state.tools.loaders.listRuns(state.cfg.RunnerHome)
	if err != nil {
		recordStateSyncError(state, "runner", "runner_unreachable", err)
		return err
	}
	state.Runs = make([]Run, 0, len(runs))
	for _, run := range runs {
		state.Runs = append(state.Runs, Run(run))
	}
	state.details = map[string]*RunDetail{}
	resetDerivedState(state)
	return nil
}

func syncTrackerAndRunnerState(state *State) error {
	return errors.Join(syncTrackerState(state), syncRunnerState(state))
}

func recordStateSyncError(state *State, component, code string, err error) {
	state.tools.warn(component + " を再読み込みできません: " + err.Error())
	observation := failedObservation(component, code, err)
	state.observations = append(state.observations, observation)
	state.readErrors = append(state.readErrors, healthError(component, observation))
}

func mutationSyncForRef(ref string) func(*State) error {
	ref = strings.TrimSpace(ref)
	switch {
	case strings.HasPrefix(ref, "run-"):
		return syncRunnerState
	case strings.Contains(ref, "CH-"):
		return syncAllForgeState
	default:
		return syncTrackerState
	}
}
