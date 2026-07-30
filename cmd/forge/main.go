// Command forge manages Changes / reviews / submit inside a
// git repository. See docs/contracts/forge.md.
package main

import (
	"os"

	"constellation/internal/forge"
)

func main() {
	os.Exit(forge.RunCLI(os.Args[1:], os.Stdout, os.Stderr))
}
