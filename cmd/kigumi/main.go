// Command kigumi is the kigumi core CLI.
package main

import (
	"fmt"
	"io"
	"os"
)

// version is set at build time via -ldflags "-X main.version=...".
var version = "dev"

const usage = `usage: kigumi <command>

commands:
  run             start the core
  validate        validate configuration
  plugins list    list plugins
  plugins health  show plugin health
  version         print version
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	switch args[0] {
	case "version":
		fmt.Fprintf(stdout, "kigumi %s\n", version)
		return 0
	case "run", "validate":
		return notImplemented(stderr)
	case "plugins":
		if len(args) > 1 && (args[1] == "list" || args[1] == "health") {
			return notImplemented(stderr)
		}
	}
	fmt.Fprint(stderr, usage)
	return 2
}

func notImplemented(stderr io.Writer) int {
	fmt.Fprintln(stderr, "not implemented")
	return 1
}
