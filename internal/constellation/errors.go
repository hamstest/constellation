package constellation

import (
	"fmt"
	"sort"
	"strings"
)

// Error は終了コード付きのエラー。0 = 成功 / 1 = エラー / 2 = 保留(前提不成立の拒否)。
// ドメイン関数または中継した runner の終了コードはそのまま持ち上げる。
type Error struct {
	Kind string
	Msg  string
	Exit int
}

func (e *Error) Error() string { return e.Msg }

func newError(kind, format string, args ...any) *Error {
	return &Error{Kind: kind, Msg: fmt.Sprintf(format, args...), Exit: 1}
}

func newExitError(kind string, exit int, format string, args ...any) *Error {
	return &Error{Kind: kind, Msg: fmt.Sprintf(format, args...), Exit: exit}
}

func sortStrings(values []string) { sort.Strings(values) }

func containsString(values []string, value string) bool {
	for _, item := range values {
		if item == value {
			return true
		}
	}
	return false
}

// firstLine は複数行テキストの見出し行(表示用)。
func firstLine(text string) string {
	for _, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

// truncate は表示用に文字数(rune)で切り詰める。
func truncate(text string, limit int) string {
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit]) + "…"
}
