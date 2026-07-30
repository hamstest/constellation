package constellation

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"constellation/internal/forge"
	"constellation/internal/runner"
	"constellation/internal/tracker"
)

// Links は Request の参照(tracker は解釈しない不透明文字列)。
type Links struct {
	Changes   []string `json:"changes"`
	Runs      []string `json:"runs"`
	Issues    []string `json:"issues"`
	Parent    *string  `json:"parent,omitempty"`
	DependsOn []string `json:"depends_on"`
}

// Request は tracker の依頼(`track list --json` の 1 行)。
type Request struct {
	ID        string   `json:"id"`
	Kind      string   `json:"kind"`
	Title     string   `json:"title"`
	Status    string   `json:"status"`
	Backlog   bool     `json:"backlog"`
	Project   string   `json:"project"`
	Level     string   `json:"level"`
	Knowledge []string `json:"knowledge"`
	Links     Links    `json:"links"`
	Origin    string   `json:"origin,omitempty"`
	Body      string   `json:"body"`
}

// ReviewRecord / VerifyRecord は forge の Change メタデータの一部。
type ReviewRecord struct {
	Ps      int     `json:"ps"`
	By      string  `json:"by"`
	Kind    string  `json:"kind"`
	Verdict string  `json:"verdict"`
	Notes   *string `json:"notes,omitempty"`
}

// VerifyRecord は verify 実行の記録。
type VerifyRecord struct {
	Ps      int    `json:"ps"`
	Command string `json:"command"`
	Ok      bool   `json:"ok"`
	Exit    int    `json:"exit"`
}

// Change は forge の Change(`forge change list --json` の 1 行)。
type Change struct {
	ID           string         `json:"id"`
	Number       int            `json:"number"`
	Title        string         `json:"title"`
	Branch       string         `json:"branch"`
	Status       string         `json:"status"`
	Level        string         `json:"level"`
	Task         *string        `json:"task,omitempty"`
	Reviews      []ReviewRecord `json:"reviews"`
	Verify       []VerifyRecord `json:"verify"`
	MergedCommit *string        `json:"merged_commit,omitempty"`
	// CurrentPS / BranchTip は forge の refs から導出する現在値。
	// Change メタデータ内の verify/review 最大 ps ではブランチ更新直後を表せないため、
	// reconcile 行 3 と submit 判定はこの組を正本にする。
	CurrentPS *forge.PatchsetPointer `json:"current_ps,omitempty"`
	BranchTip *string                `json:"branch_tip,omitempty"`

	// Repo / Ref は conductor が付ける修飾(相互運用規約の `<repo>:CH-0001`)。
	Repo string `json:"repo"`
	Ref  string `json:"ref"`
}

// latestPs は forge refs から導出した現在の patchset 番号。
// CurrentPS が無い値(単体テストや forge list JSON)では従来の記録最大値へフォールバックする。
func (c Change) latestPs() int {
	if c.CurrentPS != nil {
		return c.CurrentPS.Ps
	}
	latest := 0
	for _, record := range c.Verify {
		if record.Ps > latest {
			latest = record.Ps
		}
	}
	for _, record := range c.Reviews {
		if record.Ps > latest {
			latest = record.Ps
		}
	}
	return latest
}

// branchMatchesCurrentPS は固定済みの最終 ps と作業ブランチ先端が一致するか。
// branch が既に返却済みなど、どちらかを導出できない場合は記録済み ps だけで判定する。
func (c Change) branchMatchesCurrentPS() bool {
	return c.CurrentPS == nil || c.BranchTip == nil || c.CurrentPS.Sha == *c.BranchTip
}

// verifyGreen は最新 ps の verify が green か。
func (c Change) verifyGreen() bool {
	if !c.branchMatchesCurrentPS() {
		return false
	}
	latest := c.latestPs()
	if latest == 0 {
		return false
	}
	for index := len(c.Verify) - 1; index >= 0; index-- {
		if c.Verify[index].Ps == latest {
			return c.Verify[index].Ok
		}
	}
	return false
}

