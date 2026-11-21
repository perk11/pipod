// Package docker is a typed client for the handful of Docker operations pipod
// needs. It drives the docker CLI rather than the Engine API: that keeps pipod
// dependency-free and makes it honor the user's contexts, credential helpers,
// and CLI plugins exactly as their own `docker` invocations do.
package docker

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os/exec"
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
type Runner interface {
	// Output runs docker to completion and returns its stdout; stderr is discarded.
	Output(args ...string) ([]byte, error)
	// Run runs docker to completion attached to stdio. A non-zero exit is
	// reported as *ExitError.
	Run(stdio Stdio, args ...string) error
	// Start launches docker and returns without waiting for it.
	Start(args ...string) error
}

// ExitError reports that docker ran and exited with a non-zero status.
type ExitError struct {
	Code int
}

func (e *ExitError) Error() string {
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

func (c CLI) Output(args ...string) ([]byte, error) {
	var out bytes.Buffer
	err := c.Run(Stdio{Out: &out}, args...)
	return out.Bytes(), err
}

// When stdio holds *os.File values the child inherits those descriptors
// directly, which is what lets `docker exec -it` take over the terminal.
func (c CLI) Run(stdio Stdio, args ...string) error {
	cmd := exec.Command(c.path(), args...)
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
	if errors.As(err, &exit) {
		return &ExitError{Code: exit.ExitCode()}
	}
	return err
}
