// Command cst は conductor(constellation)の CLI。
// ドメイン横断の読み(inbox / status / metrics / show)・書き(reconcile / 承認動詞 / 収穫分流)と
// operator 用の MCP シムを提供する。詳細は docs/contracts/constellation.md。
package main

import (
	"os"

	"constellation/internal/constellation"
)

func main() {
	os.Exit(constellation.RunCLI(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}