// verifyRun は最新 ps の verify が実行済みか。
func (c Change) verifyRun() bool {
	if !c.branchMatchesCurrentPS() {
		return false
	}
	latest := c.latestPs()
	for _, record := range c.Verify {
		if record.Ps == latest && latest > 0 {
			return true
		}
	}
	return false
}

func normalizedReviewKind(kind string) string {
	if kind == "" {
		return "human"
	}
	return kind
}

// reviewPassed は最新 ps に許可された kind の pass review が一つでもあるか。
func (c Change) reviewPassed(kinds []string) bool {
	if !c.branchMatchesCurrentPS() {
		return false
	}
	latest := c.latestPs()
	if latest == 0 {
		return false
	}
	for index := len(c.Reviews) - 1; index >= 0; index-- {
		review := c.Reviews[index]
		if review.Ps != latest {
			continue
		}
		for _, kind := range kinds {
			if normalizedReviewKind(review.Kind) == kind && review.Verdict == "pass" {
				return true
			}
		}
	}
	return false
}

// reviewKindPassed は最新 ps に指定 kind の pass review があるか。
func (c Change) reviewKindPassed(kind string) bool {
	return c.reviewPassed([]string{kind})
}

// missingReviewKinds は最新 ps に pass がない kind を入力順で返す。
func (c Change) missingReviewKinds(kinds []string) []string {
	missing := []string{}
	for _, kind := range kinds {
		if !c.reviewKindPassed(kind) {
			missing = append(missing, kind)
		}
	}
	return missing
}

func (c Change) currentAgentReview() *ReviewRecord {
	latest := c.latestPs()
	for index := len(c.Reviews) - 1; index >= 0; index-- {
		review := &c.Reviews[index]
		if review.Ps == latest && normalizedReviewKind(review.Kind) == "agent" {
			return review
		}
	}
	return nil
}

func (c Change) agentReviewCount() int {
	count := 0
	for _, review := range c.Reviews {
		if normalizedReviewKind(review.Kind) == "agent" {
			count++
		}
	}
	return count
}

// Run は runner の実行(`runner list --json` の 1 行)。
type Run struct {
	RunID     string  `json:"run_id"`
	Status    string  `json:"status"`
	Exit      *int    `json:"exit"`
	Adapter   string  `json:"adapter"`
	Profile   string  `json:"profile"`
	Project   *string `json:"project"`
	Task      *string `json:"task"`
	StartedAt string  `json:"started_at"`
	EndedAt   *string `json:"ended_at"`
}

// RunDetail は `runner show <id> --json`(manifest / status / sections)。
type RunDetail struct {
	Manifest struct {
		RunID        string   `json:"run_id"`
		RerunOf      *string  `json:"rerun_of,omitempty"`
		Workspace    string   `json:"workspace"`
		Profile      string   `json:"profile"`
		ResultSource string   `json:"result_source"`
		Project      *string  `json:"project"`
		Task         *string  `json:"task"`
		ContractPath string   `json:"contract_path"`
		SessionID    *string  `json:"session_id"`
		Argv         []string `json:"argv"`
	} `json:"manifest"`
	Status struct {
		Status    string  `json:"status"`
		SessionID *string `json:"session_id"`
		Blocked   *struct {
			Detail string `json:"detail"`
		} `json:"blocked"`
	} `json:"status"`
	Sections *struct {
		Sections map[string]string `json:"sections"`
		Missing  []string          `json:"missing"`
	} `json:"sections,omitempty"`
}

// SubmitRule / SubmitRules は forge config の submit 規則(水準別の必要条件)。
type SubmitRule struct {
	Require []string `json:"require"`
	Verify  bool     `json:"verify"`
}

func (r SubmitRule) requires(kind string) bool {
	for _, required := range r.Require {
		if required == kind {
			return true
		}
	}
	return false
}

func (r SubmitRule) requiresHumanAction() bool {
	return r.requires("operator") || r.requires("human")
}

func (r SubmitRule) missingKinds(change Change) []string {
	return change.missingReviewKinds(r.Require)
}

