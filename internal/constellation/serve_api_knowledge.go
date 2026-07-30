package constellation

// C6.2 知識ビューの API(design-c62 §Phase A-2)。
// v1 は閲覧+注入プレビューのみ(編集 UI は作らない = 書き込み API を持たない)。
// cst → internal/store の in-process import は design-c62 で解禁済み。

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"constellation/internal/runner"
	"constellation/internal/store"
)

// knowledgeEntry は一覧の 1 行(store の frontmatter そのまま)。
type knowledgeEntry struct {
	Name        string   `json:"name"`
	Kind        string   `json:"kind"`
	Scope       string   `json:"scope"`
	Inject      string   `json:"inject"`
	Tags        []string `json:"tags"`
	Description string   `json:"description"`
	Path        string   `json:"path"`
}

// knowledgeEntriesResult は `GET /api/knowledge/entries`。
// フィルタはクライアント側で行うため全件を返す。語彙(kinds / scopes / injects / tags)は
// 実データから集計してサーバが返す(UI が選択肢の写しを持たないため)。
type knowledgeEntriesResult struct {
	Store   string           `json:"store"`
	Entries []knowledgeEntry `json:"entries"`
	Kinds   []string         `json:"kinds"`
	Scopes  []string         `json:"scopes"`
	Injects []string         `json:"injects"`
	Tags    []string         `json:"tags"`
	Warning string           `json:"warning,omitempty"`
}

// knowledgeAttachment は SKILL.md 以外の同梱ファイル。
type knowledgeAttachment struct {
	Name string `json:"name"`
	Size int64  `json:"size"`
}

// knowledgeEntryResult は `GET /api/knowledge/entry`(本文はプレーン表示)。
type knowledgeEntryResult struct {
	Entry       knowledgeEntry        `json:"entry"`
	Body        string                `json:"body"`
	Attachments []knowledgeAttachment `json:"attachments"`
}

const defaultKnowledgeCandidatePageSize = 20
const maxKnowledgeCandidatePageSize = 100

// knowledgeCandidate は知識化する前の read-only な材料。
// Kind は harvest / search_miss の元コードをそのまま返す。
type knowledgeCandidate struct {
	Kind       string   `json:"kind"`
	Section    string   `json:"section,omitempty"`
	Text       string   `json:"text,omitempty"`
	Query      string   `json:"query,omitempty"`
	Project    string   `json:"project,omitempty"`
	Count      int      `json:"count,omitempty"`
	RunID      string   `json:"run_id,omitempty"`
	SourceRuns []string `json:"source_runs"`
	At         string   `json:"at,omitempty"`
}

type knowledgeCandidatesResult struct {
	Candidates []knowledgeCandidate `json:"candidates"`
	Page       int                  `json:"page"`
	PageSize   int                  `json:"page_size"`
	Total      int                  `json:"total"`
	Warnings   []string             `json:"warnings"`
}

func toKnowledgeEntry(entry store.Entry) knowledgeEntry {
	tags := entry.Tags
	if tags == nil {
		tags = []string{}
	}
	return knowledgeEntry{
		Name: entry.Name, Kind: entry.Kind, Scope: entry.Scope, Inject: entry.Inject,
		Tags: tags, Description: entry.Description, Path: entry.Path,
	}
}

// sortedUnique は語彙の集計(空文字は落とす)。
func sortedUnique(values []string) []string {
	seen := map[string]bool{}
	result := []string{}
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" || seen[value] {
			continue
		}
		seen[value] = true
		result = append(result, value)
	}
	sort.Strings(result)
	return result
}

func (s *server) handleKnowledgeEntries(w http.ResponseWriter, r *http.Request) {
	storePath := s.config().StorePath()
	result := knowledgeEntriesResult{
		Store: storePath, Entries: []knowledgeEntry{},
		Kinds: []string{}, Scopes: []string{}, Injects: []string{}, Tags: []string{},
	}
	entries, err := store.ListEntries(storePath)
	if err != nil {
		s.observeHealth(failedObservation("store", "store_unreachable", err))
		respondValue(w, nil, domainError(err))
		return
	}
	s.observeHealth(healthyObservation("store"))
	kinds, scopes, injects, tags := []string{}, []string{}, []string{}, []string{}
	for _, entry := range entries {
		result.Entries = append(result.Entries, toKnowledgeEntry(entry))
		kinds = append(kinds, entry.Kind)
		scopes = append(scopes, entry.Scope)
		injects = append(injects, entry.Inject)
		tags = append(tags, entry.Tags...)
	}
	result.Kinds, result.Scopes, result.Injects, result.Tags =
		sortedUnique(kinds), sortedUnique(scopes), sortedUnique(injects), sortedUnique(tags)
	respondValue(w, result, nil)
}

