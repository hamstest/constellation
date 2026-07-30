package runner

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

// ReviewFinding is one actionable finding emitted by a review worker.
type ReviewFinding struct {
	Title  string `json:"title"`
	Detail string `json:"detail,omitempty"`
}

// ReviewResult is the review-specific projection of the existing structured
// result contract.
type ReviewResult struct {
	Verdict  string          `json:"verdict"`
	Summary  string          `json:"summary"`
	Findings []ReviewFinding `json:"findings"`
}

// ReadReviewResult interprets result.json (or the last ```json result fence)
// using runner's structured-output reader. Sections are a tolerant fallback
// for profiles that explicitly expose review fields there.
func ReadReviewResult(home, runID string) (ReviewResult, error) {
	shown, err := ShowRun(home, runID)
	if err != nil {
		return ReviewResult{}, err
	}
	var raw []byte
	path := filepath.Join(shown.Manifest.Workspace, ".constellation", "result.json")
	if data, readErr := os.ReadFile(path); readErr == nil {
		raw = data
	} else {
		output, tailErr := TailRun(home, runID, TailStreamOut, 1000000)
		if tailErr != nil {
			return ReviewResult{}, tailErr
		}
		if data, ok := lastResultFence(output); ok {
			raw = data
		}
	}
	if len(raw) > 0 {
		return decodeReviewResult(raw)
	}
	if shown.Sections != nil {
		verdict, _ := shown.Sections.Sections.Get("レビュー判定")
		summary, _ := shown.Sections.Sections.Get("要約")
		findings, _ := shown.Sections.Sections.Get("レビュー所見")
		if strings.TrimSpace(findings) == "" {
			findings, _ = shown.Sections.Sections.Get("発見した問題")
		}
		result := ReviewResult{Verdict: strings.TrimSpace(verdict), Summary: strings.TrimSpace(summary)}
		if strings.TrimSpace(findings) != "" && strings.TrimSpace(findings) != "なし" {
			result.Findings = []ReviewFinding{{Title: strings.TrimSpace(findings)}}
		}
		if err := validateReviewResult(result); err != nil {
			return ReviewResult{}, err
		}
		return result, nil
	}
	return ReviewResult{}, newError("review", "review result がありません: %s", runID)
}

func decodeReviewResult(raw []byte) (ReviewResult, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return ReviewResult{}, newError("review", "review result.json を解釈できません: %v", err)
	}
	base, diagnostics := decodeStructuredResult(raw)
	if len(diagnostics) > 0 {
		return ReviewResult{}, newError("review", "review result.json が不正です: %s", strings.Join(diagnostics, "; "))
	}
	var verdict string
	if value, ok := fields["verdict"]; !ok || json.Unmarshal(value, &verdict) != nil {
		return ReviewResult{}, newError("review", "review result.json に verdict が必要です")
	}
	result := ReviewResult{Verdict: verdict, Summary: base.Summary}
	for _, finding := range base.Findings {
		result.Findings = append(result.Findings, ReviewFinding{Title: finding.Title, Detail: finding.Detail})
	}
	if err := validateReviewResult(result); err != nil {
		return ReviewResult{}, err
	}
	return result, nil
}

func validateReviewResult(result ReviewResult) error {
	if result.Verdict != "pass" && result.Verdict != "needs_fix" {
		return newError("review", "review verdict は pass / needs_fix のいずれかです: %s", result.Verdict)
	}
	if strings.TrimSpace(result.Summary) == "" {
		return newError("review", "review summary が空です")
	}
	if result.Verdict == "needs_fix" && len(result.Findings) == 0 {
		return newError("review", "needs_fix には findings が必要です")
	}
	return nil
}