func (r SubmitRule) reviewsPassed(change Change) bool {
	return len(r.missingKinds(change)) == 0
}

func (r SubmitRule) agentReviewPending(change Change) bool {
	return r.requires("agent") && !change.reviewPassed([]string{"agent"})
}

// nextRequiredKind applies the presentation order used by cst. Forge's submit
// gate remains set-based and does not depend on review record order.
func (r SubmitRule) nextRequiredKind(change Change) string {
	for _, kind := range []string{"agent", "operator", "human"} {
		if r.requires(kind) && !change.reviewPassed([]string{kind}) {
			return kind
		}
	}
	return ""
}

// SubmitRules は水準 S/A/B/C ごとの規則。
type SubmitRules struct {
	S SubmitRule `json:"S"`
	A SubmitRule `json:"A"`
	B SubmitRule `json:"B"`
	C SubmitRule `json:"C"`
}

func (r SubmitRules) forLevel(level string) SubmitRule {
	switch level {
	case "S":
		return r.S
	case "B":
		return r.B
	case "C":
		return r.C
	default:
		return r.A
	}
}

// RepoConfig は forge の repo 設定(`forge config show`)。
type RepoConfig struct {
	Name          string      `json:"name"`
	DefaultBranch string      `json:"default_branch"`
	Verify        *string     `json:"verify"`
	SubmitRules   SubmitRules `json:"submit_rules"`
}

// State は 3 ドメインの読み取り結果を束ねた結合状態モデル。
// inbox(人間待ち)と reconcile(自動で進むもの)は同じこの状態から導出する。
type State struct {
	cfg      Config
	tools    *tools
	Requests []Request
	Changes  []Change
	Runs     []Run
	Repos    map[string]RepoConfig

	details map[string]*RunDetail
	joined  []Joined
	// noOutcome は「成果なし succeeded」な run の集合(worktree の git 読みを 1 度だけにする覚え書き)。
	noOutcome map[string]bool
	// observations / readErrors は tolerant な CLI 表示と、失敗を空配列にしない HTTP 境界の両方に使う。
	observations []healthObservation
	readErrors   []error
}

