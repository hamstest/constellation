package forge

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func batchRecord(object, objectType, content string) string {
	return fmt.Sprintf("%s %s %d\n%s\n", object, objectType, len([]byte(content)), content)
}

func TestParseCatFileBatchOutputMultipleEntries(t *testing.T) {
	firstSHA := strings.Repeat("a", 40)
	secondSHA := strings.Repeat("b", 40)
	output := batchRecord(firstSHA, "blob", "first") +
		batchRecord(secondSHA, "blob", "second\nline")

	got, err := parseCatFileBatchOutput(output)
	if err != nil {
		t.Fatal(err)
	}
	want := []catFileBatchEntry{
		{Object: firstSHA, Type: "blob", Content: "first"},
		{Object: secondSHA, Type: "blob", Content: "second\nline"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("unexpected entries:\ngot:  %#v\nwant: %#v", got, want)
	}
}

func TestParseCatFileBatchOutputMissingObject(t *testing.T) {
	got, err := parseCatFileBatchOutput("refs/missing:meta.json missing\n")
	if err != nil {
		t.Fatal(err)
	}
	want := []catFileBatchEntry{{Object: "refs/missing:meta.json", Missing: true}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("unexpected entries:\ngot:  %#v\nwant: %#v", got, want)
	}
}

func TestParseCatFileBatchOutputJapaneseContent(t *testing.T) {
	sha := strings.Repeat("c", 40)
	content := "日本語の本文です。\n二行目"

	got, err := parseCatFileBatchOutput(batchRecord(sha, "blob", content))
	if err != nil {
		t.Fatal(err)
	}
	want := []catFileBatchEntry{{Object: sha, Type: "blob", Content: content}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("unexpected entries:\ngot:  %#v\nwant: %#v", got, want)
	}
}
