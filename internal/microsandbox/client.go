// Package microsandbox drives local Microsandbox VMs via msb 0.8.5.
package microsandbox

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"runtime"
	"strconv"
	"strings"

	"github.com/perk11/pipod/internal/docker"
	"github.com/perk11/pipod/internal/layout"
	"github.com/perk11/pipod/internal/vmconfig"
)

type Client struct {
	Runner docker.Runner
	Log    io.Writer
}

// Keep layout.Slug and the host paths intact even for long workspace names.
func Name(container string) string {
	if len(container) <= 128 {
		return container
	}
	digest := sha256.Sum256([]byte(container))
	return fmt.Sprintf("%.95s-%x", container, digest[:16])
}

type Machine struct {
	Status string
	Mounts []docker.Bind
}

func (c Client) Inspect(ctx context.Context, name string) (Machine, error) {
	data, err := c.Runner.Output(ctx, "inspect", "--local", "--format", "json", name)
	if err != nil {
		var exit *docker.ExitError
		if errors.As(err, &exit) && strings.TrimSpace(exit.Stderr) == "error: sandbox not found: "+name {
			return Machine{}, nil
		}
		return Machine{}, fmt.Errorf("inspecting VM %s: %w", name, err)
	}
	var info struct {
		Name, Status string
		Config       struct {
			Labels map[string]string
			Mounts []struct{ Host, Guest string }
		}
	}
	if err := json.Unmarshal(data, &info); err != nil {
		return Machine{}, fmt.Errorf("reading msb inspect: %w", err)
	}
	if info.Name != name || info.Status == "" || info.Config.Labels["pipod"] != "vm" {
		return Machine{}, fmt.Errorf("refusing to manage unrecognized VM %q", name)
	}
	vm := Machine{Status: info.Status}
	for _, m := range info.Config.Mounts {
		vm.Mounts = append(vm.Mounts, docker.Bind{Source: m.Host, Dest: m.Guest})
	}
	return vm, nil
}

// Never mix build progress or lifecycle output into the session's stdout.
func (c Client) run(ctx context.Context, args ...string) error {
	if err := c.Runner.Run(ctx, docker.Stdio{Out: c.Log, Err: c.Log}, args...); err != nil {
		return fmt.Errorf("msb %s: %w", args[0], err)
	}
	return nil
}

func (c Client) Start(ctx context.Context, name string, paused bool) error {
	action := "start"
	if paused {
		action = "resume"
	}
	return c.run(ctx, action, "--local", name)
}

func (c Client) Stop(ctx context.Context, name string) error {
	return c.run(ctx, "stop", "--local", name)
}

// Image commands operate on msb's local cache, and do not accept --local.
func (c Client) HasImage(ctx context.Context, ref string) (bool, error) {
	_, err := c.Runner.Output(ctx, "image", "inspect", "--format", "json", ref)
	var exit *docker.ExitError
	if errors.As(err, &exit) && strings.TrimSpace(exit.Stderr) == "error: image not found: "+ref {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("checking msb image %s: %w", ref, err)
	}
	return true, nil
}

func (c Client) Load(ctx context.Context, ref string, archive io.Reader) error {
	return c.Runner.Run(ctx, docker.Stdio{In: archive, Out: c.Log, Err: c.Log}, "load", "--tag", ref)
}

func limitArgs(l vmconfig.Limits) []string {
	var args []string
	if l.CPUs == "all" {
		// msb defaults to one vCPU and accepts an unsigned 8-bit count.
		l.CPUs = strconv.Itoa(min(runtime.NumCPU(), math.MaxUint8))
	}
	if l.CPUs != "" {
		args = append(args, "--cpus", l.CPUs)
	}
	if l.Memory != "" {
		args = append(args, "--memory", l.Memory)
	}
	if l.Disk != "" {
		args = append(args, "--root-disk", l.Disk)
	}
	return args
}

// Let msb validate the combined change without restarting active guests.
// --wait checks live resize operations and fails on stopped VMs.
func (c Client) Modify(ctx context.Context, name string, limits vmconfig.Limits, running bool) error {
	if limits == (vmconfig.Limits{}) {
		return nil
	}
	args := []string{"modify", "--local", name}
	if running && (limits.CPUs != "" || limits.Memory != "") {
		args = append(args, "--wait")
	}
	if err := c.run(ctx, append(args, limitArgs(limits)...)...); err != nil {
		if running {
			return fmt.Errorf("%w (if a restart is required, stop the VM before retrying)", err)
		}
		return err
	}
	return nil
}

