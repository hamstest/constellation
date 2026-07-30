package store

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
)

type SearchOptions struct {
	Query   string
	Project string
	LogFile string
}

type SearchResult struct {
	Name        string  `json:"name"`
	Score       float64 `json:"score"`
	Description string  `json:"description"`
}

type searchLogRecord struct {
	Tool   string          `json:"tool"`
	Input  searchLogInput  `json:"input"`
	Result searchLogResult `json:"result"`
}

type searchLogInput struct {
	Query   string `json:"query"`
	Project string `json:"project"`
}

type searchLogResult struct {
	Results []SearchResult `json:"results"`
}

// SearchEntries exposes the same deterministic search used by the CLI and MCP.
func SearchEntries(storePath string, options SearchOptions) ([]SearchResult, error) {
	return searchEntries(storePath, options)
}

func searchEntries(storePath string, options SearchOptions) ([]SearchResult, error) {
	entries, err := listEntries(storePath)
	if err != nil {
		return nil, err
	}
	ranker := newScorer(entries)
	results := make([]SearchResult, 0, len(entries))
	for _, entry := range entries {
		if options.Project != "" && !scopeMatches(entry, options.Project) {
			continue
		}
		score, _ := ranker.score(entry, options.Query, false)
		if score <= 0 {
			continue
		}
		results = append(results, SearchResult{
			Name: entry.Name, Score: score, Description: entry.Description,
		})
	}
	sort.Slice(results, func(i, j int) bool {
		if results[i].Score != results[j].Score {
			return results[i].Score > results[j].Score
		}
		return compareNames(results[i].Name, results[j].Name) < 0
	})
	if err := appendLog(options.LogFile, searchLogRecord{
		Tool: "search_knowledge",
		Input: searchLogInput{
			Query: options.Query, Project: options.Project,
		},
		Result: searchLogResult{Results: results},
	}); err != nil {
		return nil, err
	}
	return results, nil
}

func formatSearchResults(results []SearchResult) string {
	lines := make([]string, 0, len(results))
	for _, result := range results {
		score := strconv.FormatFloat(result.Score, 'g', -1, 64)
		lines = append(lines, fmt.Sprintf("%s\t%s\t%s", result.Name, score, result.Description))
	}
	return strings.Join(lines, "\n")
}
