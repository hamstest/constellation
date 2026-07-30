package store

import (
	"reflect"
	"testing"
)

func TestScorerDeterministicIDFAndFieldWeights(t *testing.T) {
	entries := []Entry{
		{Name: "needle", Description: "common rare"},
		{Name: "body-only", Description: "common", Body: "needle"},
		{Name: "third", Description: "common"},
	}
	ranker := newScorer(entries)
	firstScore, firstTerms := ranker.score(entries[0], "common rare", true)
	secondScore, secondTerms := ranker.score(entries[0], "common rare", true)
	if firstScore != secondScore || !reflect.DeepEqual(firstTerms, secondTerms) {
		t.Fatalf("same input was not deterministic: (%v, %v) / (%v, %v)",
			firstScore, firstTerms, secondScore, secondTerms)
	}
	contribution := map[string]float64{}
	for _, term := range firstTerms {
		contribution[term.Term] = term.Score
	}
	if contribution["rare"] <= contribution["common"] {
		t.Fatalf("rare term should have larger IDF: terms=%v", firstTerms)
	}

	nameScore, _ := ranker.score(entries[0], "needle", false)
	bodyScore, _ := ranker.score(entries[1], "needle", false)
	if nameScore <= bodyScore {
		t.Fatalf("name+tags match should outweigh body match: name=%v body=%v", nameScore, bodyScore)
	}
}

func TestParseEntryCRLFAndTags(t *testing.T) {
	raw := "---\r\n" +
		"name: skill-a\r\n" +
		"kind: skill\r\n" +
		"scope: global\r\n" +
		"tags: [a, b]\r\n" +
		"description: A: B\r\n" +
		"---\r\n\r\n  body  \r\n"
	entry, err := parseEntry(raw, `C:\store\entries\skill-a`, entryRelativePath("skill-a"))
	if err != nil {
		t.Fatal(err)
	}
	if entry.Name != "skill-a" || entry.Description != "A: B" || entry.Body != "body" {
		t.Fatalf("parsed entry=%+v", entry)
	}
	if !reflect.DeepEqual(entry.Tags, []string{"a", "b"}) {
		t.Fatalf("tags=%v", entry.Tags)
	}
}

func TestCompareNamesUsesTypeScriptUTF16Order(t *testing.T) {
	// JavaScript compares these names as UTF-16 code units: the surrogate for
	// U+10000 sorts before U+E000. UTF-8 byte order would produce the reverse.
	if got := compareNames("\U00010000", "\uE000"); got >= 0 {
		t.Fatalf("compareNames(U+10000, U+E000)=%d, want < 0", got)
	}
}
