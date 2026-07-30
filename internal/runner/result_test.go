package runner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCollectResultPriorityAndMapping(t *testing.T) {
	workspace := t.TempDir()
	if err := os.MkdirAll(filepath.Join(workspace, ".constellation"), 0o755); err != nil {
		t.Fatal(err)
	}
	fileJSON := `{
	  "summary":"file summary",
	  "judgments":"because",
	  "acceptance":"met",
	  "next_attention":"next",
	  "findings":["plain",{"title":"finding","detail":"detail"}],
	  "bugs":[{"title":"bug","detail":"fix"}],
	  "blocked":{"reason":"need choice","options":[{"label":"first","recommended":true}]},
	  "future_field":{"kept":true}
	}`
	if err := os.WriteFile(filepath.Join(workspace, ".constellation", "result.json"), []byte(fileJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	output := "```json result\n{\"summary\":\"fenced\"}\n```\n\n## 要約\nmarkdown"
	got := collectResult(workspace, output, defaultOutputContract)
	if got.Source != ResultSourceFile || got.StructuredInvalid {
		t.Fatalf("source=%s invalid=%v", got.Source, got.StructuredInvalid)
	}
	if summary, _ := got.Record.Sections.Get("要約"); summary != "file summary" {
		t.Fatalf("要約=%q", summary)
	}
	if findings, _ := got.Record.Sections.Get("発見した問題"); findings != "- plain\n- finding\n  detail" {
		t.Fatalf("findings=%q", findings)
	}
	if blocked, _ := got.Record.Sections.Get("詰まり"); !strings.Contains(blocked, "- first (推奨)") {
		t.Fatalf("詰まり=%q", blocked)
	}
}

func TestCollectResultFencedAndMarkdown(t *testing.T) {
	workspace := t.TempDir()
	fenced := collectResult(workspace, "before\n```json result\n{\"summary\":\"fenced\"}\n```\n", defaultOutputContract)
	if fenced.Source != ResultSourceFenced {
		t.Fatalf("source=%s", fenced.Source)
	}
	if summary, _ := fenced.Record.Sections.Get("要約"); summary != "fenced" {
		t.Fatalf("要約=%q", summary)
	}

	markdown := collectResult(workspace, "## 要約\nmarkdown\n", defaultOutputContract)
	if markdown.Source != ResultSourceMarkdown {
		t.Fatalf("source=%s", markdown.Source)
	}
	if summary, _ := markdown.Record.Sections.Get("要約"); summary != "markdown" {
		t.Fatalf("要約=%q", summary)
	}
}

func TestCollectResultInvalidFallback(t *testing.T) {
	workspace := t.TempDir()
	withMarkdown := collectResult(workspace,
		"```json result\n{\"summary\":7}\n```\n\n## 要約\nmarkdown\n", defaultOutputContract)
	if !withMarkdown.StructuredInvalid || withMarkdown.Source != ResultSourceMarkdown {
		t.Fatalf("fallback=%+v", withMarkdown)
	}
	if len(withMarkdown.Record.Diagnostics) == 0 ||
		!strings.Contains(withMarkdown.Record.Diagnostics[0], "$.summary") {
		t.Fatalf("diagnostics=%v", withMarkdown.Record.Diagnostics)
	}

	withoutMarkdown := collectResult(workspace, "```json result\n{\"findings\":{}}\n```\n", defaultOutputContract)
	if !withoutMarkdown.StructuredInvalid || withoutMarkdown.Source != ResultSourceNone {
		t.Fatalf("invalid=%+v", withoutMarkdown)
	}
	if len(withoutMarkdown.Record.Sections.Names()) != 0 {
		t.Fatalf("sections=%v", withoutMarkdown.Record.Sections.Names())
	}
}

func TestDecodeStructuredResultReportsJSONPaths(t *testing.T) {
	_, diagnostics := decodeStructuredResult([]byte(`{
	  "summary":"",
	  "findings":[3],
	  "bugs":"bad",
	  "blocked":{"options":[{"recommended":"yes"}]}
	}`))
	joined := strings.Join(diagnostics, "\n")
	for _, path := range []string{"$.summary", "$.findings[0]", "$.bugs", "$.blocked.options[0].label", "$.blocked.options[0].recommended"} {
		if !strings.Contains(joined, path) {
			t.Fatalf("%s が診断にありません:\n%s", path, joined)
		}
	}
}

func TestDecodeReviewResult(t *testing.T) {
	pass, err := decodeReviewResult([]byte(`{
	  "verdict":"pass","summary":"looks good","findings":[]
	}`))
	if err != nil || pass.Verdict != "pass" || pass.Summary != "looks good" {
		t.Fatalf("pass review: %+v / %v", pass, err)
	}
	fix, err := decodeReviewResult([]byte(`{
	  "verdict":"needs_fix","summary":"one issue",
	  "findings":[{"title":"race","detail":"guard the map"}]
	}`))
	if err != nil || len(fix.Findings) != 1 || fix.Findings[0].Detail != "guard the map" {
		t.Fatalf("needs_fix review: %+v / %v", fix, err)
	}
	if _, err := decodeReviewResult([]byte(`{
	  "verdict":"needs_fix","summary":"missing findings","findings":[]
	}`)); err == nil {
		t.Fatal("needs_fix without findings must fail")
	}
}
