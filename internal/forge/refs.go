package forge

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
)

// ChangeRefSnapshot is the current ref-derived state needed to decorate a
// repository's Changes. Missing patchsets and branches are absent from the
// corresponding map.
type ChangeRefSnapshot struct {
	CurrentPatchsets map[int]PatchsetPointer
	BranchTips       map[string]string
}

// SnapshotChangeRefs reads all Change patchsets and local branch tips with one
// for-each-ref invocation each. The returned snapshot may contain the results
// of one command when the other command fails.
func SnapshotChangeRefs(repo string) (ChangeRefSnapshot, error) {
	snapshot := ChangeRefSnapshot{
		CurrentPatchsets: map[int]PatchsetPointer{},
		BranchTips:       map[string]string{},
	}
	var errs []error

	changes, err := Git(repo, []string{
		"for-each-ref", "--format=%(refname) %(objectname)", ChangesPrefix,
	})
	if err != nil {
		errs = append(errs, err)
	} else {
		prefix := ChangesPrefix + "/"
		for _, line := range strings.Split(changes.Stdout, "\n") {
			fields := strings.Fields(strings.TrimSpace(line))
			if len(fields) != 2 || !strings.HasPrefix(fields[0], prefix) {
				continue
			}
			segments := strings.Split(strings.TrimPrefix(fields[0], prefix), "/")
			if len(segments) != 3 || segments[1] != "ps" {
				continue
			}
			number, numberErr := strconv.Atoi(segments[0])
			patchset, patchsetErr := strconv.Atoi(segments[2])
			if numberErr != nil || patchsetErr != nil || number <= 0 || patchset <= 0 {
				continue
			}
			current, found := snapshot.CurrentPatchsets[number]
			if !found || patchset > current.Ps {
				snapshot.CurrentPatchsets[number] = PatchsetPointer{Ps: patchset, Sha: fields[1]}
			}
		}
	}

	branches, err := Git(repo, []string{
		"for-each-ref", "--format=%(refname) %(objectname)", "refs/heads",
	})
	if err != nil {
		errs = append(errs, err)
	} else {
		for _, line := range strings.Split(branches.Stdout, "\n") {
			fields := strings.Fields(strings.TrimSpace(line))
			if len(fields) != 2 || !strings.HasPrefix(fields[0], "refs/heads/") {
				continue
			}
			snapshot.BranchTips[strings.TrimPrefix(fields[0], "refs/heads/")] = fields[1]
		}
	}
	return snapshot, errors.Join(errs...)
}

type catFileBatchEntry struct {
	Object  string
	Type    string
	Content string
	Missing bool
}

func parseCatFileBatchOutput(output string) ([]catFileBatchEntry, error) {
	reader := bufio.NewReader(strings.NewReader(output))
	var entries []catFileBatchEntry
	for {
		header, err := reader.ReadString('\n')
		if err != nil {
			if err == io.EOF && header == "" {
				return entries, nil
			}
			return nil, fmt.Errorf("git cat-file --batch header: %w", err)
		}
		header = strings.TrimSuffix(header, "\n")
		header = strings.TrimSuffix(header, "\r")
		fields := strings.Fields(header)
		if len(fields) == 2 && fields[1] == "missing" {
			entries = append(entries, catFileBatchEntry{Object: fields[0], Missing: true})
			continue
		}
		if len(fields) != 3 {
			return nil, fmt.Errorf("git cat-file --batch header is malformed: %q", header)
		}
		size, err := strconv.ParseInt(fields[2], 10, 64)
		if err != nil || size < 0 {
			return nil, fmt.Errorf("git cat-file --batch size is malformed: %q", fields[2])
		}
		content := make([]byte, size)
		if _, err := io.ReadFull(reader, content); err != nil {
			return nil, fmt.Errorf("git cat-file --batch content: %w", err)
		}
		separator, err := reader.ReadByte()
		if err != nil {
			return nil, fmt.Errorf("git cat-file --batch separator: %w", err)
		}
		if separator != '\n' {
			return nil, fmt.Errorf("git cat-file --batch separator is malformed: %q", separator)
		}
		entries = append(entries, catFileBatchEntry{
			Object:  fields[0],
			Type:    fields[1],
			Content: string(content),
		})
	}
}

