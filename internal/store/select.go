package store

import (
	"io"
	"sort"
	"strings"
)

const defaultSelectLimit = 8

type SelectOptions struct {
	QueryText string
	Project   string
	Tags      []string
	Designate []string
	Base      []string
	Limit     int
	Explain   bool
}

type SelectManifestEntry struct {
	Name        string      `json:"name"`
	Kind        string      `json:"kind"`
	Inject      string      `json:"inject"`
	Mode        string      `json:"mode"`
	Source      string      `json:"source"`
	Score       *float64    `json:"score,omitempty"`
	Path        string      `json:"path"`
	Description string      `json:"description"`
	Terms       []ScoreTerm `json:"terms,omitempty"`
}

type SelectManifest struct {
	StoreCommit string                `json:"store_commit"`
	Entries     []SelectManifestEntry `json:"entries"`
	Missing     []string              `json:"missing"`
}

type scoredEntry struct {
	Entry Entry
	Score float64
	Terms []ScoreTerm
}

func scopeMatches(entry Entry, project string) bool {
	return entry.Scope == "global" || (project != "" && entry.Scope == "project:"+project)
}

func tagsMatch(entry Entry, tags []string) bool {
	if len(tags) == 0 {
		return true
	}
	for _, wanted := range tags {
		for _, actual := range entry.Tags {
			if wanted == actual {
				return true
			}
		}
	}
	return false
}

// SelectEntries returns the same manifest `know select` prints.
func SelectEntries(storePath string, options SelectOptions, stderr io.Writer) (SelectManifest, error) {
	return selectEntries(storePath, options, stderr)
}

func selectEntries(storePath string, options SelectOptions, stderr io.Writer) (SelectManifest, error) {
	commit, err := headCommit(storePath)
	if err != nil {
		return SelectManifest{}, err
	}
	dirty, err := isDirty(storePath)
	if err != nil {
		return SelectManifest{}, err
	}
	if dirty {
		_, _ = io.WriteString(stderr, "warning: store の作業ツリーに未コミットの変更があります。store_commit は HEAD を指します\n")
	}
	entries, err := listEntries(storePath)
	if err != nil {
		return SelectManifest{}, err
	}
	ranker := newScorer(entries)
	byName := make(map[string]Entry, len(entries))
	for _, entry := range entries {
		byName[entry.Name] = entry
	}

	selected := map[string]bool{}
	manifestEntries := []SelectManifestEntry{}
	missing := []string{}
	missingSeen := map[string]bool{}

	always := []Entry{}
	for _, entry := range entries {
		if entry.Inject == "always" && scopeMatches(entry, options.Project) && tagsMatch(entry, options.Tags) {
			always = append(always, entry)
		}
	}
	sortEntriesByName(always)
	for _, entry := range always {
		selected[entry.Name] = true
		manifestEntries = append(manifestEntries, toManifestEntry(entry, "full", "always", nil, nil))
	}

	addNamed := func(names []string, source string) {
		names = uniqueNames(names)
		sort.Slice(names, func(i, j int) bool { return compareNames(names[i], names[j]) < 0 })
		for _, name := range names {
			entry, ok := byName[name]
			if !ok {
				if !missingSeen[name] {
					missingSeen[name] = true
					missing = append(missing, name)
				}
				continue
			}
			if selected[name] {
				continue
			}
			selected[name] = true
			manifestEntries = append(manifestEntries, toManifestEntry(entry, "hint", source, nil, nil))
		}
	}
	addNamed(options.Designate, "request")
	addNamed(options.Base, "profile")
	for _, name := range missing {
		_, _ = io.WriteString(stderr, "warning: 指定された知識が見つかりません: "+name+"\n")
	}

	if strings.TrimSpace(options.QueryText) != "" {
		search := []scoredEntry{}
		for _, entry := range entries {
			if entry.Inject == "always" || selected[entry.Name] ||
				!scopeMatches(entry, options.Project) || !tagsMatch(entry, options.Tags) {
				continue
			}
			score, terms := ranker.score(entry, options.QueryText, options.Explain)
			if score > 0 {
				search = append(search, scoredEntry{Entry: entry, Score: score, Terms: terms})
			}
		}
		sort.Slice(search, func(i, j int) bool {
			if search[i].Score != search[j].Score {
				return search[i].Score > search[j].Score
			}
			return compareNames(search[i].Entry.Name, search[j].Entry.Name) < 0
		})
		limit := options.Limit
		if limit == 0 {
			limit = defaultSelectLimit
		}
		if limit > 0 && len(search) > limit {
			search = search[:limit]
		}
		for _, scored := range search {
			score := scored.Score
			manifestEntries = append(manifestEntries,
				toManifestEntry(scored.Entry, "hint", "search", &score, scored.Terms))
		}
	}
	return SelectManifest{StoreCommit: commit, Entries: manifestEntries, Missing: missing}, nil
}

func uniqueNames(names []string) []string {
	seen := map[string]bool{}
	result := []string{}
	for _, raw := range names {
		name := strings.TrimSpace(raw)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		result = append(result, name)
	}
	return result
}

func sortEntriesByName(entries []Entry) {
	sort.Slice(entries, func(i, j int) bool {
		return compareNames(entries[i].Name, entries[j].Name) < 0
	})
}

func toManifestEntry(
	entry Entry,
	mode, source string,
	score *float64,
	terms []ScoreTerm,
) SelectManifestEntry {
	return SelectManifestEntry{
		Name: entry.Name, Kind: entry.Kind, Inject: entry.Inject, Mode: mode, Source: source,
		Score: score, Path: entry.Path, Description: entry.Description, Terms: terms,
	}
}
