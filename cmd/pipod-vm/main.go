// Command pipod-vm runs coding agents inside local Microsandbox VMs.
package main

import (
	"os"

	"github.com/perk11/pipod/internal/app"
	"github.com/perk11/pipod/internal/entrypoint"
)

func main() {
	os.Exit(entrypoint.Run(app.NewVM, os.Args[1:]))
}
