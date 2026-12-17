// Command rodent is a userspace network emulator for agent workflows.
package main

import (
	"os"

	"github.com/crqch/rodent/internal/cli"
)

func main() {
	os.Exit(cli.Run(os.Args[1:], os.Stdout, os.Stderr, nil))
}
