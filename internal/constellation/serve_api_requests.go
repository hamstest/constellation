package constellation

// C6.2 依頼ビューの API(design-c62 §Phase A-3 / §Phase B)。
// 読みは結合状態(loadState)から、書きは tracker の既存関数への 1:1 変換。

import (
	"net/http"
	"strings"

	"constellation/internal/tracker"
)

// requestStatuses / requestLevels は依頼の語彙(選択肢の正本はサーバ側のここ 1 箇所)。
var (
	requestStatuses = []string{"draft", "ready", "in_progress", "done", "cancelled"}
	requestLevels   = []string{"S", "A", "B", "C"}
	requestKinds    = []string{"request", "issue", "bug"}
)

// requestContractTemplate は起票フォームに事前表示する契約の雛形。
const requestContractTemplate = `## 目的

## 受入条件
-

## 検証方法
-
`

// requestsResult は `GET /api/requests`(backlog・done を含む全量)。
type requestsResult struct {
	Requests []Request `json:"requests"`
	// Stages は依頼 ID → 人間向けステージ(C6.3。Request 自体は tracker の写しのまま保つ)。
	Stages   map[string]StageInfo `json:"stages"`
	Statuses []string             `json:"statuses"`
	Kinds    []string             `json:"kinds"`
	Levels   []string             `json:"levels"`
	Projects []string             `json:"projects"`
	Warnings []string             `json:"warnings"`
}

// requestResult は `GET /api/request`(frontmatter + 契約本文 + 結合先 + ステージ)。
type requestResult struct {
	Request       Request   `json:"request"`
	Stage         StageInfo `json:"stage"`
	Changes       []Change  `json:"changes"`
	Runs          []Run     `json:"runs"`
	NextAttention string    `json:"next_attention,omitempty"`
	// Actions はこの依頼にいま出せる操作(UI にそのまま表示する内部動詞名)。
	Actions  []string `json:"actions"`
	Dangling []string `json:"dangling"`
	Missing  []string `json:"missing"`
	Repo     string   `json:"repo,omitempty"`
	Profile  string   `json:"profile,omitempty"`
	Warnings []string `json:"warnings"`
}

// requestActions は依頼の status から「いま出してよい操作」を決める(判断はサーバ側)。
func requestActions(request Request) []string {
	switch request.Status {
	case "draft":
		return []string{"approve", "cancel"}
	case "ready", "in_progress":
		return []string{"accept", "cancel"}
	default:
		return []string{}
	}
}

// requestTemplateResult は `GET /api/request/template`(雛形と選択肢の語彙)。
type requestTemplateResult struct {
	Body     string   `json:"body"`
	Kinds    []string `json:"kinds"`
	Levels   []string `json:"levels"`
	Projects []string `json:"projects"`
}

func warningsOf(state *State) []string {
	if state.tools.warnings == nil {
		return []string{}
	}
	return state.tools.warnings
}

func (s *server) handleRequests(w http.ResponseWriter, r *http.Request) {
	state := s.state()
	if err := state.readError(); err != nil {
		respondValue(w, nil, err)
		return
	}
	query := r.URL.Query()
	status := strings.TrimSpace(query.Get("status"))
	project := strings.TrimSpace(query.Get("project"))
	kind := strings.TrimSpace(query.Get("kind"))
	if status != "" && !containsString(requestStatuses, status) {
		unprocessable(w, newError("serve", "status は %s のいずれかです: %s", strings.Join(requestStatuses, " / "), status))
		return
	}
	if kind != "" && !containsString(requestKinds, kind) {
		unprocessable(w, newError("serve", "kind は %s のいずれかです: %s", strings.Join(requestKinds, " / "), kind))
		return
	}
	result := requestsResult{
		Requests: []Request{}, Stages: map[string]StageInfo{},
		Statuses: requestStatuses, Kinds: requestKinds, Levels: requestLevels,
		Projects: state.cfg.RepoLabels(), Warnings: warningsOf(state),
	}
	// ステージは結合状態からの導出なので join() から引く(記録タブの絞り込みにも使う)。
	stages := map[string]StageInfo{}
	for _, row := range state.join() {
		stages[row.Request.ID] = state.stageOf(row)
	}
	for _, request := range state.Requests {
		if status != "" && request.Status != status {
			continue
		}
		if project != "" && request.Project != project {
			continue
		}
		if kind != "" && request.Kind != kind {
			continue
		}
		result.Requests = append(result.Requests, request)
		if stage, ok := stages[request.ID]; ok {
			result.Stages[request.ID] = stage
		}
	}
	result.Warnings = warningsOf(state)
	respondValue(w, result, nil)
}