func (c Client) Create(ctx context.Context, l layout.Layout, ref string, binds []docker.Bind, env []string, uid, gid int, limits vmconfig.Limits, replace bool) error {
	network := "all"
	if l.NoNetwork {
		network = "host"
	}
	args := []string{
		"create", "--local", "--name", l.ContainerName, "--pull", "never",
		"--label", "pipod=vm", "--net", network,
		"--user", "ubuntu", "--workdir", layout.Workdir,
	}
	args = append(args, limitArgs(limits)...)
	if replace {
		args = append(args, "--replace")
	}
	for _, v := range env {
		args = append(args, "--env", v)
	}
	files := map[string]bool{}
	for _, f := range l.DataFiles() {
		files[f] = true
	}
	for _, b := range binds {
		if strings.Contains(b.Source, ":") {
			return fmt.Errorf("msb cannot bind path containing a colon: %s", b.Source)
		}
		flag := "--mount-dir"
		if files[b.Source] {
			flag = "--mount-file"
		}
		// msb runs as the host user. Present the image's ubuntu identity inside.
		mount := fmt.Sprintf("%s:%s:uid=%d,gid=%d", b.Source, b.Dest, uid, gid)
		if b.Dest == layout.Workdir {
			// The invocation directory can include symlinks (e.g. ~/Dropbox).
			// msb retains the logical path for subsequent mount comparisons.
			mount += ",host-perms=mirror,follow-root-symlinks"
		}
		args = append(args, flag, mount)
	}
	return c.run(ctx, append(args, ref)...)
}

func (c Client) Exec(ctx context.Context, stdio docker.Stdio, name string, opts docker.ExecOptions, cmd ...string) error {
	args := []string{"exec", "--local", "--user", "ubuntu", "--workdir", layout.Workdir}
	if opts.TTY {
		args = append(args, "--tty")
	} else {
		args = append(args, "--no-tty")
	}
	if !opts.Interactive {
		args = append(args, "--no-stdin")
	}
	for _, v := range opts.Env {
		args = append(args, "--env", v)
	}
	args = append(args, name, "--")
	return c.Runner.Run(ctx, stdio, append(args, cmd...)...)
}

func (c Client) ExecQuiet(ctx context.Context, name string, cmd ...string) bool {
	return c.Exec(ctx, docker.Stdio{}, name, docker.ExecOptions{}, cmd...) == nil
}

// agentd regenerates /etc/hosts at boot. Preserve the hostname already used
// by bootstrapped agent configs, including when the gateway changes.
func (c Client) Alias(ctx context.Context, name string) error {
	return c.run(ctx, "exec", "--local", "--no-stdin", "--user", "root", name, "--", "/bin/sh", "-ec", `
if ! grep -qw host.docker.internal /etc/hosts; then
    ip=$(getent ahostsv4 host.microsandbox.internal)
    printf '%s host.docker.internal\n' "${ip%% *}" >> /etc/hosts
fi`)
}

// PID 1 is agentd. Ignore kernel threads and the probe itself, but leave
// background processes alone even when the last pipod client has exited.
func (c Client) Idle(ctx context.Context, name string) (bool, error) {
	out, err := c.Runner.Output(ctx, "exec", "--local", "--no-stdin", "--user", "root", name, "--", "/bin/bash", "-ec", `
for file in /proc/[0-9]*/stat; do
    case "$file" in /proc/1/stat|/proc/$$/stat) continue;; esac
    read -r line < "$file" || exit 1
    # After the parenthesized command name, field 7 is flags (PF_KTHREAD).
    read -r state ppid pgrp session tty tpgid flags rest <<< "${line##*) }"
    [[ $flags =~ ^[0-9]+$ ]] || exit 1
    if (( (flags & 0x200000) == 0 )); then echo busy; exit 0; fi
done
echo idle`)
	if err != nil {
		return false, err
	}
	switch strings.TrimSpace(string(out)) {
	case "idle":
		return true, nil
	case "busy":
		return false, nil
	default:
		return false, fmt.Errorf("unexpected process check response %q", out)
	}
}
