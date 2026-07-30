package tracker

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func writeRequestDocument(t *testing.T, home string, request Request) {
	t.Helper()
	raw, err := SerializeRequest(request)
	if err != nil {
		t.Fatal(err)
	}
	target := path(home, request.Kind, request.ID)
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestListRequestsMatchesIndividualLoads(t *testing.T) {
	home := t.TempDir()
	baseLinks := Links{Changes: []string{}, Runs: []string{}, Issues: []string{}, DependsOn: []string{}}
	for _, request := range []Request{
		{ID: "T-0001", Kind: KindRequest, Title: "legacy width", Status: "draft", Project: "demo", Level: "A", Knowledge: []string{}, Links: baseLinks, Body: "first\n"},
		{ID: "T-000002", Kind: KindRequest, Title: "current width", Status: "ready", Project: "demo", Level: "B", Knowledge: []string{}, Links: baseLinks, Body: "second\n"},
		{ID: "I-000003", Kind: KindIssue, Title: "issue", Status: "done", Project: "demo", Level: "C", Knowledge: []string{}, Links: baseLinks, Body: "third\n"},
	} {
		writeRequestDocument(t, home, request)
	}

	listed, err := ListRequests(home, ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	loaded := make([]Request, 0, len(listed))
	for _, request := range listed {
		item, err := LoadRequest(home, request.ID)
		if err != nil {
			t.Fatal(err)
		}
		loaded = append(loaded, item)
	}
	if !reflect.DeepEqual(listed, loaded) {
		t.Fatalf("batched list differs from individual loads:\nlist: %#v\nload: %#v", listed, loaded)
	}
}

func TestReadOnlyOperationsDoNotPrepareMissingHome(t *testing.T) {
	home := filepath.Join(t.TempDir(), "missing")
	listed, err := ListRequests(home, ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(listed) != 0 {
		t.Fatalf("missing home returned requests: %#v", listed)
	}
	if _, err := os.Stat(home); !os.IsNotExist(err) {
		t.Fatalf("read-only list created tracker home: %v", err)
	}
	if _, err := LoadRequest(home, "T-000001"); err == nil {
		t.Fatal("missing request unexpectedly loaded")
	}
	if _, err := os.Stat(home); !os.IsNotExist(err) {
		t.Fatalf("read-only load created tracker home: %v", err)
	}
}
