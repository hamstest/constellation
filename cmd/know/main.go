package main

import (
	"os"

	"constellation/internal/store"
)

func main() {
	os.Exit(store.RunCLI(os.Args[1:], os.Stdout, os.Stderr, os.Stdin))
}
