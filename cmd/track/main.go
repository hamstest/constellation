package main

import (
	"os"

	"constellation/internal/tracker"
)

func main() { os.Exit(tracker.RunCLI(os.Args[1:], os.Stdin, os.Stdout, os.Stderr)) }
