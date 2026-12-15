// Package dockertest provides an in-memory docker.Runner that records every
// invocation and simulates the one container and the networks pipod works with.
package dockertest

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
	"sync"

	"github.com/perk11/pipod/internal/docker"
)

type Fake struct {
	// Container is the simulated container; nil means it doesn't exist. Lifecycle
	// commands (run, start, unpause, kill, rm) update it.
	Container *docker.Container
	// Processes is how many processes `docker top` reports.
	Processes int
	// Networks are the simulated networks by name.
	Networks map[string]docker.Network
	// NetworkGateway is the gateway given to networks created through the fake.
	NetworkGateway string

	// Exec decides the exit status of `docker exec`; cmd is the command run
	// inside the container. Nil means every exec succeeds.
	Exec func(cmd []string, stdio docker.Stdio) int
	// Fail maps a docker subcommand to the exit status it should fail with,
	// and FailStderr is what such a failure prints on stderr.
	Fail       map[string]int
	FailStderr string
	// Before, if set, runs ahead of every invocation, so tests can observe the
	// moment of a call or change the simulated state over time.
	Before func(f *Fake, args []string)

	// Dockerfile is what the last `docker build` read from stdin.
	Dockerfile []byte

	mu    sync.Mutex
	calls [][]string
}

var _ docker.Runner = (*Fake)(nil)

// Calls returns the argument lists of every docker invocation whose first
// argument is sub, in order. An empty sub returns all invocations.
func (f *Fake) Calls(sub string) [][]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var matched [][]string
	for _, c := range f.calls {
		if sub == "" || c[0] == sub {
			matched = append(matched, c)
		}
	}
	return matched
}

// ExecCalls returns the commands run inside the container, i.e. the arguments
// of each `docker exec` after the container name, along with the flags before it.
func (f *Fake) ExecCalls() []ExecCall {
	var calls []ExecCall
	for _, c := range f.Calls("exec") {
		flags, name, cmd := splitExec(c[1:])
		calls = append(calls, ExecCall{Flags: flags, Container: name, Cmd: cmd})
	}
	return calls
}

type ExecCall struct {
	Flags     []string
	Container string
	Cmd       []string
}

func splitExec(args []string) (flags []string, name string, cmd []string) {
	i := 0
	for i < len(args) && strings.HasPrefix(args[i], "-") {
		i++
	}
	if i >= len(args) {
		return args, "", nil
	}
	return args[:i], args[i], args[i+1:]
}

func (f *Fake) Output(ctx context.Context, args ...string) ([]byte, error) {
	var out strings.Builder
	err := f.Run(ctx, docker.Stdio{Out: &out}, args...)
	return []byte(out.String()), err
}

func (f *Fake) Start(args ...string) error {
	return f.Run(context.Background(), docker.Stdio{}, args...)
}

// Like the real runner, Run starts nothing once ctx has ended, and a command
// during which ctx ends (in Before) fails with the context's error.
func (f *Fake) Run(ctx context.Context, stdio docker.Stdio, args ...string) error {
	if len(args) == 0 {
		return errors.New("docker called with no arguments")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	f.mu.Lock()
	f.calls = append(f.calls, slices.Clone(args))
	f.mu.Unlock()

	if f.Before != nil {
		f.Before(f, args)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if code, ok := f.Fail[args[0]]; ok {
		return &docker.ExitError{Code: code, Stderr: f.FailStderr}
	}
	out := stdio.Out
	if out == nil {
		out = io.Discard
	}
	switch args[0] {
	case "inspect":
		return f.inspect(out, args[len(args)-1])
	case "top":
		return f.top(out)
	case "image":
		if args[1] == "inspect" {
			_, err := io.WriteString(out, "sha256:"+strings.Repeat("a", 64)+"\n")
			return err
		}
	case "save":
		_, err := io.WriteString(out, "test image archive")
		return err
	case "build":
		f.Dockerfile = nil
		if stdio.In != nil {
			f.Dockerfile, _ = io.ReadAll(stdio.In)
		}
	case "run":
		f.create(args[1:])
	case "start", "unpause":
		if f.Container == nil {
			return &docker.ExitError{Code: 1}
		}
		f.Container.Status = docker.StatusRunning
	case "kill":
		if f.Container == nil {
			return &docker.ExitError{Code: 1}
		}
		f.Container.Status = docker.StatusExited
	case "rm":
		f.Container = nil
	case "exec":
		if f.Exec != nil {
			_, _, cmd := splitExec(args[1:])
			if code := f.Exec(cmd, stdio); code != 0 {
				return &docker.ExitError{Code: code}
			}
		}
	case "network":
		return f.network(out, args[1:])
	}
	return nil
}

func (f *Fake) inspect(out io.Writer, name string) error {
	if f.Container == nil {
		return &docker.ExitError{Code: 1, Stderr: "Error response from daemon: No such container: " + name}
	}
	type mount struct{ Source, Destination string }
	mounts := []mount{}
	for _, b := range f.Container.Mounts {
		mounts = append(mounts, mount{b.Source, b.Dest})
	}
	return json.NewEncoder(out).Encode([]map[string]any{{
		"State":      map[string]any{"Status": f.Container.Status},
		"HostConfig": map[string]any{"Init": f.Container.Init},
		"Mounts":     mounts,
	}})
}

func (f *Fake) top(out io.Writer) error {
	if f.Container == nil || f.Container.Status != docker.StatusRunning {
		return &docker.ExitError{Code: 1, Stderr: "Error response from daemon: container is not running"}
	}
	io.WriteString(out, "PID\n")
	for i := 0; i < f.Processes; i++ {
		io.WriteString(out, "1000\n")
	}
	return nil
}

func (f *Fake) create(args []string) {
	ctr := &docker.Container{Status: docker.StatusRunning}
	for i, arg := range args {
		switch {
		case arg == "--init":
			ctr.Init = true
		case arg == "-v" && i+1 < len(args):
			if src, dst, ok := strings.Cut(args[i+1], ":"); ok {
				ctr.Mounts = append(ctr.Mounts, docker.Bind{Source: src, Dest: dst})
			}
		}
	}
	f.Container = ctr
}

func (f *Fake) network(out io.Writer, args []string) error {
	if len(args) < 2 {
		return &docker.ExitError{Code: 1}
	}
	name := args[len(args)-1]
	switch args[0] {
	case "inspect":
		n, ok := f.Networks[name]
		if !ok {
			return &docker.ExitError{Code: 1, Stderr: "Error response from daemon: network " + name + " not found"}
		}
		return json.NewEncoder(out).Encode([]map[string]any{{
			"Internal": n.Internal,
			"IPAM":     map[string]any{"Config": []map[string]string{{"Gateway": n.Gateway}}},
		}})
	case "create":
		if f.Networks == nil {
			f.Networks = map[string]docker.Network{}
		}
		f.Networks[name] = docker.Network{Internal: slices.Contains(args, "--internal"), Gateway: f.NetworkGateway}
	case "rm":
		delete(f.Networks, name)
	}
	return nil
}
