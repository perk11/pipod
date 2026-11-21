// Package docker is a typed client for the handful of Docker operations pipod
// needs. It drives the docker CLI rather than the Engine API: that keeps pipod
// dependency-free and makes it honor the user's contexts, credential helpers,
// and CLI plugins exactly as their own `docker` invocations do.
package docker

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"syscall"
)

// Stdio is what a docker process is attached to. Nil fields are discarded
// (or, for In, read as empty).
type Stdio struct {
	In  io.Reader
	Out io.Writer
	Err io.Writer
}

// Runner executes docker with the given arguments. It is the single seam
// between pipod and the outside world's Docker, so tests substitute a fake.
//
// When ctx ends, a docker process that is still running is told to terminate,
// and none is started afterwards.
type Runner interface {
	// Output runs docker to completion and returns its stdout. If docker
	// fails, the *ExitError holds what it printed on stderr.
	Output(ctx context.Context, args ...string) ([]byte, error)
	// Run runs docker to completion attached to stdio. A non-zero exit is
	// reported as *ExitError.
	Run(ctx context.Context, stdio Stdio, args ...string) error
	// Start launches docker and returns without waiting for it.
	Start(args ...string) error
}

// ExitError reports that docker ran and exited with a non-zero status.
type ExitError struct {
	// Code is docker's exit status, or 128 plus the signal number if a signal
	// killed it, as a shell would report it.
	Code int
	// Stderr is what docker printed on stderr, if the user wasn't shown it.
	Stderr string
}

func (e *ExitError) Error() string {
	if msg := strings.TrimSpace(e.Stderr); msg != "" {
		return msg
	}
	return fmt.Sprintf("exit status %d", e.Code)
}

// CLI is the Runner backed by the real docker executable.
type CLI struct {
	// Path is the docker executable; empty means "docker" from PATH.
	Path string
}

func (c CLI) path() string {
	if c.Path != "" {
		return c.Path
	}
	return "docker"
}

// Available reports whether the docker executable can be found.
func (c CLI) Available() bool {
	_, err := exec.LookPath(c.path())
	return err == nil
}

func (c CLI) command(ctx context.Context, args []string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, c.path(), args...)
	// Not the default SIGKILL: docker must get to restore the terminal.
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	return cmd
}

func (c CLI) Output(ctx context.Context, args ...string) ([]byte, error) {
	var out, stderr bytes.Buffer
	cmd := c.command(ctx, args)
	cmd.Stdout, cmd.Stderr = &out, &stderr
	err := convertExit(cmd.Run())
	var exit *ExitError
	if errors.As(err, &exit) {
		exit.Stderr = stderr.String()
	}
	return out.Bytes(), err
}

// When stdio holds *os.File values the child inherits those descriptors
// directly, which is what lets `docker exec -it` take over the terminal.
func (c CLI) Run(ctx context.Context, stdio Stdio, args ...string) error {
	cmd := c.command(ctx, args)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdio.In, stdio.Out, stdio.Err
	return convertExit(cmd.Run())
}

func (c CLI) Start(args ...string) error {
	cmd := exec.Command(c.path(), args...)
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

func convertExit(err error) error {
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		return err
	}
	code := exit.ExitCode()
	if status, ok := exit.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		code = 128 + int(status.Signal())
	}
	return &ExitError{Code: code}
}