// loadState は存在する基底だけを集める(欠如は警告のみ)。
func loadState(t *tools) *State {
	state := &State{cfg: t.cfg, tools: t, Repos: map[string]RepoConfig{}, details: map[string]*RunDetail{}}

	if _, ok := t.bin("track"); ok {
		requests, err := t.loaders.listRequests(t.cfg.TrackerHome, tracker.ListOptions{})
		if err != nil {
			t.warn("tracker を読めません: " + err.Error())
			observation := failedObservation("tracker", "tracker_unreachable", err)
			state.observations = append(state.observations, observation)
			state.readErrors = append(state.readErrors, healthError("tracker", observation))
		} else {
			state.observations = append(state.observations, healthyObservation("tracker"))
			for _, request := range requests {
				state.Requests = append(state.Requests, Request{
					ID: request.ID, Kind: string(request.Kind), Title: request.Title, Status: request.Status,
					Backlog: request.Backlog, Project: request.Project, Level: request.Level,
					Knowledge: append([]string{}, request.Knowledge...),
					Links: Links{
						Changes: request.Links.Changes, Runs: request.Links.Runs,
						Issues: request.Links.Issues, Parent: request.Links.Parent,
						DependsOn: request.Links.DependsOn,
					},
					Origin: request.Origin, Body: request.Body,
				})
			}
		}
	} else {
		observation := unavailableObservation("tracker", "binary_not_found", "track バイナリを解決できません")
		state.observations = append(state.observations, observation)
		state.readErrors = append(state.readErrors, healthError("tracker", observation))
	}

	for _, label := range t.cfg.RepoLabels() {
		component := "forge:" + label
		path, _ := t.cfg.RepoPath(label)
		if _, err := os.Stat(path); err != nil {
			t.warn("リポジトリがありません: " + label + " (" + path + ")")
			observation := failedObservation(component, "repo_unreachable", err)
			state.observations = append(state.observations, observation)
			state.readErrors = append(state.readErrors, healthError(component, observation))
			continue
		}
		// forgeName は Change の <repo>:CH-x 修飾に使う名前(forge config show の name。
		// マージコミットの trailer "Change: <name>:CH-xxxx" と一致させる)。
		// config.repos のキー(label)はパス解決の名前として別に残す。
		// forge config が読めない場合は label に tolerant フォールバックする。
		forgeName := label
		forgeOK := false
		if _, ok := t.bin("forge"); ok {
			config, err := forge.LoadConfig(path)
			if err != nil {
				t.warn("forge config を読めません: " + label)
				observation := failedObservation(component, "forge_config_unreadable", err)
				state.observations = append(state.observations, observation)
				state.readErrors = append(state.readErrors, healthError(component, observation))
			} else {
				forgeOK = true
				repoConfig := RepoConfig{
					Name: config.Name, DefaultBranch: config.DefaultBranch, Verify: config.Verify,
					SubmitRules: SubmitRules{
						S: submitRuleFromForge(config.SubmitRules.S), A: submitRuleFromForge(config.SubmitRules.A),
						B: submitRuleFromForge(config.SubmitRules.B), C: submitRuleFromForge(config.SubmitRules.C),
					},
				}
				state.Repos[label] = repoConfig
				if strings.TrimSpace(repoConfig.Name) != "" {
					forgeName = repoConfig.Name
				}
			}
		}
		if _, ok := t.bin("forge"); ok && forgeOK {
			changes, err := t.loaders.listChanges(path)
			if err != nil {
				t.warn("forge change list を読めません: " + label)
				observation := failedObservation(component, "forge_unreachable", err)
				state.observations = append(state.observations, observation)
				state.readErrors = append(state.readErrors, healthError(component, observation))
				continue
			}
			state.observations = append(state.observations, healthyObservation(component))
			refs, _ := t.loaders.snapshotChangeRefs(path)
			for _, meta := range changes {
				change := Change{
					ID: meta.ID, Number: meta.Number, Title: meta.Title, Branch: meta.Branch,
					Status: meta.Status, Level: meta.Level, Task: meta.Task, MergedCommit: meta.MergedCommit,
					Repo: label, Ref: forgeName + ":" + meta.ID,
				}
				if current, ok := refs.CurrentPatchsets[meta.Number]; ok {
					change.CurrentPS = &current
				}
				if tip, ok := refs.BranchTips[meta.Branch]; ok {
					change.BranchTip = &tip
				}
				for _, review := range meta.Reviews {
					change.Reviews = append(change.Reviews, ReviewRecord{
						Ps: review.Ps, By: review.By, Kind: normalizedReviewKind(review.Kind),
						Verdict: review.Verdict, Notes: review.Notes,
					})
				}
				for _, verify := range meta.Verify {
					change.Verify = append(change.Verify, VerifyRecord{
						Ps: verify.Ps, Command: verify.Command, Ok: verify.Ok, Exit: verify.Exit,
					})
				}
				state.Changes = append(state.Changes, change)
			}
		} else if _, ok := t.bin("forge"); !ok {
			observation := unavailableObservation(component, "binary_not_found", "forge バイナリを解決できません")
			state.observations = append(state.observations, observation)
			state.readErrors = append(state.readErrors, healthError(component, observation))
		}
	}

	if _, ok := t.bin("runner"); ok {
		runs, err := t.loaders.listRuns(t.cfg.RunnerHome)
		if err != nil {
			t.warn("runner を読めません: " + err.Error())
			observation := failedObservation("runner", "runner_unreachable", err)
			state.observations = append(state.observations, observation)
			state.readErrors = append(state.readErrors, healthError("runner", observation))
		} else {
			state.observations = append(state.observations, healthyObservation("runner"))
			for _, run := range runs {
				state.Runs = append(state.Runs, Run(run))
			}
		}
	} else {
		observation := unavailableObservation("runner", "binary_not_found", "runner バイナリを解決できません")
		state.observations = append(state.observations, observation)
		state.readErrors = append(state.readErrors, healthError("runner", observation))
	}
	return state
}

