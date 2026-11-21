package docker

import (
	"bytes"
	"encoding/json"
	"io"
)

// Container states as reported by `docker inspect`.
const (
	StatusCreated = "created"
	StatusRunning = "running"
	StatusPaused  = "paused"
	StatusExited  = "exited"
	StatusDead    = "dead"
)

// Bind is a host path mounted at a container path.
type Bind struct {
	Source string
	Dest   string
}

type Container struct {
	Status string
	// Init reports whether the container was created with --init.
	Init   bool
	Mounts []Bind
}

type Network struct {
	Internal bool
	// Gateway is the network's on-link gateway address, if it has one.
	Gateway string
}

type Client struct {
	Runner Runner
}

// Inspect returns the named container, or false if it doesn't exist.
func (c Client) Inspect(name string) (Container, bool) {
	var parsed []struct {
		State      struct{ Status string }
		HostConfig struct{ Init *bool }
		Mounts     []struct{ Source, Destination string }
	}
	if !c.inspectJSON(&parsed, "inspect", "--type", "container", name) || len(parsed) == 0 {
		return Container{}, false
	}
	p := parsed[0]
	ctr := Container{Status: p.State.Status, Init: p.HostConfig.Init != nil && *p.HostConfig.Init}
	for _, m := range p.Mounts {
		ctr.Mounts = append(ctr.Mounts, Bind{Source: m.Source, Dest: m.Destination})
	}
	return ctr, true
}

// InspectNetwork returns the named network, or false if it doesn't exist.
func (c Client) InspectNetwork(name string) (Network, bool) {
	var parsed []struct {
		Internal bool
		IPAM     struct{ Config []struct{ Gateway string } }
	}
	if !c.inspectJSON(&parsed, "network", "inspect", name) || len(parsed) == 0 {
		return Network{}, false
	}
	n := Network{Internal: parsed[0].Internal}
	for _, cfg := range parsed[0].IPAM.Config {
		if cfg.Gateway != "" {
			n.Gateway = cfg.Gateway
			break
		}
	}
	return n, true
}

func (c Client) inspectJSON(into any, args ...string) bool {
	out, err := c.Runner.Output(args...)
	return err == nil && json.Unmarshal(out, into) == nil
}

// ProcessCount is the number of processes inside the container, or 0 if they
// can't be listed (e.g. the container isn't running).
func (c Client) ProcessCount(name string) int {
	out, err := c.Runner.Output("top", name, "-o", "pid")
	if err != nil {
		return 0
	}
	lines := bytes.Count(out, []byte("\n"))
	if len(out) > 0 && out[len(out)-1] != '\n' {
		lines++
	}
	// The first line is the column header.
	return max(lines-1, 0)
}

type BuildOptions struct {
	Tag        string
	ContextDir string
	NoCache    bool
	// Args are --build-arg NAME=VALUE pairs.
	Args []string
}

func (c Client) Build(stdio Stdio, o BuildOptions) error {
	args := []string{"build"}
	if o.NoCache {
		args = append(args, "--no-cache")
	}
	for _, a := range o.Args {
		args = append(args, "--build-arg", a)
	}
	args = append(args, "-t", o.Tag, o.ContextDir)
	return c.Runner.Run(stdio, args...)
}

type CreateOptions struct {
	Name  string
	Image string
	// Network is the network to attach to; empty means Docker's default bridge.
	Network string
	// AddHosts are host:address entries for the container's /etc/hosts.
	AddHosts []string
	// Env holds KEY=VALUE pairs.
	Env     []string
	Binds   []Bind
	Workdir string
}

// CreateIdle creates and starts a detached container that does nothing: its
// entrypoint is replaced by `sleep infinity`, and sessions are run inside it
// with Exec. --init puts Docker's bundled init at PID 1, ahead of the sleep, so
// processes orphaned by finished exec sessions get reaped instead of piling up
// as zombies under a sleep that never waits.
func (c Client) CreateIdle(stderr io.Writer, o CreateOptions) error {
	args := []string{"run", "-d", "--name", o.Name, "--init", "--entrypoint", "sleep"}
	for _, h := range o.AddHosts {
		args = append(args, "--add-host="+h)
	}
	if o.Network != "" {
		args = append(args, "--network="+o.Network)
	}
	for _, e := range o.Env {
		args = append(args, "-e", e)
	}
	for _, b := range o.Binds {
		args = append(args, "-v", b.Source+":"+b.Dest)
	}
	args = append(args, "-w", o.Workdir, o.Image, "infinity")
	return c.Runner.Run(Stdio{Err: stderr}, args...)
}

func (c Client) Start(stderr io.Writer, name string) error {
	return c.Runner.Run(Stdio{Err: stderr}, "start", name)
}

func (c Client) Unpause(stderr io.Writer, name string) error {
	return c.Runner.Run(Stdio{Err: stderr}, "unpause", name)
}

// Kill stops the container immediately. Failure is ignored: the container is
// either already stopped or gone.
func (c Client) Kill(name string) {
	_ = c.Runner.Run(Stdio{}, "kill", name)
}

// KillDetached is Kill without waiting for docker to finish.
func (c Client) KillDetached(name string) {
	_ = c.Runner.Start("kill", name)
}

// Remove force-removes the container, ignoring failure.
func (c Client) Remove(name string) {
	_ = c.Runner.Run(Stdio{}, "rm", "-f", name)
}

type ExecOptions struct {
	Interactive bool
	TTY         bool
}

// Exec runs cmd inside the container attached to stdio. The command's own
// non-zero exit status comes back as *ExitError.
func (c Client) Exec(stdio Stdio, name string, o ExecOptions, cmd ...string) error {
	args := []string{"exec"}
	switch {
	case o.Interactive && o.TTY:
		args = append(args, "-it")
	case o.Interactive:
		args = append(args, "-i")
	case o.TTY:
		args = append(args, "-t")
	}
	args = append(args, name)
	return c.Runner.Run(stdio, append(args, cmd...)...)
}

// ExecQuiet runs cmd inside the container with all output discarded and
// reports whether it exited zero.
func (c Client) ExecQuiet(name string, cmd ...string) bool {
	return c.Exec(Stdio{}, name, ExecOptions{}, cmd...) == nil
}

func (c Client) CreateInternalNetwork(stderr io.Writer, name string) error {
	return c.Runner.Run(Stdio{Err: stderr}, "network", "create", "--internal", name)
}

// RemoveNetwork fails if a container is still attached to the network.
func (c Client) RemoveNetwork(name string) error {
	return c.Runner.Run(Stdio{}, "network", "rm", name)
}
