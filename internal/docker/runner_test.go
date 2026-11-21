package docker_test

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"testing"
	"time"

	"github.com/perk11/pipod/internal/docker"
)

// sh stands in for docker: CLI only needs an executable to run.
func shell(t *testing.T) docker.CLI {
	t.Helper()
	path, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("sh is needed to stand in for docker")
	}
	return docker.CLI{Path: path}
}

func exitCodeOf(t *testing.T, err error) int {
	t.Helper()
	var exit *docker.ExitError
	if !errors.As(err, &exit) {
		t.Fatalf("err = %v, want an *ExitError", err)
	}
	return exit.Code
}

func TestExitStatus(t *testing.T) {
	sh := shell(t)
	if err := sh.Run(ctx, docker.Stdio{}, "-c", "exit 0"); err != nil {
		t.Errorf("exit 0: %v", err)
	}
	if got := exitCodeOf(t, sh.Run(ctx, docker.Stdio{}, "-c", "exit 42")); got != 42 {
		t.Errorf("exit 42: code = %d", got)
	}
	// Killed by a signal: the status a shell would report, not -1.
	for sig, want := range map[string]int{"HUP": 129, "KILL": 137, "TERM": 143} {
		if got := exitCodeOf(t, sh.Run(ctx, docker.Stdio{}, "-c", "kill -"+sig+" $$")); got != want {
			t.Errorf("killed by SIG%s: code = %d, want %d", sig, got, want)
		}
	}
}

func TestOutputKeepsStderrForTheError(t *testing.T) {
	sh := shell(t)
	out, err := sh.Output(ctx, "-c", "echo result; echo 'it broke' >&2; exit 3")
	var exit *docker.ExitError
	if !errors.As(err, &exit) || exit.Code != 3 || exit.Stderr != "it broke\n" || exit.Error() != "it broke" {
		t.Errorf("err = %#v", err)
	}
	if string(out) != "result\n" {
		t.Errorf("stdout = %q", out)
	}
}

func TestRunFeedsStdin(t *testing.T) {
	var out bytes.Buffer
	err := shell(t).Run(ctx, docker.Stdio{In: bytes.NewReader([]byte("FROM scratch\n")), Out: &out}, "-c", "cat")
	if err != nil || out.String() != "FROM scratch\n" {
		t.Errorf("out = %q, err = %v", out.String(), err)
	}
}

func TestCancellationTerminatesTheCommand(t *testing.T) {
	sh := shell(t)
	for name, run := range map[string]func(context.Context) error{
		"Run":    func(ctx context.Context) error { return sh.Run(ctx, docker.Stdio{}, "-c", "exec sleep 30") },
		"Output": func(ctx context.Context) error { _, err := sh.Output(ctx, "-c", "exec sleep 30"); return err },
	} {
		ctx, cancel := context.WithCancel(context.Background())
		time.AfterFunc(50*time.Millisecond, cancel)
		start := time.Now()
		err := run(ctx)
		// SIGTERM, not SIGKILL: docker gets the chance to restore the terminal.
		if got := exitCodeOf(t, err); got != 143 {
			t.Errorf("%s: code = %d, want 143", name, got)
		}
		if elapsed := time.Since(start); elapsed > 10*time.Second {
			t.Errorf("%s: took %v to stop", name, elapsed)
		}
	}

	done, cancel := context.WithCancel(context.Background())
	cancel()
	if err := sh.Run(done, docker.Stdio{}, "-c", "exit 0"); !errors.Is(err, context.Canceled) {
		t.Errorf("a command was started after the context ended: err = %v", err)
	}
}