func (s *State) readError() error {
	if len(s.readErrors) == 0 {
		return nil
	}
	return fmt.Errorf("ドメイン状態を取得できません: %w", errors.Join(s.readErrors...))
}

// runDetail は `runner show --json` を必要になったときだけ読む(結果はキャッシュ)。
func (s *State) runDetail(runID string) *RunDetail {
	if detail, ok := s.details[runID]; ok {
		return detail
	}
	s.details[runID] = nil
	if _, ok := s.tools.bin("runner"); !ok {
		return nil
	}
	info, err := runner.ShowRun(s.cfg.RunnerHome, runID)
	if err != nil {
		s.tools.warn("run の詳細を読めません: " + runID)
		return nil
	}
	detail := RunDetail{}
	detail.Manifest.RunID = info.Manifest.RunID
	detail.Manifest.RerunOf = info.Manifest.RerunOf
	detail.Manifest.Workspace = info.Manifest.Workspace
	detail.Manifest.Profile = info.Manifest.Profile
	detail.Manifest.ResultSource = info.Manifest.ResultSource
	detail.Manifest.Project = info.Manifest.Project
	detail.Manifest.Task = info.Manifest.Task
	detail.Manifest.ContractPath = info.Manifest.ContractPath
	detail.Manifest.SessionID = info.Manifest.SessionID
	detail.Manifest.Argv = append([]string(nil), info.Manifest.Argv...)
	detail.Status.Status = info.Status.Status
	detail.Status.SessionID = info.Status.SessionID
	if info.Status.Blocked != nil {
		detail.Status.Blocked = &struct {
			Detail string `json:"detail"`
		}{Detail: info.Status.Blocked.Detail}
	}
	if info.Sections != nil {
		sections := &struct {
			Sections map[string]string `json:"sections"`
			Missing  []string          `json:"missing"`
		}{Sections: map[string]string{}, Missing: append([]string(nil), info.Sections.Missing...)}
		if info.Sections.Sections != nil {
			for _, name := range info.Sections.Sections.Names() {
				value, _ := info.Sections.Sections.Get(name)
				sections.Sections[name] = value
			}
		}
		detail.Sections = sections
	}
	s.details[runID] = &detail
	return &detail
}

func (s *State) request(id string) (Request, bool) {
	for _, request := range s.Requests {
		if request.ID == id {
			return request, true
		}
	}
	return Request{}, false
}

var trackerRefPattern = regexp.MustCompile(`^([TIB])-(\d+)$`)

// workItemByRef resolves current tracker IDs and legacy repo-qualified
// Issue/Bug links such as "repo:I-0034". The stored link remains opaque and
// unchanged; only conductor interpretation is tolerant.
func (s *State) workItemByRef(ref string) (Request, bool) {
	bare := strings.TrimSpace(ref)
	if index := strings.LastIndex(bare, ":"); index >= 0 {
		bare = bare[index+1:]
	}
	wanted := trackerRefPattern.FindStringSubmatch(bare)
	if wanted == nil {
		return Request{}, false
	}
	wantedNumber, err := strconv.Atoi(wanted[2])
	if err != nil {
		return Request{}, false
	}
	for _, request := range s.Requests {
		current := trackerRefPattern.FindStringSubmatch(request.ID)
		if current == nil || current[1] != wanted[1] {
			continue
		}
		number, parseErr := strconv.Atoi(current[2])
		if parseErr == nil && number == wantedNumber {
			return request, true
		}
	}
	return Request{}, false
}

func (s *State) run(runID string) (Run, bool) {
	for _, run := range s.Runs {
		if run.RunID == runID {
			return run, true
		}
	}
	return Run{}, false
}

// forgeName は repo ラベルに対応する forge の表示名(config show の name。未取得なら label に tolerant フォールバック)。
func (s *State) forgeName(label string) string {
	if config, ok := s.Repos[label]; ok && strings.TrimSpace(config.Name) != "" {
		return config.Name
	}
	return label
}

