// Package app is pipod's orchestration: it turns parsed options into the
// sequence of state preparation and runtime operations for each command. Docker, Microsandbox
// and every other process it runs are reached through the fields of App, so
// every flow can be exercised in-process with fake runtimes.
package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"syscall"
	"time"

	"github.com/perk11/pipod/internal/agent"
	"github.com/perk11/pipod/internal/cli"
	"github.com/perk11/pipod/internal/docker"
	"github.com/perk11/pipod/internal/hostenv"
	"github.com/perk11/pipod/internal/layout"
	"github.com/perk11/pipod/internal/microsandbox"
	"github.com/perk11/pipod/internal/state"
)

type App struct {
	Docker   docker.Client
	VM       *microsandbox.Client
	EnsureVM func(context.Context) error
	// DockerAvailable reports whether docker is installed.
	DockerAvailable func() bool

	Stdin io.Reader
	// StdinIsTerminal reports whether someone is at Stdin to answer a
	// question. Otherwise Stdin is the session's input and pipod leaves it alone.
	StdinIsTerminal bool
	// Stdout carries the agent's output and what the user asked pipod itself
	// for (--help, --version). pipod's own progress messages go to Stderr, so
	// they stay out of agent output that is being captured.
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
	// Version identifies this build of pipod.
	Version string

	// GitIdentity returns the host's git identity as seen from a directory.
	GitIdentity func(dir string) []hostenv.GitSetting
	// RunHost executes a command on the host, sending what it prints on stderr
	// to the given writer; nil discards it.
	RunHost func(stderr io.Writer, name string, args ...string) error
	// Sleep pauses between polls; it returns early with an error if ctx ends.
	Sleep func(ctx context.Context, d time.Duration) error
	// IgnoreHangup makes pipod, and every command it starts from then on,
	// ignore SIGHUP.
	IgnoreHangup func()
}

// Interrupted is the cancellation cause of the context passed to Run when a
// signal told pipod to quit. pipod then exits with the status a shell reports
// for a process killed by that signal.
type Interrupted struct {
	Signal syscall.Signal
}

func (i Interrupted) Error() string {
	return "interrupted: " + i.Signal.String()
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
		StdinIsTerminal: isTerminal(os.Stdin),
		Stdout:          os.Stdout,
		Stderr:          os.Stderr,
		Home:            home,
		Workspace:       workspace,
		UID:             os.Getuid(),
		GID:             os.Getgid(),
		TZ:              os.Getenv("TZ"),
		EtcDir:          "/etc",
		Version:         buildVersion(),
		GitIdentity:     hostenv.GitIdentity,
		RunHost: func(stderr io.Writer, name string, args ...string) error {
			cmd := exec.Command(name, args...)
			cmd.Stderr = stderr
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
		IgnoreHangup: func() { signal.Ignore(syscall.SIGHUP) },
	}, nil
}

// NewVM wires the managed Microsandbox runtime into the host environment.
func NewVM() (*App, error) {
	a, err := New()
	if err != nil {
		return nil, err
	}
	dir := microsandbox.RuntimeDir(layout.StateDir(a.Home))
	runner := docker.CLI{Path: filepath.Join(dir, "msb")}
	a.VM = &microsandbox.Client{Runner: runner, Log: a.Stderr}
	a.EnsureVM = func(ctx context.Context) error {
		return microsandbox.Install(ctx, dir, a.Stderr)
	}
	return a, nil
}

// A character device is close enough to a terminal: the ones that aren't,
// like /dev/null, are at end of input, which declines whatever was asked.
func isTerminal(f *os.File) bool {
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

// buildVersion is the version the Go toolchain stamped into the binary from
// version control: a tag or a commit pseudo-version, with "+dirty" appended if
// the checkout had uncommitted changes.
func buildVersion() string {
	info, ok := debug.ReadBuildInfo()
	if !ok || info.Main.Version == "" || info.Main.Version == "(devel)" {
		return "(unknown version)"
	}
	return info.Main.Version
}

func (a *App) program() string {
	if a.VM != nil {
		return "pipod-vm"
	}
	return "pipod"
}

// Run executes pipod with the given arguments (without the program name) and
// returns the process exit code.
func (a *App) Run(ctx context.Context, args []string) int {
	name, usage, parse := a.program(), cli.Usage, cli.Parse
	if a.VM != nil {
		usage, parse = cli.VMUsage, cli.ParseVM
	}
	opts, err := parse(args)
	if err != nil {
		fmt.Fprintf(a.Stderr, "%s: %v\n", name, err)
		fmt.Fprint(a.Stderr, usage)
		return 1
	}
	if opts.Help {
		fmt.Fprint(a.Stdout, usage)
		return 0
	}
	if opts.Version {
		fmt.Fprintf(a.Stdout, "%s %s\n", name, a.Version)
		return 0
	}
	code, err := a.dispatch(ctx, opts)
	if err == nil {
		return code
	}
	// Whatever failed after pipod was told to quit failed because of that.
	if ctx.Err() != nil {
		var interrupted Interrupted
		if errors.As(context.Cause(ctx), &interrupted) {
			return 128 + int(interrupted.Signal)
		}
		return 128 + int(syscall.SIGINT)
	}
	fmt.Fprintf(a.Stderr, "%s: %v\n", name, err)
	var exit *docker.ExitError
	if errors.As(err, &exit) {
		return exit.Code
	}
	return 1
}

func (a *App) dispatch(ctx context.Context, opts cli.Options) (int, error) {
	if a.VM == nil && !a.DockerAvailable() {
		return 0, errors.New("Docker is not installed (or not on PATH). Please install Docker and try again.")
	}
	spec, ok := agent.Lookup(opts.Agent)
	if !ok {
		return 0, fmt.Errorf("unknown agent: %s", opts.Agent)
	}
	// Before anything derives paths from the state directory.
	if err := state.MigrateLegacy(a.Home, a.host()); err != nil {
		return 0, err
	}
	l := layout.New(a.Home, a.Workspace, spec, opts.NoNetwork)
	if a.VM != nil {
		if err := a.EnsureVM(ctx); err != nil {
			return 0, fmt.Errorf("preparing Microsandbox: %w", err)
		}
		return a.runVM(ctx, l, opts)
	}
	switch opts.Command {
	case cli.Stop:
		return a.stop(ctx, l)
	case cli.Update:
		return a.update(ctx, l, opts)
	default:
		return a.session(ctx, l, opts)
	}
}

func (a *App) host() state.Host {
	return state.Host{Out: a.Stderr, UID: a.UID, GID: a.GID, Run: a.RunHost}
}

func (a *App) say(format string, args ...any) {
	fmt.Fprintf(a.Stderr, format+"\n", args...)
}

func (a *App) warn(format string, args ...any) {
	fmt.Fprintf(a.Stderr, a.program()+": "+format+"\n", args...)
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
