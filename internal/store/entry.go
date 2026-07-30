package store

import (
	"strings"
	"unicode/utf16"

	"gopkg.in/yaml.v3"
)

// EntryFileName is the per-entry markdown file. Agent Skills compliant
// (docs/contracts/store.md §データ, I-0024): the stored form is the distributed
// form, so entries are kept as `entries/<name>/SKILL.md` and placed verbatim.
// The frontmatter carries Agent Skills' name / description together with this
// store's own keys (kind / scope / inject / tags) as plain `key: value` lines.
const EntryFileName = "SKILL.md"

// entryRelativePath is the `/`-separated path recorded in select manifests.
func entryRelativePath(name string) string {
	return "entries/" + name + "/" + EntryFileName
}

// Entry represents entries/<name>/SKILL.md and its parsed frontmatter.
type Entry struct {
	Name        string
	Kind        string
	Scope       string
	Inject      string
	Tags        []string
	Description string
	Body        string
	Dir         string
	Path        string
}

func parseTags(raw string) []string {
	value := strings.TrimSpace(raw)
	if strings.HasPrefix(value, "[") && strings.HasSuffix(value, "]") {
		value = value[1 : len(value)-1]
	}
	if strings.TrimSpace(value) == "" {
		return []string{}
	}
	var tags []string
	for _, part := range strings.Split(value, ",") {
		if tag := strings.TrimSpace(part); tag != "" {
			tags = append(tags, tag)
		}
	}
	return tags
}

func entryMapping(front string) (*yaml.Node, error) {
	var document yaml.Node
	if err := yaml.Unmarshal([]byte(front), &document); err != nil {
		return nil, err
	}
	if len(document.Content) != 1 || document.Content[0].Kind != yaml.MappingNode {
		return nil, newError("entry", "frontmatter はマッピングである必要があります")
	}
	return document.Content[0], nil
}

func entryMappingValue(mapping *yaml.Node, key string) *yaml.Node {
	for i := len(mapping.Content) - 2; i >= 0; i -= 2 {
		if mapping.Content[i].Kind == yaml.ScalarNode && mapping.Content[i].Value == key {
			return mapping.Content[i+1]
		}
	}
	return nil
}

func entryString(node *yaml.Node) (string, bool) {
	if node == nil || node.Tag == "!!null" {
		return "", true
	}
	if node.Kind != yaml.ScalarNode {
		return "", false
	}
	return node.Value, true
}

func entryTags(node *yaml.Node) ([]string, bool) {
	if node == nil || node.Tag == "!!null" {
		return []string{}, true
	}
	if node.Kind == yaml.ScalarNode {
		return parseTags(node.Value), true
	}
	if node.Kind != yaml.SequenceNode {
		return nil, false
	}
	tags := make([]string, 0, len(node.Content))
	for _, item := range node.Content {
		tag, ok := entryString(item)
		if !ok {
			return nil, false
		}
		if tag != "" {
			tags = append(tags, tag)
		}
	}
	return tags, true
}

func parseLegacyEntryFields(front string) (map[string]string, []string) {
	fields := make(map[string]string)
	for _, line := range strings.Split(front, "\n") {
		separator := strings.IndexByte(line, ':')
		if separator < 0 {
			continue
		}
		fields[strings.TrimSpace(line[:separator])] = strings.TrimSpace(line[separator+1:])
	}
	return fields, parseTags(fields["tags"])
}

// parseEntry uses yaml.v3 for valid frontmatter and retains the previous
// key:value reader only as a fallback for legacy files that are invalid YAML.
// Vocabulary validation belongs to lintStore, as in the TypeScript implementation.
func parseEntry(raw, dir, path string) (Entry, error) {
	normalized := strings.ReplaceAll(raw, "\r\n", "\n")
	if !strings.HasPrefix(normalized, "---\n") {
		return Entry{}, newError("entry", "frontmatter を解析できません: "+path)
	}
	rest := normalized[len("---\n"):]
	end := strings.Index(rest, "\n---")
	if end < 0 {
		return Entry{}, newError("entry", "frontmatter を解析できません: "+path)
	}
	after := rest[end+len("\n---"):]
	if after != "" && !strings.HasPrefix(after, "\n") {
		return Entry{}, newError("entry", "frontmatter を解析できません: "+path)
	}
	if strings.HasPrefix(after, "\n") {
		after = after[1:]
	}

	front := rest[:end]
	mapping, yamlErr := entryMapping(front)
	if yamlErr != nil {
		fields, tags := parseLegacyEntryFields(front)
		return Entry{
			Name:        fields["name"],
			Kind:        fields["kind"],
			Scope:       fields["scope"],
			Inject:      fields["inject"],
			Tags:        tags,
			Description: fields["description"],
			Body:        strings.TrimSpace(after),
			Dir:         dir,
			Path:        path,
		}, nil
	}
	name, nameOK := entryString(entryMappingValue(mapping, "name"))
	kind, kindOK := entryString(entryMappingValue(mapping, "kind"))
	scope, scopeOK := entryString(entryMappingValue(mapping, "scope"))
	inject, injectOK := entryString(entryMappingValue(mapping, "inject"))
	description, descriptionOK := entryString(entryMappingValue(mapping, "description"))
	tags, tagsOK := entryTags(entryMappingValue(mapping, "tags"))
	if !nameOK || !kindOK || !scopeOK || !injectOK || !descriptionOK || !tagsOK {
		return Entry{}, newError("entry", "frontmatter を解析できません: "+path)
	}
	return Entry{
		Name:        name,
		Kind:        kind,
		Scope:       scope,
		Inject:      inject,
		Tags:        tags,
		Description: description,
		Body:        strings.TrimSpace(after),
		Dir:         dir,
		Path:        path,
	}, nil
}

// compareNames implements JavaScript's locale-independent < comparison. JS
// compares UTF-16 code units, so using Go's UTF-8 string comparison would differ
// for a small set of non-BMP names.
func compareNames(a, b string) int {
	left := utf16.Encode([]rune(a))
	right := utf16.Encode([]rune(b))
	for i := 0; i < len(left) && i < len(right); i++ {
		if left[i] < right[i] {
			return -1
		}
		if left[i] > right[i] {
			return 1
		}
	}
	switch {
	case len(left) < len(right):
		return -1
	case len(left) > len(right):
		return 1
	default:
		return 0
	}
}
