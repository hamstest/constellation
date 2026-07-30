package store

import (
	"math"
	"sort"
	"strings"
	"unicode"
)

func words(value string) []string {
	return strings.FieldsFunc(strings.ToLower(value), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r)
	})
}

func bigrams(value string) []string {
	normalized := []rune(strings.ToLower(value))
	chars := make([]rune, 0, len(normalized))
	for _, char := range normalized {
		if !unicode.IsSpace(char) {
			chars = append(chars, char)
		}
	}
	grams := make([]string, 0, max(0, len(chars)-1))
	for i := 0; i+1 < len(chars); i++ {
		grams = append(grams, string(chars[i:i+2]))
	}
	return grams
}

func stringSet(values []string) map[string]struct{} {
	result := make(map[string]struct{}, len(values))
	for _, value := range values {
		if value != "" {
			result[value] = struct{}{}
		}
	}
	return result
}

func tokenSet(value string) map[string]struct{} {
	tokens := stringSet(words(value))
	for _, token := range bigrams(value) {
		if token != "" {
			tokens[token] = struct{}{}
		}
	}
	return tokens
}

type documentTokens struct {
	nameTags map[string]struct{}
	desc     map[string]struct{}
	body     map[string]struct{}
}

func tokensForEntry(entry Entry) documentTokens {
	return documentTokens{
		nameTags: tokenSet(entry.Name + " " + strings.Join(entry.Tags, " ")),
		desc:     tokenSet(entry.Description),
		body:     tokenSet(entry.Body),
	}
}

// ScoreTerm is one query token's weighted contribution to an entry score.
type ScoreTerm struct {
	Term  string  `json:"term"`
	Score float64 `json:"score"`
}

// scorer fixes IDF to one complete store snapshot. Scope and tag filtering is
// intentionally applied only after construction, so every caller uses IDF from
// all entries in the same store.
type scorer struct {
	idf       map[string]float64
	documents map[string]documentTokens
}

func newScorer(entries []Entry) scorer {
	documents := make(map[string]documentTokens, len(entries))
	df := map[string]int{}
	for _, entry := range entries {
		document := tokensForEntry(entry)
		documents[entry.Name] = document
		present := map[string]struct{}{}
		for token := range document.nameTags {
			present[token] = struct{}{}
		}
		for token := range document.desc {
			present[token] = struct{}{}
		}
		for token := range document.body {
			present[token] = struct{}{}
		}
		for token := range present {
			df[token]++
		}
	}

	idf := make(map[string]float64, len(df))
	total := float64(len(entries))
	for token, frequency := range df {
		f := float64(frequency)
		idf[token] = math.Log(1 + (total-f+0.5)/(f+0.5))
	}
	return scorer{idf: idf, documents: documents}
}

func (s scorer) score(entry Entry, query string, explain bool) (float64, []ScoreTerm) {
	if strings.TrimSpace(query) == "" {
		return 0, nil
	}
	document := s.documents[entry.Name]
	queryTokens := tokenSet(query)
	orderedTokens := make([]string, 0, len(queryTokens))
	for token := range queryTokens {
		orderedTokens = append(orderedTokens, token)
	}
	sort.Slice(orderedTokens, func(i, j int) bool {
		return compareNames(orderedTokens[i], orderedTokens[j]) < 0
	})
	contributions := make([]ScoreTerm, 0, len(queryTokens))
	total := 0.0
	for _, token := range orderedTokens {
		weight := 0.0
		if _, ok := document.nameTags[token]; ok {
			weight += 3
		}
		if _, ok := document.desc[token]; ok {
			weight += 2
		}
		if _, ok := document.body[token]; ok {
			weight++
		}
		if weight == 0 {
			continue
		}
		contribution := s.idf[token] * weight
		total += contribution
		if explain {
			contributions = append(contributions, ScoreTerm{Term: token, Score: contribution})
		}
	}
	if !explain {
		return total, nil
	}
	sort.Slice(contributions, func(i, j int) bool {
		if contributions[i].Score != contributions[j].Score {
			return contributions[i].Score > contributions[j].Score
		}
		return compareNames(contributions[i].Term, contributions[j].Term) < 0
	})
	if len(contributions) > 5 {
		contributions = contributions[:5]
	}
	return total, contributions
}
