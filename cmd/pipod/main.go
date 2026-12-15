// Command pipod runs a coding agent inside an isolated Docker container, one
// persistent container per workspace directory and agent.
package main

import (
	"os"

	"github.com/perk11/pipod/internal/app"
	"github.com/perk11/pipod/internal/entrypoint"
)

func main() {
	os.Exit(entrypoint.Run(app.New, os.Args[1:]))
}
