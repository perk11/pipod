// Command pipod runs a coding agent inside an isolated Docker container, one
// persistent container per workspace directory and agent.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/perk11/pipod/internal/app"
)

func main() {
	// The signals that end a session are caught so that pipod is still there
	// to stop the container afterwards. Cancelling the context is how they
	// take effect: it stops whatever docker command is running and keeps
	// pipod from going on to the next step.
	ctx, cancel := context.WithCancelCause(context.Background())
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGHUP, syscall.SIGTERM)
	go func() {
		sig := <-signals
		// A second Ctrl-C kills pipod outright. The other two stay caught,
		// so that repeats of them don't cut the cleanup short.
		signal.Reset(os.Interrupt)
		cancel(app.Interrupted{Signal: sig.(syscall.Signal)})
	}()

	a, err := app.New()
	if err != nil {
		fmt.Fprintf(os.Stderr, "pipod: %v\n", err)
		os.Exit(1)
	}
	os.Exit(a.Run(ctx, os.Args[1:]))
}
