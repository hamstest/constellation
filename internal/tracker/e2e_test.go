package tracker_test

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"constellation/internal/testutil"
)

var trackBinary string

func TestMain(m *testing.M) {
	flag.Parse()
	if testing.Short() {
		os.Exit(m.Run())
	}
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		panic(err)
	}
	trackBinary, err = testutil.BuildBinary(root, "track", "constellation/cmd/track")
	if err != nil {
		panic(err)
	}
	os.Exit(m.Run())
}

type result struct {
	exit           int
	stdout, stderr string
}

func run(t *testing.T, home string, stdin string, args ...string) result {
	t.Helper()
	if testing.Short() {
		t.Skip("short mode: process E2E")
	}
	command := exec.Command(trackBinary, append([]string{"--home", home}, args...)...)
	command.Stdin = strings.NewReader(stdin)
	var out, stderr bytes.Buffer
	command.Stdout, command.Stderr = &out, &stderr
	err := command.Run()
	r := result{stdout: strings.TrimSuffix(out.String(), "\n"), stderr: strings.TrimSuffix(stderr.String(), "\n")}
	if err == nil {
		return r
	}
	if exit, ok := err.(*exec.ExitError); ok {
		r.exit = exit.ExitCode()
		return r
	}
	t.Fatal(err)
	return r
}
func newHome(t *testing.T) string { t.Helper(); return filepath.Join(t.TempDir(), "home") }
func show(t *testing.T, home, requestID string) map[string]any {
	t.Helper()
	r := run(t, home, "", "show", requestID, "--json")
	if r.exit != 0 {
		t.Fatalf("show: %#v", r)
	}
	var value map[string]any
	if err := json.Unmarshal([]byte(r.stdout), &value); err != nil {
		t.Fatal(err)
	}
	return value
}
func git(t *testing.T, home string, args ...string) string {
	t.Helper()
	c := exec.Command("git", args...)
	c.Dir = home
	b, e := c.CombinedOutput()
	if e != nil {
		t.Fatalf("git %v: %v\n%s", args, e, b)
	}
	return strings.TrimSuffix(string(b), "\n")
}

func TestE2ELifecycleAndEdit(t *testing.T) {
	home := newHome(t)
	if r := run(t, home, "", "new", "--title", "example: quoted title", "--project", "alpha", "--level", "B", "--backlog"); r.exit != 0 || r.stdout != "T-000001" {
		t.Fatalf("new: %#v", r)
	}
	raw, e := os.ReadFile(filepath.Join(home, "requests", "T-000001.md"))
	if e != nil {
		t.Fatal(e)
	}
	if !strings.Contains(string(raw), `title: "example: quoted title"`) {
		t.Fatal("title was not JSON quoted")
	}
	if !strings.Contains(string(raw), "## 目的\n## 受入条件\n\n## 検証方法\n") {
		t.Fatalf("new request body did not use the contract template: %q", raw)
	}
	if v := show(t, home, "T-000001"); v["status"] != "draft" || v["backlog"] != true || v["level"] != "B" {
		t.Fatalf("created: %#v", v)
	}
	for _, command := range []string{"approve", "start", "accept"} {
		if r := run(t, home, "", command, "T-000001"); r.exit != 0 {
			t.Fatalf("%s: %#v", command, r)
		}
	}
	if v := show(t, home, "T-000001"); v["status"] != "done" || v["backlog"] != false {
		t.Fatalf("final: %#v", v)
	}
	body := "## Purpose\nupdated\n"
	if r := run(t, home, body, "edit", "T-000001", "--body", "-"); r.exit != 0 {
		t.Fatalf("edit: %#v", r)
	}
	if show(t, home, "T-000001")["body"] != body {
		t.Fatal("body was not updated")
	}
}

func TestE2EInvalidTransitions(t *testing.T) {
	home := newHome(t)
	run(t, home, "", "new", "--title", "bad transitions")
	if r := run(t, home, "", "start", "T-000001"); r.exit != 1 || !strings.Contains(r.stderr, "cannot start") {
		t.Fatalf("early start: %#v", r)
	}
	run(t, home, "", "approve", "T-000001")
	run(t, home, "", "start", "T-000001")
	run(t, home, "", "accept", "T-000001")
	if r := run(t, home, "", "approve", "T-000001"); r.exit != 1 || !strings.Contains(r.stderr, "cannot approve") {
		t.Fatalf("late approve: %#v", r)
	}
	if show(t, home, "T-000001")["status"] != "done" {
		t.Fatal("invalid transition changed state")
	}
}

