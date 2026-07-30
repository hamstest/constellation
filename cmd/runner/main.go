// Command runner はエージェント実行装置(C2)の CLI。
package main

import (
	"os"

	"constellation/internal/runner"
)

func main() {
	os.Exit(runner.RunCLI(os.Args[1:], runner.IO{Stdout: os.Stdout, Stderr: os.Stderr}))
}
