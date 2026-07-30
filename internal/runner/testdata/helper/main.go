// Command helper は runner の e2e で command アダプタから起動される差し替え可能な「モデル CLI」。
// TS 版 e2e が node のワンライナー/スクリプトで用意していた振る舞いを、Go の単一バイナリにまとめたもの。
// 使い方: helper <mode> [run_dir]
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const report = `## 要約
テストの成果物

## 判断と理由
command アダプタで検証した

## 受入条件との対応
満たした

## 次への注意
なし

## 発見した問題
なし

## 発見したバグ
なし

## 詰まり
なし
`

const blocked = `## 要約
途中で止まった

## 詰まり
認証情報が無く API を叩けない。
- 選択肢A: 資格情報を渡してもらう(推奨)
- 選択肢B: モックで進める
`

func main() {
	mode := ""
	if len(os.Args) > 1 {
		mode = os.Args[1]
	}
	runDir := ""
	if len(os.Args) > 2 {
		runDir = os.Args[2]
	}

	switch mode {
	case "report":
		// start が起動完了を待たずに返ることを確かめるための待ち。
		time.Sleep(4 * time.Second)
		os.Stdout.WriteString(report)
	case "blocked":
		os.Stdout.WriteString(blocked)
	case "tree":
		spawnGrandchild(runDir)
		os.Stdout.WriteString("## 要約\n孫を起動した\n")
		forever()
	case "long":
		os.Stdout.WriteString("## 要約\n走行中\n")
		forever()
	case "fail":
		os.Stdout.WriteString("## 要約\n落ちる\n")
		os.Stderr.WriteString("何かがおかしい\n")
		os.Exit(3)
	case "echo":
		raw, _ := io.ReadAll(os.Stdin)
		marker := "初回"
		if strings.Contains(string(raw), "追送の依頼") {
			marker = "追送"
		}
		os.Stdout.WriteString("\n## 要約\n" + marker + "\n\n## 詰まり\nなし\n")
	case "requirefile":
		// 実行中に「そのファイルが存在するか」を確かめる(skill の起動前ネイティブ配置の検証用)。
		// run が終わってから見に行っても撤去済みなので、走っている最中に見るしかない。
		missing := []string{}
		for _, path := range os.Args[2:] {
			if _, err := os.Stat(path); err != nil {
				missing = append(missing, path)
			}
		}
		if len(missing) > 0 {
			fmt.Fprintf(os.Stderr, "missing: %s\n", strings.Join(missing, ", "))
			os.Stdout.WriteString("## 要約\n配置されていない\n\n## 詰まり\nなし\n")
			os.Exit(6)
		}
		os.Stdout.WriteString("## 要約\n配置を確認した\n\n## 詰まり\nなし\n")
	case "quick":
		os.Stdout.WriteString("## 要約\nok\n\n## 詰まり\nなし\n")
	case "result-file":
		dir := filepath.Join(runDir, ".constellation")
		_ = os.MkdirAll(dir, 0o755)
		_ = os.WriteFile(filepath.Join(dir, "result.json"), []byte(`{"summary":"file result"}`), 0o644)
		os.Stdout.WriteString("```json result\n{\"summary\":\"fenced result\"}\n```\n\n## 要約\nmarkdown result\n")
	case "result-fenced":
		os.Stdout.WriteString("```json result\n{\"summary\":\"fenced result\"}\n```\n")
	case "result-invalid":
		os.Stdout.WriteString("```json result\n{\"summary\":7}\n```\n")
	case "result-invalid-markdown":
		os.Stdout.WriteString("```json result\n{\"summary\":7}\n```\n\n## 要約\nmarkdown fallback\n")
	case "args":
		// 受け取った引数をそのまま JSON で返す(引用・エスケープの往復検証用)。
		raw, err := json.Marshal(os.Args[2:])
		if err != nil {
			os.Exit(8)
		}
		os.Stdout.Write(raw)
		os.Stdout.WriteString("\n")
	case "sleep":
		forever()
	default:
		fmt.Fprintf(os.Stderr, "unknown mode: %s\n", mode)
		os.Exit(9)
	}
}

// spawnGrandchild は孫プロセスを起こし、その pid を run ディレクトリへ書く。
// cancel が木ごと止められているかの検査に使う。
func spawnGrandchild(runDir string) {
	self, err := os.Executable()
	if err != nil {
		return
	}
	command := exec.Command(self, "sleep")
	if err := command.Start(); err != nil {
		return
	}
	_ = os.WriteFile(filepath.Join(runDir, "child.pid"), []byte(fmt.Sprint(command.Process.Pid)), 0o644)
}

func forever() {
	for {
		time.Sleep(time.Second)
	}
}
