package store

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"
)

var validKinds = map[string]bool{
	"context":  true,
	"skill":    true,
	"policy":   true,
	"template": true,
}

var validInjects = map[string]bool{
	"":       true,
	"always": true,
}

var projectScope = regexp.MustCompile(`^project:.+$`)

func retiredInjectMessage(name, inject string) string {
	return fmt.Sprintf("%s: inject=%s は使用できません。inject を省略して検索プールとして扱ってください",
		name, inject)
}

var (
	agentSkillName = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	xmlTag         = regexp.MustCompile(`<[^>]+>`)
)

func lintStore(storePath string) ([]string, error) {
	lintErrors, _, err := lintStoreReport(storePath)
	return lintErrors, err
}

func lintStoreReport(storePath string) ([]string, []string, error) {
	entriesDir := filepath.Join(storePath, "entries")
	dirents, err := os.ReadDir(entriesDir)
	if errors.Is(err, os.ErrNotExist) {
		return []string{"entries ディレクトリがありません: " + entriesDir}, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	var dirNames []string
	for _, dirent := range dirents {
		if dirent.IsDir() {
			dirNames = append(dirNames, dirent.Name())
		}
	}
	sort.Slice(dirNames, func(i, j int) bool { return compareNames(dirNames[i], dirNames[j]) < 0 })

	var lintErrors []string
	var warnings []string
	seen := make(map[string]string)
	for _, dirName := range dirNames {
		dir := filepath.Join(entriesDir, dirName)
		raw, readErr := os.ReadFile(filepath.Join(dir, EntryFileName))
		if readErr != nil {
			lintErrors = append(lintErrors, dirName+": "+EntryFileName+" がありません")
			continue
		}
		entry, parseErr := parseEntry(string(raw), dir, entryRelativePath(dirName))
		if parseErr != nil {
			var storeErr *Error
			if errors.As(parseErr, &storeErr) {
				lintErrors = append(lintErrors, storeErr.Error())
			} else {
				lintErrors = append(lintErrors, dirName+": frontmatter を解析できません")
			}
			continue
		}

		if entry.Name == "" {
			lintErrors = append(lintErrors, dirName+": name が空です")
		} else {
			if !agentSkillName.MatchString(entry.Name) {
				lintErrors = append(lintErrors, fmt.Sprintf("%s: name must use lowercase alphanumerics and hyphens only (%s)", dirName, entry.Name))
			}
			if len(entry.Name) > 64 {
				lintErrors = append(lintErrors, fmt.Sprintf("%s: name must be at most 64 characters", dirName))
			}
			lowerName := strings.ToLower(entry.Name)
			if strings.Contains(lowerName, "anthropic") || strings.Contains(lowerName, "claude") {
				lintErrors = append(lintErrors, fmt.Sprintf("%s: name must not contain anthropic or claude", dirName))
			}
			if entry.Name != dirName {
				lintErrors = append(lintErrors, fmt.Sprintf("%s: name(%s) がディレクトリ名と一致しません", dirName, entry.Name))
			}
		}
		if !validKinds[entry.Kind] {
			lintErrors = append(lintErrors, fmt.Sprintf("%s: kind が不正です(%s)", dirName, emptyLabel(entry.Kind)))
		}
		if entry.Scope != "global" && !projectScope.MatchString(entry.Scope) {
			lintErrors = append(lintErrors, fmt.Sprintf("%s: scope が不正です(%s)", dirName, emptyLabel(entry.Scope)))
		}
		if entry.Inject == "hint" || entry.Inject == "on-demand" {
			lintErrors = append(lintErrors, retiredInjectMessage(dirName, entry.Inject))
		} else if !validInjects[entry.Inject] {
			lintErrors = append(lintErrors, fmt.Sprintf("%s: inject が不正です(%s)", dirName, emptyLabel(entry.Inject)))
		}
		if strings.TrimSpace(entry.Description) == "" {
			lintErrors = append(lintErrors, dirName+": description が空です")
		}
		if utf8.RuneCountInString(entry.Description) > 1024 {
			lintErrors = append(lintErrors, fmt.Sprintf("%s: description must be at most 1024 characters", dirName))
		}
		if xmlTag.MatchString(entry.Description) {
			lintErrors = append(lintErrors, fmt.Sprintf("%s: description must not contain XML tags", dirName))
		}
		if bodyLineCount(entry.Body) > 500 {
			warnings = append(warnings, fmt.Sprintf("%s: body should be at most 500 lines", dirName))
		}
		if entry.Name != "" {
			if duplicate, ok := seen[entry.Name]; ok {
				lintErrors = append(lintErrors, fmt.Sprintf("%s: name(%s) が %s と重複しています", dirName, entry.Name, duplicate))
			} else {
				seen[entry.Name] = dirName
			}
		}
	}
	return lintErrors, warnings, nil
}

func bodyLineCount(body string) int {
	if body == "" {
		return 0
	}
	return strings.Count(body, "\n") + 1
}

func emptyLabel(value string) string {
	if value == "" {
		return "(空)"
	}
	return value
}
