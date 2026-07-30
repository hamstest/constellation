package constellation

// C6.2 実行ビューの API(design-c62 §Phase A-1 / §Phase B)。
// 読みは internal/runner の読み取り関数(ListRuns / ShowRun / TailRun)への変換のみ。
// 書き(cancel / resume)はプロセス境界が要る操作なので、既存動詞と同じく runner バイナリへ中継する。

import (
	"net/http"
	"path/filepath"
	"strconv"
	"strings"

	"constellation/internal/runner"
)

// runsResult は `GET /api/runs`(一覧)。
type runsResult struct {
	Runs []Run `json:"runs"`
}

// runTailResult は `GET /api/run/tail`。
type runTailResult struct {
	RunID  string `json:"run_id"`
	Stream string `json:"stream"`
	Lines  int    `json:"lines"`
	Text   string `json:"text"`
}

func (s *server) handleRuns(w http.ResponseWriter, r *http.Request) {
	summaries, err := runner.ListRuns(s.config().RunnerHome)
	if err != nil {
		respondValue(w, nil, domainError(err))
		return
	}
	runs := make([]Run, 0, len(summaries))
	for _, summary := range summaries {
		runs = append(runs, Run(summary))
	}
	respondValue(w, runsResult{Runs: runs}, nil)
}

// handleRun は 1 run の詳細(manifest / status(blocked・resumes を含む)/ sections)。
func (s *server) handleRun(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	if id == "" {
		badRequest(w, newError("serve", "id が必要です"))
		return
	}
	detail, err := runner.ShowRun(s.config().RunnerHome, id)
	respondValue(w, detail, domainError(err))
}

// handleRunTail は捕捉ログの末尾 N 行(`runner tail` と同一内容)。
// 詳細表示中のクライアントだけが数秒おきに叩く(SSE には載せない)。
func (s *server) handleRunTail(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	id := strings.TrimSpace(query.Get("id"))
	if id == "" {
		badRequest(w, newError("serve", "id が必要です"))
		return
	}
	stream := strings.TrimSpace(query.Get("stream"))
	if stream == "" {
		stream = runner.TailStreamOut
	}
	if stream != runner.TailStreamOut && stream != runner.TailStreamErr {
		unprocessable(w, newError("serve", "stream は out / err です: %s", stream))
		return
	}
	lines := 200
	if raw := strings.TrimSpace(query.Get("lines")); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil || value < 1 {
			unprocessable(w, newError("serve", "lines は 1 以上の整数です: %s", raw))
			return
		}
		lines = value
	}
	text, err := runner.TailRun(s.config().RunnerHome, id, stream, lines)
	if err != nil {
		respondValue(w, nil, domainError(err))
		return
	}
	respondValue(w, runTailResult{RunID: id, Stream: stream, Lines: lines, Text: text}, nil)
}

func (s *server) handleRunCancel(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID string `json:"id"`
	}
	if err := decodeBody(r, &body); err != nil {
		badRequest(w, err)
		return
	}
	s.write.Lock()
	defer s.write.Unlock()
	// cancel は既存の `cst cancel` 動詞そのもの(参照の形で runner へ振り分けられる)。
	state := s.state()
	output, err := Cancel(state, strings.TrimSpace(body.ID))
	s.refreshAfterMutation(state, err, syncRunnerState)
	respondAction(w, output, err)
}

func (s *server) handleRunResume(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID    string `json:"id"`
		Input string `json:"input"`
	}
	if err := decodeBody(r, &body); err != nil {
		badRequest(w, err)
		return
	}
	if strings.TrimSpace(body.ID) == "" {
		badRequest(w, newError("serve", "id が必要です"))
		return
	}
	// 空の追送は HTTP 層の入力の誤り(動詞の失敗ではない)なので 400。
	if strings.TrimSpace(body.Input) == "" {
		badRequest(w, newError("serve", "追送の本文が空です"))
		return
	}
	s.write.Lock()
	defer s.write.Unlock()
	state := s.state()
	output, err := ResumeRun(state, strings.TrimSpace(body.ID), body.Input)
	s.refreshAfterMutation(state, err, syncRunnerState)
	respondAction(w, output, err)
}

func (s *server) handleRunRerun(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID      string `json:"id"`
		Profile string `json:"profile"`
	}
	if err := decodeBody(r, &body); err != nil {
		badRequest(w, err)
		return
	}
	if strings.TrimSpace(body.ID) == "" {
		badRequest(w, newError("serve", "id が必要です"))
		return
	}
	s.write.Lock()
	defer s.write.Unlock()
	state := s.state()
	result, err := Rerun(state, strings.TrimSpace(body.ID), strings.TrimSpace(body.Profile))
	s.refreshAfterMutation(state, err, syncTrackerAndRunnerState)
	respondValue(w, result, err)
}

// ResumeRun は自由文の追送で run を再開する(`runner resume <id> --input <file>` への中継)。
// 追送本文の置き場は blocked 解消(Resolve)と同じ `<home>/state/resume/<run-id>.md`。
func ResumeRun(state *State, runID, input string) (string, error) {
	if err := guardWorker("resume"); err != nil {
		return "", err
	}
	runID = strings.TrimSpace(runID)
	if runID == "" {
		return "", newError("resume", "run-id が必要です")
	}
	if strings.TrimSpace(input) == "" {
		return "", newError("resume", "追送の本文が空です")
	}
	if _, ok := state.run(runID); !ok {
		return "", newError("resume", "run がありません: %s", runID)
	}
	path := filepath.Join(state.cfg.StateDir(), "resume", runID+".md")
	if err := writeFileAll(path, strings.ReplaceAll(input, "\r\n", "\n")); err != nil {
		return "", err
	}
	c, ok := state.tools.runner("resume", runID, "--input", path)
	if err := requireTool(c, ok, "runner"); err != nil {
		return "", err
	}
	return relay(c)
}
