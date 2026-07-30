// Package runner はエージェント実行装置(C2)の実装。
// 契約は docs/contracts/runner.md、部分設計は design-c2.md。
// 依存は store への一方向ソフト依存(`know` バイナリの exec)のみで、
// 他コンポーネントのパッケージを import しない。
package runner

import "fmt"

// Error は runner の全エラー。exit=2 は「保留」(前提不成立の拒否)を表しエラー(1)と区別する。
type Error struct {
	Kind string
	Msg  string
	Exit int
	Err  error
}

func (e *Error) Error() string { return e.Msg }

func (e *Error) Unwrap() error { return e.Err }

func newError(kind, format string, args ...any) *Error {
	return &Error{Kind: kind, Msg: fmt.Sprintf(format, args...), Exit: 1}
}

// newHoldError は保留(exit 2)のエラーを作る。
func newHoldError(kind, format string, args ...any) *Error {
	return &Error{Kind: kind, Msg: fmt.Sprintf(format, args...), Exit: 2}
}

const outputTailBytes = 8 * 1024

// outputTail は外部コマンドの出力を末尾 8KB に切り詰める。
func outputTail(text string) string {
	trimmed := trimRightSpace(text)
	if len(trimmed) <= outputTailBytes {
		return trimmed
	}
	return trimmed[len(trimmed)-outputTailBytes:]
}
