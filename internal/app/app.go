// Package app is pipod's orchestration: it turns parsed options into the
// sequence of state preparation and Docker operations for each command. All
// contact with the outside world goes through the fields of App, so every flow
// can be exercised in-process with a fake Docker.
package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"time"

	"github.com/perk11/pipod/internal/agent"
	"github.com/perk11/pipod/internal/cli"
	"github.com/perk11/pipod/internal/docker"
	"github.com/perk11/pipod/internal/hostenv"
	"github.com/perk11/pipod/internal/layout"
	"github.com/perk11/pipod/internal/state"
)

type App struct {
	Docker docker.Client
	// DockerAvailable reports whether docker is installed.
	DockerAvailable func() bool

	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer

	Home string
	// Workspace is the directory pipod was invoked from.
	Workspace string
	UID       int
	GID       int
	// TZ is the host's $TZ; EtcDir is where localtime and timezone are looked up.
	TZ     string
	EtcDir string

	// GitIdentity returns the host's git identity as seen from a directory.
	GitIdentity func(dir string) []hostenv.GitSetting
	// RunHost executes a command on the host.
	RunHost func(name string, args ...string) error
	// Sleep pauses between polls; it returns early with an error if ctx ends.
	Sleep func(ctx context.Context, d time.Duration) error
}

// New returns an App wired to the real host.
func New() (*App, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	workspace, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	runner := docker.CLI{}
	return &App{
		Docker:          docker.Client{Runner: runner},
		DockerAvailable: runner.Available,
		Stdin:           os.Stdin,
		Stdout:          os.Stdout,
		Stderr:          os.Stderr,
		Home:            home,
		Workspace:       workspace,
		UID:             os.Getuid(),
		GID:             os.Getgid(),
		TZ:              os.Getenv("TZ"),
		EtcDir:          "/etc",
		GitIdentity:     hostenv.GitIdentity,
		RunHost: func(name string, args ...string) error {
			cmd := exec.Command(name, args...)
			cmd.Stderr = os.Stderr
			return cmd.Run()
		},
		Sleep: func(ctx context.Context, d time.Duration) error {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(d):
				return nil
			}
		},
	}, nil
}

// Run executes pipod with the given arguments (without the program name) and
// returns the process exit code.
func (a *App) Run(ctx context.Context, args []string) int {
	opts, err := cli.Parse(args)
	if err != nil {
		fmt.Fprintf(a.Stderr, "pipod: %v\n", err)
		fmt.Fprint(a.Stderr, cli.Usage)
		return 1
	}
	if opts.Help {
		fmt.Fprint(a.Stdout, cli.Usage)
		return 0
	}
	code, err := a.dispatch(ctx, opts)
	if err == nil {
		return code
	}
	if errors.Is(err, context.Canceled) {
		return 130
	}
	fmt.Fprintf(a.Stderr, "pipod: %v\n", err)
	var exit *docker.ExitError
	if errors.As(err, &exit) {
		return exit.Code
	}
	return 1
}

func (a *App) dispatch(ctx context.Context, opts cli.Options) (int, error) {
	if !a.DockerAvailable() {
		return 0, errors.New("Docker is not installed (or not on PATH). Please install Docker and try again.")
	}
	spec, ok := agent.Lookup(opts.Agent)
	if !ok {
		return 0, fmt.Errorf("unknown agent: %s", opts.Agent)
	}
	// Before anything derives paths from the state directory.
	if err := state.MigrateLegacy(a.Home, a.Stdout); err != nil {
		return 0, err
	}
	l := layout.New(a.Home, a.Workspace, spec, opts.NoNetwork)
	switch opts.Command {
	case cli.Stop:
		return a.stop(l)
	case cli.Update:
		return a.update(l, opts)
	default:
		return a.session(ctx, l, opts)
	}
}

func (a *App) say(format string, args ...any) {
	fmt.Fprintf(a.Stdout, format+"\n", args...)
}

func (a *App) warn(format string, args ...any) {
	fmt.Fprintf(a.Stderr, "pipod: "+format+"\n", args...)
}

func (a *App) stdio() docker.Stdio {
	return docker.Stdio{In: a.Stdin, Out: a.Stdout, Err: a.Stderr}
}

// exitCode turns the result of running a command in the container into pipod's
// own exit code: the command's status, whatever it was.
func exitCode(err error) (int, error) {
	var exit *docker.ExitError
	switch {
	case err == nil:
		return 0, nil
	case errors.As(err, &exit):
		return exit.Code, nil
	default:
		return 0, err
	}
}
