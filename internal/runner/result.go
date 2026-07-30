package runner

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const (
	ResultSourceFile     = "file"
	ResultSourceFenced   = "fenced"
	ResultSourceMarkdown = "markdown"
	ResultSourceNone     = "none"
)

type resultItem struct {
	Title  string
	Detail string
}

type resultOption struct {
	Label       string
	Recommended bool
}

type structuredResult struct {
	Summary       string
	Judgments     string
	Acceptance    string
	NextAttention string
	Findings      []resultItem
	Bugs          []resultItem
	BlockedReason string
	Blocked       []resultOption
	Unknown       map[string]json.RawMessage
}

type collectedResult struct {
	Record            SectionsRecord
	Source            string
	StructuredInvalid bool
}

var resultFencePattern = regexp.MustCompile("(?s)```json[ \\t]+result[ \\t]*\\r?\\n(.*?)\\r?\\n```")

func lastResultFence(output string) ([]byte, bool) {
	matches := resultFencePattern.FindAllStringSubmatch(output, -1)
	if len(matches) == 0 {
		return nil, false
	}
	return []byte(matches[len(matches)-1][1]), true
}

func decodeStructuredResult(raw []byte) (structuredResult, []string) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return structuredResult{}, []string{"$: JSON を解釈できません: " + err.Error()}
	}
	if fields == nil {
		return structuredResult{}, []string{"$: オブジェクトでなければなりません"}
	}
	result := structuredResult{Unknown: map[string]json.RawMessage{}}
	diagnostics := []string{}
	decodeString := func(name string, required bool) string {
		value, ok := fields[name]
		if !ok {
			if required {
				diagnostics = append(diagnostics, "$."+name+": 必須です")
			}
			return ""
		}
		var text string
		if err := json.Unmarshal(value, &text); err != nil {
			diagnostics = append(diagnostics, "$."+name+": 文字列でなければなりません")
			return ""
		}
		if required && strings.TrimSpace(text) == "" {
			diagnostics = append(diagnostics, "$."+name+": 空でない文字列でなければなりません")
		}
		return text
	}
	result.Summary = decodeString("summary", true)
	result.Judgments = decodeString("judgments", false)
	result.Acceptance = decodeString("acceptance", false)
	result.NextAttention = decodeString("next_attention", false)
	result.Findings = decodeResultItems(fields, "findings", &diagnostics)
	result.Bugs = decodeResultItems(fields, "bugs", &diagnostics)
	decodeBlocked(fields, &result, &diagnostics)
	known := map[string]bool{
		"summary": true, "judgments": true, "acceptance": true, "next_attention": true,
		"findings": true, "bugs": true, "blocked": true,
	}
	for name, value := range fields {
		if !known[name] {
			result.Unknown[name] = append(json.RawMessage(nil), value...)
		}
	}
	return result, diagnostics
}

func decodeResultItems(fields map[string]json.RawMessage, name string, diagnostics *[]string) []resultItem {
	raw, ok := fields[name]
	if !ok {
		return nil
	}
	var values []json.RawMessage
	if err := json.Unmarshal(raw, &values); err != nil {
		*diagnostics = append(*diagnostics, "$."+name+": 配列でなければなりません")
		return nil
	}
	items := make([]resultItem, 0, len(values))
	for index, value := range values {
		path := fmt.Sprintf("$.%s[%d]", name, index)
		var text string
		if json.Unmarshal(value, &text) == nil {
			items = append(items, resultItem{Title: text})
			continue
		}
		var object map[string]json.RawMessage
		if err := json.Unmarshal(value, &object); err != nil || object == nil {
			*diagnostics = append(*diagnostics, path+": 文字列またはオブジェクトでなければなりません")
			continue
		}
		item := resultItem{}
		for _, field := range []struct {
			name string
			dest *string
		}{{"title", &item.Title}, {"detail", &item.Detail}} {
			if fieldRaw, exists := object[field.name]; exists {
				if err := json.Unmarshal(fieldRaw, field.dest); err != nil {
					*diagnostics = append(*diagnostics, path+"."+field.name+": 文字列でなければなりません")
				}
			}
		}
		items = append(items, item)
	}
	return items
}

