package forge

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestSnapshotChangeRefsMatchesSingleRefAPIs(t *testing.T) {
	repo := initRepo(t)
	first := strings.TrimSpace(sh(t, repo, "git", "rev-parse", "HEAD"))
	sh(t, repo, "git", "branch", "feature")
	sh(t, repo, "git", "update-ref", ChangesPrefix+"/1/ps/1", first)

	writeFileT(t, filepath.Join(repo, "next.txt"), "next\n")
	sh(t, repo, "git", "add", "next.txt")
	sh(t, repo, "git", "commit", "-m", "next")
	second := strings.TrimSpace(sh(t, repo, "git", "rev-parse", "HEAD"))
	sh(t, repo, "git", "update-ref", ChangesPrefix+"/1/ps/2", second)
	sh(t, repo, "git", "update-ref", ChangesPrefix+"/2/ps/1", first)

	snapshot, err := SnapshotChangeRefs(repo)
	if err != nil {
		t.Fatal(err)
	}
	for _, number := range []int{1, 2} {
		want, err := CurrentPatchset(repo, number)
		if err != nil {
			t.Fatal(err)
		}
		if got := snapshot.CurrentPatchsets[number]; got != want {
			t.Fatalf("change %d: snapshot=%+v single=%+v", number, got, want)
		}
	}
	for _, branch := range []string{"main", "feature"} {
		want, ok := RefSHA(repo, "refs/heads/"+branch)
		if !ok {
			t.Fatalf("branch missing: %s", branch)
		}
		if got := snapshot.BranchTips[branch]; got != want {
			t.Fatalf("branch %s: snapshot=%s single=%s", branch, got, want)
		}
	}

}