// changeByRef は `<repo>:CH-0001` / `CH-0001`(リポジトリが 1 つのときのみ)を解決する。
// `<repo>` は forge name(現行の修飾)・config.repos キー(旧修飾。tracker の links に記録済みのデータ向け)の
// どちらでも tolerant に受け付ける。
func (s *State) changeByRef(ref string) (Change, bool) {
	ref = strings.TrimSpace(ref)
	for _, change := range s.Changes {
		if change.Ref == ref {
			return change, true
		}
	}
	if index := strings.Index(ref, ":"); index >= 0 {
		qualifier, id := ref[:index], ref[index+1:]
		for _, change := range s.Changes {
			if change.Repo == qualifier && change.ID == id {
				return change, true
			}
		}
		return Change{}, false
	}
	found := Change{}
	count := 0
	for _, change := range s.Changes {
		if change.ID == ref {
			found = change
			count++
		}
	}
	if count == 1 {
		return found, true
	}
	return Change{}, false
}

// changeByBranch は repo ラベルとブランチ名から Change を解決する(行 8: 貸与 worktree の返却先探索)。
func (s *State) changeByBranch(repoLabel, branch string) (Change, bool) {
	for _, change := range s.Changes {
		if change.Repo == repoLabel && change.Branch == branch {
			return change, true
		}
	}
	return Change{}, false
}

// Joined は Request × Change × Run の結合行。
type Joined struct {
	Request        Request  `json:"request"`
	DetailRevision string   `json:"detail_revision,omitempty"`
	Changes        []Change `json:"changes"`
	Runs           []Run    `json:"runs"`
	RepoLabel      string   `json:"repo,omitempty"`
	RepoPath       string   `json:"repo_path,omitempty"`
	Profile        string   `json:"profile,omitempty"`
	// Dangling は参照先が見つからないリンク。
	Dangling []string `json:"dangling,omitempty"`
	// Missing は設定不足の説明(未登録 project / プロファイル未設定)。
	Missing []string `json:"missing,omitempty"`
	// Stage は人間向けステージ(C6.3。導出は stage.go。応答を作るときだけ埋める)。
	Stage StageInfo `json:"stage"`
}

func taskOf(task *string) string {
	if task == nil {
		return ""
	}
	return strings.TrimSpace(*task)
}

// detailRevision は一覧へ本文を載せずに、詳細本文の世代だけを伝える。
func detailRevision(body string) string {
	sum := sha256.Sum256([]byte(body))
	return fmt.Sprintf("%x", sum[:])
}