func (s *server) handleRequest(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	if id == "" {
		badRequest(w, newError("serve", "id が必要です"))
		return
	}
	state := s.state()
	if err := state.readError(); err != nil {
		respondValue(w, nil, err)
		return
	}
	for _, row := range state.join() {
		if row.Request.ID != id {
			continue
		}
		result := requestResult{
			Request: row.Request, Stage: state.stageOf(row),
			Changes: row.Changes, Runs: row.Runs, Actions: requestActions(row.Request),
			Dangling: row.Dangling, Missing: row.Missing,
			Repo: row.RepoLabel, Profile: row.Profile, Warnings: warningsOf(state),
			NextAttention: state.nextAttention(row.Runs),
		}
		if result.Changes == nil {
			result.Changes = []Change{}
		}
		if result.Runs == nil {
			result.Runs = []Run{}
		}
		if result.Dangling == nil {
			result.Dangling = []string{}
		}
		if result.Missing == nil {
			result.Missing = []string{}
		}
		respondValue(w, result, nil)
		return
	}
	respondValue(w, nil, newError("request", "依頼がありません: %s", id))
}

func (s *server) handleRequestTemplate(w http.ResponseWriter, r *http.Request) {
	respondValue(w, requestTemplateResult{
		Body: requestContractTemplate, Kinds: requestKinds, Levels: requestLevels, Projects: s.config().RepoLabels(),
	}, nil)
}

func (s *server) handleRequestNew(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Title     string   `json:"title"`
		Kind      string   `json:"kind"`
		Project   string   `json:"project"`
		Level     string   `json:"level"`
		Body      string   `json:"body"`
		Backlog   bool     `json:"backlog"`
		Knowledge []string `json:"knowledge"`
	}
	if err := decodeBody(r, &body); err != nil {
		badRequest(w, err)
		return
	}
	if strings.TrimSpace(body.Title) == "" {
		badRequest(w, newError("serve", "title が必要です"))
		return
	}
	if body.Level != "" && !containsString(requestLevels, body.Level) {
		unprocessable(w, newError("serve", "level は %s のいずれかです: %s", strings.Join(requestLevels, " / "), body.Level))
		return
	}
	if body.Kind != "" && !containsString(requestKinds, body.Kind) {
		unprocessable(w, newError("serve", "kind は %s のいずれかです: %s", strings.Join(requestKinds, " / "), body.Kind))
		return
	}
	s.write.Lock()
	defer s.write.Unlock()
	state := s.state()
	output, err := FileRequest(state, FileRequestOptions{
		Title: body.Title, Kind: body.Kind, Project: body.Project, Level: body.Level,
		Body: strings.ReplaceAll(body.Body, "\r\n", "\n"), Backlog: body.Backlog,
		Knowledge: append([]string(nil), body.Knowledge...),
	})
	s.refreshAfterMutation(state, err, syncTrackerState)
	respondAction(w, output, err)
}

func (s *server) handleRequestEdit(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID   string `json:"id"`
		Body string `json:"body"`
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
	output, err := EditRequest(state, strings.TrimSpace(body.ID), body.Body)
	s.refreshAfterMutation(state, err, syncTrackerState)
	respondAction(w, output, err)
}

// EditRequest は依頼の契約本文だけを差し替える(`track edit` への 1:1 中継)。
// frontmatter(status / level / links)は動詞側の責務なのでここでは触らない。
func EditRequest(state *State, id, body string) (string, error) {
	if strings.TrimSpace(id) == "" {
		return "", newError("request", "id が必要です")
	}
	c, ok := state.tools.track("edit", id)
	if err := requireTool(c, ok, "track"); err != nil {
		return "", err
	}
	request, err := tracker.EditRequestBody(state.cfg.TrackerHome, id, strings.ReplaceAll(body, "\r\n", "\n"))
	if err != nil {
		return "", domainError(err)
	}
	return "edit: " + request.ID + "\n", nil
}
