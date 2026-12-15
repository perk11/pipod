package docker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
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

// Inspect returns the named container; exists is false if there is none. Not
// being able to find out (daemon down, no permission) is an error instead,
// carrying docker's own message.
func (c Client) Inspect(ctx context.Context, name string) (ctr Container, exists bool, err error) {
	var parsed []struct {
		State      struct{ Status string }
		HostConfig struct{ Init *bool }
		Mounts     []struct{ Source, Destination string }
	}
	if err := c.inspectJSON(ctx, &parsed, "inspect", "--type", "container", name); err != nil {
		return Container{}, false, fmt.Errorf("inspecting container %s: %w", name, err)
	}
	if len(parsed) == 0 {
		return Container{}, false, nil
	}
	p := parsed[0]
	ctr = Container{Status: p.State.Status, Init: p.HostConfig.Init != nil && *p.HostConfig.Init}
	for _, m := range p.Mounts {
		ctr.Mounts = append(ctr.Mounts, Bind{Source: m.Source, Dest: m.Destination})
	}
	return ctr, true, nil
}

// InspectNetwork is Inspect for a network.
func (c Client) InspectNetwork(ctx context.Context, name string) (n Network, exists bool, err error) {
	var parsed []struct {
		Internal bool
		IPAM     struct{ Config []struct{ Gateway string } }
	}
	if err := c.inspectJSON(ctx, &parsed, "network", "inspect", name); err != nil {
		return Network{}, false, fmt.Errorf("inspecting network %s: %w", name, err)
	}
	if len(parsed) == 0 {
		return Network{}, false, nil
	}
	n = Network{Internal: parsed[0].Internal}
	for _, cfg := range parsed[0].IPAM.Config {
		if cfg.Gateway != "" {
			n.Gateway = cfg.Gateway
			break
		}
	}
	return n, true, nil
}

// inspectJSON decodes the output of an inspect command. An object that doesn't
// exist is not an error; it leaves into as it was.
func (c Client) inspectJSON(ctx context.Context, into any, args ...string) error {
	out, err := c.Runner.Output(ctx, args...)
	if isNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := json.Unmarshal(out, into); err != nil {
		return fmt.Errorf("unexpected output from docker: %w", err)
	}
	return nil
}

// docker exits with the same status whether the object doesn't exist or it
// couldn't find out, so only its message tells the two apart: "No such
// container: x", "No such object: x", "network x not found".
func isNotFound(err error) bool {
	var exit *ExitError
	if !errors.As(err, &exit) {
		return false
	}
	msg := strings.ToLower(exit.Stderr)
	return strings.Contains(msg, "no such") || strings.Contains(msg, "not found")
}

// ProcessCount is the number of processes inside the container. It fails if
// they can't be listed, e.g. because the container isn't running.
func (c Client) ProcessCount(ctx context.Context, name string) (int, error) {
	out, err := c.Runner.Output(ctx, "top", name, "-o", "pid")
	if err != nil {
		return 0, fmt.Errorf("listing the processes in %s: %w", name, err)
	}
	lines := bytes.Count(out, []byte("\n"))
	if len(out) > 0 && out[len(out)-1] != '\n' {
		lines++
	}
	// The first line is the column header.
	return max(lines-1, 0), nil
}

type BuildOptions struct {
	Tag string
	// Dockerfile is the whole image definition. It is fed to docker on stdin,
	// so the build has no context directory: nothing can be COPYed into the
	// image, and nothing needs to exist on a filesystem docker can see.
	Dockerfile []byte
	NoCache    bool
	// Args are --build-arg NAME=VALUE pairs.
	Args []string
}

// Build builds an image, writing docker's progress to output.
func (c Client) Build(ctx context.Context, output io.Writer, o BuildOptions) error {
	args := []string{"build"}
	if o.NoCache {
		args = append(args, "--no-cache")
	}
	for _, a := range o.Args {
		args = append(args, "--build-arg", a)
	}
	args = append(args, "-t", o.Tag, "-")
	return c.Runner.Run(ctx, Stdio{In: bytes.NewReader(o.Dockerfile), Out: output, Err: output}, args...)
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
func (c Client) CreateIdle(ctx context.Context, stderr io.Writer, o CreateOptions) error {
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
	return c.Runner.Run(ctx, Stdio{Err: stderr}, args...)
}

func (c Client) Start(ctx context.Context, stderr io.Writer, name string) error {
	return c.Runner.Run(ctx, Stdio{Err: stderr}, "start", name)
}

func (c Client) Unpause(ctx context.Context, stderr io.Writer, name string) error {
	return c.Runner.Run(ctx, Stdio{Err: stderr}, "unpause", name)
}

// Kill stops the container immediately. Failure is ignored: the container is
// either already stopped or gone.
func (c Client) Kill(ctx context.Context, name string) {
	_ = c.Runner.Run(ctx, Stdio{}, "kill", name)
}

// KillDetached is Kill without waiting for docker to finish.
func (c Client) KillDetached(name string) {
	_ = c.Runner.Start("kill", name)
}

// Remove force-removes the container, ignoring failure.
func (c Client) Remove(ctx context.Context, name string) {
	_ = c.Runner.Run(ctx, Stdio{}, "rm", "-f", name)
}

type ExecOptions struct {
	Env         []string
	Interactive bool
	TTY         bool
}

// Exec runs cmd inside the container attached to stdio. The command's own
// non-zero exit status comes back as *ExitError.
func (c Client) Exec(ctx context.Context, stdio Stdio, name string, o ExecOptions, cmd ...string) error {
	args := []string{"exec"}
	switch {
	case o.Interactive && o.TTY:
		args = append(args, "-it")
	case o.Interactive:
		args = append(args, "-i")
	case o.TTY:
		args = append(args, "-t")
	}
	for _, entry := range o.Env {
		args = append(args, "--env="+entry)
	}
	args = append(args, name)
	return c.Runner.Run(ctx, stdio, append(args, cmd...)...)
}

// ExecQuiet runs cmd inside the container with all output discarded and
// reports whether it exited zero.
func (c Client) ExecQuiet(ctx context.Context, name string, cmd ...string) bool {
	return c.Exec(ctx, Stdio{}, name, ExecOptions{}, cmd...) == nil
}

func (c Client) CreateInternalNetwork(ctx context.Context, stderr io.Writer, name string) error {
	return c.Runner.Run(ctx, Stdio{Err: stderr}, "network", "create", "--internal", name)
}

// RemoveNetwork fails if a container is still attached to the network.
func (c Client) RemoveNetwork(ctx context.Context, name string) error {
	return c.Runner.Run(ctx, Stdio{}, "network", "rm", name)
}

// ImageID identifies the exact image to export, even if another build
// moves the tag between inspection and save.
func (c Client) ImageID(ctx context.Context, tag string) (string, error) {
	out, err := c.Runner.Output(ctx, "image", "inspect", "--format", "{{.Id}}", tag)
	if err != nil {
		return "", fmt.Errorf("inspecting image %s: %w", tag, err)
	}
	id := strings.TrimSpace(string(out))
	if !strings.HasPrefix(id, "sha256:") || len(id) != 71 {
		return "", fmt.Errorf("unexpected image ID %q", id)
	}
	return id, nil
}

func (c Client) Save(ctx context.Context, id string, out, stderr io.Writer) error {
	return c.Runner.Run(ctx, Stdio{Out: out, Err: stderr}, "save", id)
}