// join は結合キー(Change.task / run の --task / Request.links)で 3 ドメインを束ねる。
func (s *State) join() []Joined {
	if s.joined != nil {
		return s.joined
	}
	joined := make([]Joined, 0, len(s.Requests))
	for _, request := range s.Requests {
		row := Joined{Request: request, DetailRevision: detailRevision(request.Body)}
		label, path, ok := s.cfg.RepoFor(request.Project)
		if ok {
			row.RepoLabel, row.RepoPath = label, path
		} else if request.Project == "" {
			row.Missing = append(row.Missing, "project ラベルが空です")
		} else {
			row.Missing = append(row.Missing, "project \""+request.Project+"\" が config.repos にありません")
		}
		row.Profile = s.cfg.ProfileFor(request.Project)
		if row.Profile == "" && request.Project != "" {
			row.Missing = append(row.Missing, "project \""+request.Project+"\" の実行プロファイルが config.profiles にありません")
		}

		seenChange := map[string]bool{}
		for _, change := range s.Changes {
			if taskOf(change.Task) == request.ID {
				row.Changes = append(row.Changes, change)
				seenChange[change.Ref] = true
			}
		}
		for _, ref := range request.Links.Changes {
			change, ok := s.changeByRef(ref)
			if !ok {
				row.Dangling = append(row.Dangling, "change "+ref)
				continue
			}
			if !seenChange[change.Ref] {
				row.Changes = append(row.Changes, change)
				seenChange[change.Ref] = true
			}
		}
		seenRun := map[string]bool{}
		for _, run := range s.Runs {
			if taskOf(run.Task) == request.ID {
				row.Runs = append(row.Runs, run)
				seenRun[run.RunID] = true
			}
		}
		for _, ref := range request.Links.Runs {
			run, ok := s.run(strings.TrimSpace(ref))
			if !ok {
				row.Dangling = append(row.Dangling, "run "+ref)
				continue
			}
			// A routed Issue/Bug links back to the parent implementation run
			// as provenance. When that run has a different task owner, keep
			// the opaque tracker link but do not treat its output as this work
			// item's own execution (otherwise row 2 would create a Change).
			if owner := taskOf(run.Task); owner != "" && owner != request.ID {
				continue
			}
			if !seenRun[run.RunID] {
				row.Runs = append(row.Runs, run)
				seenRun[run.RunID] = true
			}
		}
		for _, ref := range request.Links.Issues {
			if _, ok := s.workItemByRef(ref); !ok {
				row.Dangling = append(row.Dangling, "work item "+ref)
			}
		}
		sort.SliceStable(row.Changes, func(a, b int) bool { return row.Changes[a].Ref < row.Changes[b].Ref })
		sort.SliceStable(row.Runs, func(a, b int) bool { return row.Runs[a].RunID < row.Runs[b].RunID })
		joined = append(joined, row)
	}
	sort.SliceStable(joined, func(a, b int) bool { return joined[a].Request.ID < joined[b].Request.ID })
	s.joined = joined
	return s.joined
}

// orphanChanges は依頼に結び付かない Change。
func (s *State) orphanChanges(rows []Joined) []Change {
	linked := map[string]bool{}
	for _, row := range rows {
		for _, change := range row.Changes {
			linked[change.Ref] = true
		}
	}
	orphans := []Change{}
	for _, change := range s.Changes {
		if !linked[change.Ref] {
			orphans = append(orphans, change)
		}
	}
	return orphans
}

// orphanRuns は依頼に結び付かない run。
func (s *State) orphanRuns(rows []Joined) []Run {
	linked := map[string]bool{}
	for _, row := range rows {
		for _, run := range row.Runs {
			linked[run.RunID] = true
		}
	}
	orphans := []Run{}
	for _, run := range s.Runs {
		if !linked[run.RunID] {
			orphans = append(orphans, run)
		}
	}
	return orphans
}

// openChanges / mergedChanges は行の Change を状態で絞る。
func openChanges(changes []Change) []Change {
	result := []Change{}
	for _, change := range changes {
		if change.Status == "open" {
			result = append(result, change)
		}
	}
	return result
}

func mergedChanges(changes []Change) []Change {
	result := []Change{}
	for _, change := range changes {
		if change.Status == "merged" {
			result = append(result, change)
		}
	}
	return result
}

// runningRuns は running な run(WIP 計算に使う)。
func runningRuns(runs []Run) []Run {
	result := []Run{}
	for _, run := range runs {
		if run.Status == "running" {
			result = append(result, run)
		}
	}
	return result
}

// submitRuleFor はリポジトリ設定の submit 規則(未取得なら forge 既定)。
func (s *State) submitRuleFor(repo, level string) SubmitRule {
	if config, ok := s.Repos[repo]; ok {
		return config.SubmitRules.forLevel(level)
	}
	switch level {
	case "S":
		return SubmitRule{Require: []string{"human", "operator", "agent"}, Verify: true}
	case "A":
		return SubmitRule{Require: []string{"operator", "agent"}, Verify: true}
	case "B":
		return SubmitRule{Require: []string{"agent"}, Verify: true}
	default:
		return SubmitRule{Verify: true}
	}
}

func submitRuleFromForge(rule forge.SubmitRule) SubmitRule {
	return SubmitRule{
		Require: append([]string(nil), rule.Require...),
		Verify:  rule.Verify,
	}
}
