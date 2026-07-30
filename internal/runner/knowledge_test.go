package runner

import (
	"reflect"
	"strings"
	"testing"
)

func TestComposeKnowledgeArgs(t *testing.T) {
	got := composeKnowledgeArgs(
		[]string{"--store", "store"},
		"demo",
		"contract.md",
		[]string{"request-a", "request-b"},
		[]string{"base-a"},
	)
	want := []string{
		"--store", "store",
		"--project", "demo",
		"--query-file", "contract.md",
		"--designate", "request-a,request-b",
		"--base", "base-a",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("composeKnowledgeArgs=%v, want %v", got, want)
	}
}

func TestComposeKnowledgeArgsDoesNotDuplicateProfileOptions(t *testing.T) {
	base := []string{
		"--project=profile",
		"--query", "profile-query",
		"--designate", "profile-request",
		"--base=profile-base",
	}
	got := composeKnowledgeArgs(base, "demo", "contract.md", []string{"request"}, []string{"base"})
	if !reflect.DeepEqual(got, base) {
		t.Fatalf("profile options should win without duplication: got=%v want=%v", got, base)
	}
}

func TestParseKnowledgePreservesSourceAndScore(t *testing.T) {
	result := parseKnowledge(`{
		"store_commit":"abc",
		"entries":[{"name":"found","source":"search","score":1.25}]
	}`, []string{"--query-file", "contract.md"})
	record := result.Knowledge
	if result.Warning != "" || record == nil {
		t.Fatalf("有効な JSON が拒否されました: %+v", result)
	}
	if len(record.Entries) != 1 ||
		record.Entries[0]["source"] != "search" ||
		record.Entries[0]["score"] != 1.25 {
		t.Fatalf("source/score were not preserved: %+v", record)
	}
}

func TestParseKnowledgeRejectsNonJSONWithoutInjection(t *testing.T) {
	result := parseKnowledge("以前は本文として注入された非 JSON 出力", []string{"--query", "test"})
	if result.Knowledge != nil || !strings.Contains(result.Warning, "JSON 以外") {
		t.Fatalf("非 JSON 出力が警告付き注入なしになっていません: %+v", result)
	}
}

func TestParseKnowledgeRejectsEmptyOutputWithoutInjection(t *testing.T) {
	for _, stdout := range []string{"", " ", "\t\n  \r\n"} {
		result := parseKnowledge(stdout, []string{"--query", "test"})
		if result.Knowledge != nil || result.Warning == "" {
			t.Errorf("空出力が警告付きで無注入になっていません: stdout=%q result=%+v", stdout, result)
		}
	}
}