func readObjectsBatch(repo string, objects []string) ([]catFileBatchEntry, error) {
	if len(objects) == 0 {
		return []catFileBatchEntry{}, nil
	}
	result, err := GitInput(repo, []string{"cat-file", "--batch"}, []int{0}, strings.Join(objects, "\n")+"\n")
	if err != nil {
		return nil, err
	}
	entries, err := parseCatFileBatchOutput(result.Stdout)
	if err != nil {
		return nil, err
	}
	if len(entries) != len(objects) {
		return nil, fmt.Errorf("git cat-file --batch returned %d entries for %d objects", len(entries), len(objects))
	}
	return entries, nil
}

// RefSHA returns the commit SHA a ref points to, and whether it exists.
func RefSHA(repo, ref string) (string, bool) {
	result, err := GitAccept(repo, []string{"rev-parse", "--verify", "--quiet", ref + "^{commit}"}, []int{0, 1})
	if err != nil || result.ExitCode != 0 {
		return "", false
	}
	return strings.TrimSpace(result.Stdout), true
}

// readRefFile reads a single file out of ref's tree. Returns ("", false) if
// the ref does not exist.
func readRefFile(repo, ref, file string) (string, bool, error) {
	if _, ok := RefSHA(repo, ref); !ok {
		return "", false, nil
	}
	result, err := Git(repo, []string{"cat-file", "blob", ref + ":" + file})
	if err != nil {
		return "", false, err
	}
	return result.Stdout, true, nil
}

// writeRefFile creates a commit whose tree holds a single file and advances
// ref to it. mustCreate enforces "ref must not exist" (create-only);
// otherwise the write is a CAS against ref's current value via update-ref's
// old-value argument — git itself provides the atomicity.
func writeRefFile(repo, ref, file, content, message string, mustCreate bool) error {
	blobResult, err := GitInput(repo, []string{"hash-object", "-w", "--stdin"}, []int{0}, content)
	if err != nil {
		return err
	}
	blob := strings.TrimSpace(blobResult.Stdout)

	treeInput := "100644 blob " + blob + "\t" + file + "\n"
	treeResult, err := GitInput(repo, []string{"mktree"}, []int{0}, treeInput)
	if err != nil {
		return err
	}
	tree := strings.TrimSpace(treeResult.Stdout)

	var parent string
	var hasParent bool
	if !mustCreate {
		parent, hasParent = RefSHA(repo, ref)
	}

	commitArgs := append(append([]string{}, GIT_IDENTITY...), "commit-tree", tree)
	if hasParent {
		commitArgs = append(commitArgs, "-p", parent)
	}
	commitArgs = append(commitArgs, "-m", message)
	commitResult, err := Git(repo, commitArgs)
	if err != nil {
		return err
	}
	commit := strings.TrimSpace(commitResult.Stdout)

	oldValue := ""
	if hasParent {
		oldValue = parent
	}
	_, err = Git(repo, []string{"update-ref", ref, commit, oldValue})
	return err
}

// refNumbers lists the numeric segments directly under prefix (e.g.
// refs/constellation/changes/<n>/...), sorted ascending.
func refNumbers(repo, prefix string) ([]int, error) {
	result, err := Git(repo, []string{"for-each-ref", "--format=%(refname)", prefix})
	if err != nil {
		return nil, err
	}
	seen := map[int]bool{}
	for _, line := range strings.Split(result.Stdout, "\n") {
		name := strings.TrimSpace(line)
		if !strings.HasPrefix(name, prefix+"/") {
			continue
		}
		segment := strings.SplitN(name[len(prefix)+1:], "/", 2)[0]
		n, err := strconv.Atoi(segment)
		if err != nil || n <= 0 {
			continue
		}
		seen[n] = true
	}
	numbers := make([]int, 0, len(seen))
	for n := range seen {
		numbers = append(numbers, n)
	}
	sort.Ints(numbers)
	return numbers, nil
}

func nextRefNumber(repo, prefix string) (int, error) {
	numbers, err := refNumbers(repo, prefix)
	if err != nil {
		return 0, err
	}
	if len(numbers) == 0 {
		return 1, nil
	}
	return numbers[len(numbers)-1] + 1, nil
}