func TestE2ELinksAreUnvalidated(t *testing.T) {
	home := newHome(t)
	run(t, home, "", "new", "--title", "links")
	for _, pair := range [][2]string{{"change", "missing:CH-9999"}, {"run", "run-does-not-exist"}, {"issue", "missing:I-9999"}, {"parent", "T-9998"}, {"depends-on", "T-9999"}} {
		if r := run(t, home, "", "link", "T-000001", "--"+pair[0], pair[1]); r.exit != 0 {
			t.Fatalf("link %s: %#v", pair[0], r)
		}
	}
	links := show(t, home, "T-000001")["links"].(map[string]any)
	if links["parent"] != "T-9998" || len(links["changes"].([]any)) != 1 || len(links["depends_on"].([]any)) != 1 {
		t.Fatalf("links: %#v", links)
	}
}

func TestE2EListFiltersAndJSON(t *testing.T) {
	home := newHome(t)
	run(t, home, "", "new", "--title", "alpha ready", "--project", "alpha", "--backlog")
	run(t, home, "", "approve", "T-000001")
	run(t, home, "", "new", "--title", "alpha backlog", "--project", "alpha", "--backlog")
	run(t, home, "", "new", "--title", "beta draft", "--project", "beta")
	checks := []struct {
		args []string
		want []string
	}{{[]string{"list", "--status", "ready", "--json"}, []string{"T-000001"}}, {[]string{"list", "--project", "alpha", "--json"}, []string{"T-000001", "T-000002"}}, {[]string{"list", "--backlog", "--json"}, []string{"T-000002"}}}
	for _, check := range checks {
		r := run(t, home, "", check.args...)
		if r.exit != 0 {
			t.Fatalf("list: %#v", r)
		}
		var items []map[string]any
		if e := json.Unmarshal([]byte(r.stdout), &items); e != nil {
			t.Fatal(e)
		}
		var got []string
		for _, item := range items {
			got = append(got, item["id"].(string))
		}
		if strings.Join(got, ",") != strings.Join(check.want, ",") {
			t.Fatalf("got %v, want %v", got, check.want)
		}
	}
}

func TestE2EKindsSugarAndIndependentNumbering(t *testing.T) {
	home := newHome(t)
	checks := []struct {
		args []string
		want string
	}{
		{[]string{"new", "--title", "request"}, "T-000001"},
		{[]string{"new", "--kind", "issue", "--title", "issue"}, "I-000001"},
		{[]string{"issue", "new", "--title", "issue sugar"}, "I-000002"},
		{[]string{"bug", "new", "--title", "bug sugar", "--origin", "legacy:B-0001"}, "B-000001"},
	}
	for _, check := range checks {
		if got := run(t, home, "", check.args...); got.exit != 0 || got.stdout != check.want {
			t.Fatalf("%v: %#v, want %s", check.args, got, check.want)
		}
	}
	for _, item := range []struct {
		id, kind, dir string
	}{
		{"T-000001", "request", "requests"},
		{"I-000001", "issue", "issues"},
		{"I-000002", "issue", "issues"},
		{"B-000001", "bug", "bugs"},
	} {
		if _, err := os.Stat(filepath.Join(home, item.dir, item.id+".md")); err != nil {
			t.Fatalf("%s placement: %v", item.id, err)
		}
		value := show(t, home, item.id)
		if value["kind"] != item.kind {
			t.Fatalf("%s kind = %v, want %s", item.id, value["kind"], item.kind)
		}
	}
	if got := run(t, home, "", "cancel", "B-000001"); got.exit != 0 {
		t.Fatalf("cancel bug: %#v", got)
	}
	if got := show(t, home, "B-1")["origin"]; got != "legacy:B-0001" {
		t.Fatalf("origin = %v", got)
	}
	list := run(t, home, "", "list", "--kind", "issue", "--json")
	var items []map[string]any
	if err := json.Unmarshal([]byte(list.stdout), &items); err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 || items[0]["id"] != "I-000001" || items[1]["id"] != "I-000002" {
		t.Fatalf("issue filter: %#v", items)
	}
}