func (s *server) handleKnowledgeEntry(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.URL.Query().Get("name"))
	if name == "" {
		badRequest(w, newError("serve", "name が必要です"))
		return
	}
	if strings.ContainsAny(name, `/\`) || strings.Contains(name, "..") {
		unprocessable(w, newError("serve", "エントリ名が不正です: %s", name))
		return
	}
	entry, err := store.ReadEntry(s.config().StorePath(), name)
	if err != nil {
		s.observeHealth(failedObservation("store", "store_unreachable", err))
		respondValue(w, nil, domainError(err))
		return
	}
	s.observeHealth(healthyObservation("store"))
	respondValue(w, knowledgeEntryResult{
		Entry:       toKnowledgeEntry(entry),
		Body:        entry.Body,
		Attachments: knowledgeAttachments(entry.Dir),
	}, nil)
}

// knowledgeAttachments は entries/<name>/ の SKILL.md 以外(添付)を並べる。
func knowledgeAttachments(dir string) []knowledgeAttachment {
	attachments := []knowledgeAttachment{}
	if strings.TrimSpace(dir) == "" {
		return attachments
	}
	dirents, err := os.ReadDir(dir)
	if err != nil {
		return attachments
	}
	for _, dirent := range dirents {
		if dirent.IsDir() || dirent.Name() == store.EntryFileName {
			continue
		}
		size := int64(0)
		if info, err := dirent.Info(); err == nil {
			size = info.Size()
		}
		attachments = append(attachments, knowledgeAttachment{Name: filepath.Base(dirent.Name()), Size: size})
	}
	return attachments
}

// handleKnowledgeSelect は注入プレビュー(この条件で何が always / hint されるか)。
func (s *server) handleKnowledgeSelect(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	tags := []string{}
	for _, part := range strings.Split(query.Get("tags"), ",") {
		if tag := strings.TrimSpace(part); tag != "" {
			tags = append(tags, tag)
		}
	}
	limit, err := parseLimitQuery(query.Get("limit"))
	if err != nil {
		unprocessable(w, err)
		return
	}
	manifest, err := store.SelectEntries(s.config().StorePath(), store.SelectOptions{
		QueryText: query.Get("query"),
		Project:   query.Get("project"),
		Tags:      tags,
		Limit:     limit,
	}, io.Discard)
	if err != nil {
		s.observeHealth(failedObservation("store", "store_unreachable", err))
		respondValue(w, nil, domainError(err))
		return
	}
	s.observeHealth(healthyObservation("store"))
	respondValue(w, manifest, nil)
}

func parseLimitQuery(raw string) (int, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, nil
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value < 0 {
		return 0, newError("serve", "limit は 0 以上の整数です")
	}
	return value, nil
}

func (s *server) handleKnowledgeSearch(w http.ResponseWriter, r *http.Request) {
	query := strings.TrimSpace(r.URL.Query().Get("query"))
	if query == "" {
		badRequest(w, newError("serve", "query が必要です"))
		return
	}
	results, err := store.SearchEntries(s.config().StorePath(), store.SearchOptions{
		Query: query, Project: r.URL.Query().Get("project"),
	})
	if err != nil {
		s.observeHealth(failedObservation("store", "store_unreachable", err))
		respondValue(w, nil, domainError(err))
		return
	}
	s.observeHealth(healthyObservation("store"))
	respondValue(w, results, nil)
}

var knowledgeHarvestSections = []string{"次への注意", "発見した問題", "発見したバグ"}

type knowledgeSearchLog struct {
	Tool  string `json:"tool"`
	Input struct {
		Query   string `json:"query"`
		Project string `json:"project"`
	} `json:"input"`
	Result struct {
		Results []json.RawMessage `json:"results"`
	} `json:"result"`
}

func parseKnowledgeCandidatePage(query map[string][]string) (page, pageSize int, err error) {
	page, pageSize = 1, defaultKnowledgeCandidatePageSize
	parse := func(name string, current int) (int, error) {
		raw := strings.TrimSpace(firstQueryValue(query[name]))
		if raw == "" {
			return current, nil
		}
		value, parseErr := strconv.Atoi(raw)
		if parseErr != nil || value < 1 {
			return 0, newError("serve", "%s は 1 以上の整数です", name)
		}
		return value, nil
	}
	if page, err = parse("page", page); err != nil {
		return 0, 0, err
	}
	if pageSize, err = parse("page_size", pageSize); err != nil {
		return 0, 0, err
	}
	if pageSize > maxKnowledgeCandidatePageSize {
		return 0, 0, newError("serve", "page_size は %d 以下です", maxKnowledgeCandidatePageSize)
	}
	return page, pageSize, nil
}

func firstQueryValue(values []string) string {
	if len(values) == 0 {
		return ""
	}
	return values[0]
}

func readKnowledgeSearchMisses(path, runID, at string) ([]knowledgeCandidate, []string) {
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, []string{"mcp.jsonl を読めません: " + runID}
	}
	defer file.Close()

	candidates := []knowledgeCandidate{}
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		var record knowledgeSearchLog
		if json.Unmarshal(scanner.Bytes(), &record) != nil ||
			record.Tool != "search_knowledge" || len(record.Result.Results) != 0 {
			continue
		}
		query := strings.TrimSpace(record.Input.Query)
		if query == "" {
			continue
		}
		candidates = append(candidates, knowledgeCandidate{
			Kind: "search_miss", Query: query, Project: strings.TrimSpace(record.Input.Project),
			Count: 1, RunID: runID, SourceRuns: []string{runID}, At: at,
		})
	}
	if err := scanner.Err(); err != nil {
		return candidates, []string{"mcp.jsonl を最後まで読めません: " + runID}
	}
	return candidates, nil
}

func aggregateKnowledgeSearchMisses(candidates []knowledgeCandidate) []knowledgeCandidate {
	byQuery := map[string]*knowledgeCandidate{}
	order := []string{}
	for _, candidate := range candidates {
		key := candidate.Query + "\x00" + candidate.Project
		found := byQuery[key]
		if found == nil {
			copy := candidate
			byQuery[key] = &copy
			order = append(order, key)
			continue
		}
		found.Count += candidate.Count
		if !containsString(found.SourceRuns, candidate.RunID) {
			found.SourceRuns = append(found.SourceRuns, candidate.RunID)
		}
		if candidate.At > found.At || candidate.At == found.At && candidate.RunID > found.RunID {
			found.At = candidate.At
			found.RunID = candidate.RunID
		}
	}
	result := make([]knowledgeCandidate, 0, len(order))
	for _, key := range order {
		result = append(result, *byQuery[key])
	}
	return result
}

func collectKnowledgeCandidates(home string) ([]knowledgeCandidate, []string, error) {
	runs, err := runner.ListRuns(home)
	if err != nil {
		return nil, nil, domainError(err)
	}
	sort.Slice(runs, func(i, j int) bool {
		if runs[i].StartedAt != runs[j].StartedAt {
			return runs[i].StartedAt > runs[j].StartedAt
		}
		return runs[i].RunID > runs[j].RunID
	})

	harvest := []knowledgeCandidate{}
	searchMisses := []knowledgeCandidate{}
	warnings := []string{}
	for _, run := range runs {
		detail, showErr := runner.ShowRun(home, run.RunID)
		if showErr != nil {
			warnings = append(warnings, "run の収穫を読めません: "+run.RunID)
		} else if detail.Sections != nil && detail.Sections.Sections != nil {
			for _, section := range knowledgeHarvestSections {
				body, ok := detail.Sections.Sections.Get(section)
				body = strings.TrimSpace(body)
				if !ok || isNone(body) {
					continue
				}
				harvest = append(harvest, knowledgeCandidate{
					Kind: "harvest", Section: section, Text: body, RunID: run.RunID,
					SourceRuns: []string{run.RunID}, At: run.StartedAt,
				})
			}
		}
		found, readWarnings := readKnowledgeSearchMisses(
			filepath.Join(home, "runs", run.RunID, "mcp.jsonl"), run.RunID, run.StartedAt,
		)
		searchMisses = append(searchMisses, found...)
		warnings = append(warnings, readWarnings...)
	}
	candidates := append(harvest, aggregateKnowledgeSearchMisses(searchMisses)...)
	sort.SliceStable(candidates, func(i, j int) bool {
		if candidates[i].At != candidates[j].At {
			return candidates[i].At > candidates[j].At
		}
		if candidates[i].RunID != candidates[j].RunID {
			return candidates[i].RunID > candidates[j].RunID
		}
		if candidates[i].Kind != candidates[j].Kind {
			return candidates[i].Kind < candidates[j].Kind
		}
		return candidates[i].Section+candidates[i].Query < candidates[j].Section+candidates[j].Query
	})
	return candidates, warnings, nil
}

func (s *server) handleKnowledgeCandidates(w http.ResponseWriter, r *http.Request) {
	page, pageSize, err := parseKnowledgeCandidatePage(r.URL.Query())
	if err != nil {
		unprocessable(w, err)
		return
	}
	candidates, warnings, err := collectKnowledgeCandidates(s.config().RunnerHome)
	if err != nil {
		respondValue(w, nil, err)
		return
	}
	total := len(candidates)
	start := total
	// page が int の最大値でも、乗算前に範囲外と判定して空ページにする。
	// これにより (page-1)*pageSize のオーバーフローを避ける。
	if page-1 <= total/pageSize {
		start = (page - 1) * pageSize
	}
	end := total
	if pageSize < total-start {
		end = start + pageSize
	}
	respondValue(w, knowledgeCandidatesResult{
		Candidates: candidates[start:end], Page: page, PageSize: pageSize,
		Total: total, Warnings: warnings,
	}, nil)
}
