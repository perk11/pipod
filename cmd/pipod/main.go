// Command pipod runs a coding agent inside an isolated Docker container, one
// persistent container per workspace directory and agent.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"

	"github.com/perk11/pipod/internal/app"
)

func main() {
	// Ctrl-C reaches docker directly: it shares pipod's foreground process
	// group, or receives the keystroke itself when it owns the terminal.
	// Catching the signal here keeps pipod alive to clean up after docker
	// exits, and the context lets pipod's own waits be interrupted.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	a, err := app.New()
	if err != nil {
		fmt.Fprintf(os.Stderr, "pipod: %v\n", err)
		os.Exit(1)
	}
	os.Exit(a.Run(ctx, os.Args[1:]))
}