func decodeBlocked(fields map[string]json.RawMessage, result *structuredResult, diagnostics *[]string) {
	raw, ok := fields["blocked"]
	if !ok {
		return
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil || object == nil {
		*diagnostics = append(*diagnostics, "$.blocked: オブジェクトでなければなりません")
		return
	}
	if reason, exists := object["reason"]; exists {
		if err := json.Unmarshal(reason, &result.BlockedReason); err != nil {
			*diagnostics = append(*diagnostics, "$.blocked.reason: 文字列でなければなりません")
		}
	} else {
		*diagnostics = append(*diagnostics, "$.blocked.reason: 必須です")
	}
	if options, exists := object["options"]; exists {
		var values []json.RawMessage
		if err := json.Unmarshal(options, &values); err != nil {
			*diagnostics = append(*diagnostics, "$.blocked.options: 配列でなければなりません")
			return
		}
		for index, value := range values {
			path := fmt.Sprintf("$.blocked.options[%d]", index)
			var option map[string]json.RawMessage
			if err := json.Unmarshal(value, &option); err != nil || option == nil {
				*diagnostics = append(*diagnostics, path+": オブジェクトでなければなりません")
				continue
			}
			normalized := resultOption{}
			if label, exists := option["label"]; exists {
				if err := json.Unmarshal(label, &normalized.Label); err != nil {
					*diagnostics = append(*diagnostics, path+".label: 文字列でなければなりません")
				}
			} else {
				*diagnostics = append(*diagnostics, path+".label: 必須です")
			}
			if recommended, exists := option["recommended"]; exists {
				if err := json.Unmarshal(recommended, &normalized.Recommended); err != nil {
					*diagnostics = append(*diagnostics, path+".recommended: boolean でなければなりません")
				}
			}
			result.Blocked = append(result.Blocked, normalized)
		}
	} else {
		*diagnostics = append(*diagnostics, "$.blocked.options: 必須です")
	}
}

func resultItemsText(items []resultItem) string {
	lines := []string{}
	for _, item := range items {
		title := strings.TrimSpace(item.Title)
		detail := strings.TrimSpace(item.Detail)
		switch {
		case title != "" && detail != "":
			lines = append(lines, "- "+title+"\n  "+detail)
		case title != "":
			lines = append(lines, "- "+title)
		case detail != "":
			lines = append(lines, "- "+detail)
		}
	}
	return strings.Join(lines, "\n")
}

func structuredSections(result structuredResult, contract []string) SectionsRecord {
	values := map[string]string{
		"要約":       result.Summary,
		"判断と理由":    result.Judgments,
		"受入条件との対応": result.Acceptance,
		"次への注意":    result.NextAttention,
		"発見した問題":   resultItemsText(result.Findings),
		"発見したバグ":   resultItemsText(result.Bugs),
	}
	blocked := strings.TrimSpace(result.BlockedReason)
	if blocked != "" {
		for _, option := range result.Blocked {
			label := strings.TrimSpace(option.Label)
			if label == "" {
				continue
			}
			if option.Recommended {
				label += " (推奨)"
			}
			blocked += "\n- " + label
		}
	} else {
		blocked = "なし"
	}
	values[blockedSection] = blocked
	sections := newSections()
	missing := []string{}
	for _, name := range contract {
		value, known := values[name]
		if !known {
			missing = append(missing, name)
			continue
		}
		sections.Set(name, value)
	}
	return SectionsRecord{Routed: false, Sections: sections, Missing: missing, Extra: []string{}}
}

func collectResult(workspace, output string, contract []string) collectedResult {
	var raw []byte
	source := ""
	path := filepath.Join(workspace, ".constellation", "result.json")
	if data, err := os.ReadFile(path); err == nil {
		raw, source = data, ResultSourceFile
	} else if data, ok := lastResultFence(output); ok {
		raw, source = data, ResultSourceFenced
	}
	if source != "" {
		result, diagnostics := decodeStructuredResult(raw)
		if len(diagnostics) == 0 {
			return collectedResult{Record: structuredSections(result, contract), Source: source}
		}
		markdown := extractSections(output, contract)
		markdown.Diagnostics = diagnostics
		if len(markdown.Sections.Names()) > 0 {
			return collectedResult{Record: markdown, Source: ResultSourceMarkdown, StructuredInvalid: true}
		}
		return collectedResult{Record: markdown, Source: ResultSourceNone, StructuredInvalid: true}
	}
	markdown := extractSections(output, contract)
	if len(markdown.Sections.Names()) > 0 {
		return collectedResult{Record: markdown, Source: ResultSourceMarkdown}
	}
	return collectedResult{Record: markdown, Source: ResultSourceNone}
}
