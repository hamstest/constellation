// Command notify は serve の通知(config の notify_command)の受け口を検証するための最小コマンド。
// 引数 1 つ(inbox 項目の要約 JSON)を環境変数 CST_NOTIFY_FILE のファイルへ 1 行追記するだけ。
package main

import "os"

func main() {
	path := os.Getenv("CST_NOTIFY_FILE")
	if path == "" || len(os.Args) < 2 {
		return
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		os.Exit(1)
	}
	defer file.Close()
	if _, err := file.WriteString(os.Args[1] + "\n"); err != nil {
		os.Exit(1)
	}
}
