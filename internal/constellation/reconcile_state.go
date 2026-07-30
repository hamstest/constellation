package constellation

import (
	"path/filepath"
	"strings"

	"constellation/internal/forge"
)

// syncPlanState applies one plan's observable side effects with targeted
// reads. It deliberately avoids the full-domain List* loaders used by
// loadState.
func (s *session) syncPlanState(p plan) {
	switch p.row {
	case rowStart:
		s.syncRequestTarget(p.ref)
		s.syncNewRuns()
	case rowChange:
		if strings.Contains(p.ref, "CH-") {
			s.syncChangeTarget(p.ref)
		} else {
			s.syncRequestTarget(p.ref)
		}
	case rowVerify, rowSubmit:
		s.syncChangeTarget(p.ref)
	case rowAccept:
		s.syncRequestTarget(p.ref)
	case rowRoute:
		_ = syncTrackerState(s.state)
	case rowReturn:
		resetDerivedState(s.state)
	case rowReview:
		s.syncChangeTarget(p.ref)
		s.syncNewRuns()
	case rowFix:
		s.syncKnownRuns()
	}
}

// syncFailedPlanState fully reloads every mutable domain that may have been
// changed before a plan failed. A failed step can leave an object that is not
// reachable through the plan's original links, so targeted reads are not
// sufficient on this uncommon path.
func (s *session) syncFailedPlanState(p plan) {
	switch p.row {
	case rowStart:
		_ = syncTrackerAndRunnerState(s.state)
	case rowChange:
		_ = syncTrackerState(s.state)
		s.syncFailedPlanForgeState(p)
	case rowVerify, rowSubmit:
		s.syncFailedPlanForgeState(p)
	case rowAccept, rowRoute:
		_ = syncTrackerState(s.state)
	case rowReturn:
		resetDerivedState(s.state)
	case rowReview:
		s.syncFailedPlanForgeState(p)
		_ = syncRunnerState(s.state)
	case rowFix:
		_ = syncRunnerState(s.state)
	}
}

func (s *session) syncFailedPlanForgeState(p plan) {
	if label, ok := s.planRepoLabel(p); ok {
		_ = syncForgeRepoState(s.state, label)
		return
	}
	_ = syncAllForgeState(s.state)
}

func (s *session) planRepoLabel(p plan) (string, bool) {
	if request, found := s.state.request(p.ref); found {
		label, _, ok := s.state.cfg.RepoFor(request.Project)
		return label, ok
	}
	label, _, ok := changeTarget(s.state, p.ref)
	return label, ok
}

func (s *session) syncRequestTarget(id string) {
	request, err := s.state.tools.loaders.loadRequest(s.state.cfg.TrackerHome, id)
	var updated Request
	if err != nil {
		s.state.tools.warn("tracker request refresh failed: " + id + ": " + err.Error())
		if syncTrackerState(s.state) != nil {
			return
		}
		var found bool
		updated, found = s.state.request(id)
		if !found {
			return
		}
	} else {
		updated = requestFromTracker(request)
		replaced := false
		for index := range s.state.Requests {
			if s.state.Requests[index].ID == updated.ID {
				s.state.Requests[index] = updated
				replaced = true
				break
			}
		}
		if !replaced {
			s.state.Requests = append(s.state.Requests, updated)
		}
	}
	for _, runID := range updated.Links.Runs {
		if _, found := s.state.run(runID); !found {
			s.syncRunTarget(runID)
		}
	}
	for _, ref := range updated.Links.Changes {
		if _, found := s.state.changeByRef(ref); !found {
			s.syncChangeTarget(ref)
		}
	}
	resetDerivedState(s.state)
}

func (s *session) syncChangeTarget(ref string) {
	label, id, ok := changeTarget(s.state, ref)
	if !ok {
		return
	}
	repoPath, ok := s.state.cfg.RepoPath(label)
	if !ok {
		return
	}
	meta, err := s.state.tools.loaders.loadChange(repoPath, id)
	if err != nil {
		s.state.tools.warn("forge change refresh failed: " + ref + ": " + err.Error())
		_ = syncForgeRepoState(s.state, label)
		return
	}
	refs := forge.ChangeRefSnapshot{
		CurrentPatchsets: map[int]forge.PatchsetPointer{},
		BranchTips:       map[string]string{},
	}
	if current, err := forge.CurrentPatchset(repoPath, meta.Number); err == nil {
		refs.CurrentPatchsets[meta.Number] = current
	}
	if tip, found := forge.RefSHA(repoPath, "refs/heads/"+meta.Branch); found {
		refs.BranchTips[meta.Branch] = tip
	}
	updated := changeFromForge(*meta, label, s.state.forgeName(label), refs)
	replaced := false
	for index := range s.state.Changes {
		if s.state.Changes[index].Repo == label && s.state.Changes[index].ID == meta.ID {
			s.state.Changes[index] = updated
			replaced = true
			break
		}
	}
	if !replaced {
		s.state.Changes = append(s.state.Changes, updated)
	}
	resetDerivedState(s.state)
}

func changeTarget(state *State, ref string) (string, string, bool) {
	ref = strings.TrimSpace(ref)
	for _, change := range state.Changes {
		if ref == change.Ref || ref == change.ID {
			return change.Repo, change.ID, true
		}
	}
	prefix, id, hasPrefix := strings.Cut(ref, ":")
	if hasPrefix {
		for _, label := range state.cfg.RepoLabels() {
			if prefix == label || prefix == state.forgeName(label) {
				return label, id, strings.HasPrefix(id, "CH-")
			}
		}
		return "", "", false
	}
	labels := state.cfg.RepoLabels()
	if len(labels) == 1 && strings.HasPrefix(ref, "CH-") {
		return labels[0], ref, true
	}
	return "", "", false
}

func (s *session) syncRunTarget(runID string) {
	info, err := s.state.tools.loaders.showRun(s.state.cfg.RunnerHome, runID)
	if err != nil {
		s.state.tools.warn("runner run refresh failed: " + runID + ": " + err.Error())
		_ = syncRunnerState(s.state)
		return
	}
	updated := Run{
		RunID: info.Manifest.RunID, Status: info.Status.Status, Exit: info.Status.Exit,
		Adapter: info.Manifest.Adapter, Profile: info.Manifest.Profile,
		Project: info.Manifest.Project, Task: info.Manifest.Task,
		StartedAt: info.Status.StartedAt, EndedAt: info.Status.EndedAt,
	}
	replaced := false
	for index := range s.state.Runs {
		if s.state.Runs[index].RunID == runID {
			s.state.Runs[index] = updated
			replaced = true
			break
		}
	}
	if !replaced {
		s.state.Runs = append(s.state.Runs, updated)
	}
	delete(s.state.details, runID)
	resetDerivedState(s.state)
}

func (s *session) syncNewRuns() {
	entries, err := s.state.tools.loaders.readDir(filepath.Join(s.state.cfg.RunnerHome, "runs"))
	if err != nil {
		s.state.tools.warn("runner runs refresh failed: " + err.Error())
		_ = syncRunnerState(s.state)
		return
	}
	known := make(map[string]bool, len(s.state.Runs))
	for _, run := range s.state.Runs {
		known[run.RunID] = true
	}
	for _, entry := range entries {
		if entry.IsDir() && !known[entry.Name()] {
			s.syncRunTarget(entry.Name())
		}
	}
}

func (s *session) syncKnownRuns() {
	for _, run := range append([]Run(nil), s.state.Runs...) {
		s.syncRunTarget(run.RunID)
	}
}