func TestE2ELegacyWidthAndMissingKindAreTolerated(t *testing.T) {
	home := newHome(t)
	run(t, home, "", "new", "--title", "initialize")
	legacyRequest := `---
id: T-0042
title: "legacy request"
status: draft
backlog: false
project: demo
level: A
knowledge: []
links:
  changes: []
  runs: []
  issues: []
  depends_on: []
---
## 目的
`
	if err := os.WriteFile(filepath.Join(home, "requests", "T-0042.md"), []byte(legacyRequest), 0o644); err != nil {
		t.Fatal(err)
	}
	legacyIssue := `---
id: I-0049
kind: issue
title: "legacy issue"
status: draft
backlog: true
project: demo
level: A
knowledge: []
links:
  changes: []
  runs: []
  issues: []
  depends_on: []
origin: constellation:I-0049
---
## 目的
`
	if err := os.WriteFile(filepath.Join(home, "issues", "I-0049.md"), []byte(legacyIssue), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := show(t, home, "T-42"); got["id"] != "T-0042" || got["kind"] != "request" {
		t.Fatalf("legacy request: %#v", got)
	}
	if got := run(t, home, "", "approve", "T-42"); got.exit != 0 {
		t.Fatalf("legacy request transition: %#v", got)
	}
	created := run(t, home, "", "issue", "new", "--title", "after legacy")
	if created.exit != 0 || created.stdout != "I-000050" {
		t.Fatalf("width-spanning max+1: %#v", created)
	}
	if got := show(t, home, "I-49"); got["id"] != "I-0049" || got["origin"] != "constellation:I-0049" {
		t.Fatalf("legacy issue: %#v", got)
	}
}

func TestE2EKnowledgeCRUDAndJSON(t *testing.T) {
	home := newHome(t)
	if r := run(t, home, "", "new", "--title", "knowledge", "--knowledge", "first,second"); r.exit != 0 {
		t.Fatalf("new: %#v", r)
	}
	assertKnowledge := func(want string) {
		t.Helper()
		value := show(t, home, "T-000001")
		items := value["knowledge"].([]any)
		got := make([]string, 0, len(items))
		for _, item := range items {
			got = append(got, item.(string))
		}
		if strings.Join(got, ",") != want {
			t.Fatalf("knowledge=%v, want %s", got, want)
		}
	}
	assertKnowledge("first,second")
	if r := run(t, home, "", "knowledge", "T-000001", "--add", "third"); r.exit != 0 {
		t.Fatalf("add: %#v", r)
	}
	assertKnowledge("first,second,third")
	if r := run(t, home, "", "knowledge", "T-000001", "--remove", "second"); r.exit != 0 {
		t.Fatalf("remove: %#v", r)
	}
	assertKnowledge("first,third")
	if r := run(t, home, "", "knowledge", "T-000001", "--remove", "missing"); r.exit != 0 {
		t.Fatalf("missing remove should be a no-op: %#v", r)
	}
	assertKnowledge("first,third")

	list := run(t, home, "", "list", "--json")
	if list.exit != 0 || !strings.Contains(list.stdout, `"knowledge": [`) {
		t.Fatalf("list JSON does not include knowledge: %#v", list)
	}
}

func TestE2EGitHistoryIdentityAndOrder(t *testing.T) {
	home := newHome(t)
	run(t, home, "", "new", "--title", "history")
	for _, command := range []string{"approve", "start", "accept"} {
		run(t, home, "", command, "T-000001")
	}
	if got := git(t, home, "log", "--reverse", "--format=%s", "--", "requests/T-000001.md"); got != "T-000001: new\nT-000001: approve\nT-000001: start\nT-000001: accept" {
		t.Fatalf("subjects: %q", got)
	}
	if got := git(t, home, "log", "-1", "--format=%an <%ae>", "--", "requests/T-000001.md"); got != "tracker <tracker@constellation.local>" {
		t.Fatalf("identity: %q", got)
	}
}

func TestE2ETolerantFrontmatterAndDirtyFiles(t *testing.T) {
	home := newHome(t)
	run(t, home, "", "new", "--title", "tolerant")
	request := filepath.Join(home, "requests", "T-000001.md")
	raw, e := os.ReadFile(request)
	if e != nil {
		t.Fatal(e)
	}
	changed := strings.Replace(string(raw), "\n---\n## 目的", "\nowner: robot\ncustom:\n  nested: true\n---\n## 目的", 1)
	if e := os.WriteFile(request, []byte(changed), 0644); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(filepath.Join(home, "unrelated.txt"), []byte("dirty\n"), 0644); e != nil {
		t.Fatal(e)
	}
	if r := run(t, home, "", "approve", "T-000001"); r.exit != 0 {
		t.Fatalf("approve: %#v", r)
	}
	updated, e := os.ReadFile(request)
	if e != nil {
		t.Fatal(e)
	}
	if !strings.Contains(string(updated), "owner: robot\ncustom:\n  nested: true\n---\n") {
		t.Fatal("unknown frontmatter was not preserved")
	}
	if got := git(t, home, "show", "--format=", "--name-only", "HEAD"); got != "requests/T-000001.md" {
		t.Fatalf("committed: %q", got)
	}
	if !strings.Contains(git(t, home, "status", "--short"), "?? unrelated.txt") {
		t.Fatal("unrelated dirty file was included")
	}
}
