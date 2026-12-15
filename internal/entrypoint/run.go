// Package entrypoint wires process signals into both pipod commands.
package entrypoint

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/perk11/pipod/internal/app"
)

func Run(newApp func() (*app.App, error), args []string) int {
	// The signals that end a session are caught so that pipod is still there
	// to stop the container afterwards. Cancelling the context is how they
	// take effect: it stops whatever runtime command is running and keeps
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

	a, err := newApp()
	if err != nil {
		fmt.Fprintf(os.Stderr, "pipod: %v\n", err)
		return 1
	}
	return a.Run(ctx, args)
}
