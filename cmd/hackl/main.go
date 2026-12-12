// Command hackl is the local-first AI coding agent.
package main

import (
	"os"

	"github.com/computor-org/hackl/internal/cli"
)

func main() { os.Exit(cli.Main(os.Args[1:])) }
