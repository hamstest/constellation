// Command helper は cst の e2e で command アダプタから起動される差し替え可能な「モデル」。
// 実モデル CLI は起動せず、workspace への書き込みと出力契約セクションの生成だけを行う
// (internal/runner/testdata/helper と同じ流儀)。
// 使い方: helper <mode> [workspace]
package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const report = `## 要約
worked.txt を追加した

## 判断と理由
最小の変更で受入条件を満たす

## 受入条件との対応
worked.txt が存在すること: 満たした

## 次への注意
なし

## 発見した問題
- ログ出力が重複している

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
	workspace := ""
	if len(os.Args) > 2 {
		workspace = os.Args[2]
	}
	// 入力(合成済み契約)を読む。review-cycle は diff からラウンドを判定する。
	input, _ := io.ReadAll(os.Stdin)

	switch mode {
	case "work":
		if workspace == "" {
			workspace, _ = os.Getwd()
		}
		if err := os.WriteFile(filepath.Join(workspace, "worked.txt"), []byte("worked\n"), 0o644); err != nil {
			fmt.Fprintf(os.Stderr, "workspace へ書けません: %v\n", err)
			os.Exit(1)
		}
		os.Stdout.WriteString(report)
	case "cycle":
		if workspace == "" {
			workspace, _ = os.Getwd()
		}
		content := "v1\n"
		if strings.Contains(string(input), "agent review 修正依頼") {
			content = "v2\n"
		}
		if err := os.WriteFile(filepath.Join(workspace, "worked.txt"), []byte(content), 0o644); err != nil {
			fmt.Fprintf(os.Stderr, "workspace へ書けません: %v\n", err)
			os.Exit(1)
		}
		os.Stdout.WriteString(report)
	case "review-pass":
		os.Stdout.WriteString("```json result\n" +
			`{"verdict":"pass","summary":"受入条件と実装は整合している","findings":[]}` + "\n```\n")
	case "review-cycle":
		if strings.Contains(string(input), "+v2") {
			os.Stdout.WriteString("```json result\n" +
				`{"verdict":"pass","summary":"指摘は修正された","findings":[]}` + "\n```\n")
		} else {
			os.Stdout.WriteString("```json result\n" +
				`{"verdict":"needs_fix","summary":"修正が必要","findings":[{"title":"値を更新する","detail":"worked.txt を v2 にする"}]}` +
				"\n```\n")
		}
	case "blocked":
		os.Stdout.WriteString(blocked)
	case "quiet":
		os.Stdout.WriteString("## 要約\n何もしなかった\n\n## 詰まり\nなし\n")
	default:
		fmt.Fprintf(os.Stderr, "unknown mode: %s\n", mode)
		os.Exit(9)
	}
}
