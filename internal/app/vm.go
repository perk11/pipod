package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/perk11/pipod/internal/cli"
	"github.com/perk11/pipod/internal/docker"
	"github.com/perk11/pipod/internal/hostenv"
	"github.com/perk11/pipod/internal/layout"
	"github.com/perk11/pipod/internal/microsandbox"
	"github.com/perk11/pipod/internal/state"
)

// VM disks share the agent configuration and override with Docker. Keep
// session data (especially SQLite WAL files) private to one guest kernel.
func (a *App) runVM(ctx context.Context, l layout.Layout, opts cli.Options) (int, error) {
	name := microsandbox.Name(l.ContainerName)
	l.ContainerName = name
	// Expose just the agent config, never the parent containing the host runtime.
	l.Spec.ConfigMountSrc = l.Spec.SharedConfigDir
	l.Spec.ConfigMountDest = l.Spec.OverrideDest
	if opts.Command == cli.Stop {
		vm, err := a.VM.Inspect(ctx, name)
		if err != nil {
			return 0, err
		}
		switch vm.Status {
		case "":
			return 0, fmt.Errorf("VM %s does not exist", name)
		case "Stopped":
			a.say("%s is not running", name)
			return 0, nil
		default:
			return 0, a.VM.Stop(ctx, name)
		}
	}
	mode := "vm"
	if l.NoNetwork {
		mode = "vm-nonet"
	}
	l.AgentDir = filepath.Join(l.AgentDir, mode)
	if err := state.Prepare(l, a.host()); err != nil {
		return 0, err
	}
	gate := filepath.Join(l.AgentDir, "lifecycle.lock")
	lease, err := a.joinVM(ctx, l, opts, gate)
	if err != nil {
		return 0, err
	}
	defer lease.Close()
	defer func() {
		a.IgnoreHangup()
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), stopTimeout)
		defer cancel()
		a.finishVM(cleanup, name, gate, lease)
	}()
	if err := a.VM.Alias(ctx, name); err != nil {
		return 0, err
	}
	if opts.Command == cli.Update {
		if opts.NoNetwork {
			a.warn("warning: --no-network is set, update will likely fail.")
		}
		return exitCode(a.VM.Exec(ctx, a.stdio(), name, docker.ExecOptions{}, l.Spec.UpdateCmd...))
	}
	a.syncGitIdentity(ctx, l, a.VM.ExecQuiet)
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	cmd, execOpts := a.sessionCommand(l, opts, "VM")
	return exitCode(a.VM.Exec(ctx, a.stdio(), name, execOpts, cmd...))
}

// Serialize startup with idle shutdown, but allow concurrent sessions.
// A shared lock spans each session and is released even on process death.
func (a *App) joinVM(ctx context.Context, l layout.Layout, opts cli.Options, gate string) (*os.File, error) {
	lock, err := a.vmLock(ctx, gate, syscall.LOCK_EX)
	if err != nil {
		return nil, err
	}
	defer lock.Close()
	if err := a.prepareVM(ctx, l, opts); err != nil {
		return nil, err
	}
	return a.vmLock(ctx, filepath.Join(l.AgentDir, "sessions.lock"), syscall.LOCK_SH)
}

func (a *App) prepareVM(ctx context.Context, l layout.Layout, opts cli.Options) error {
	name := l.ContainerName
	vm, err := a.VM.Inspect(ctx, name)
	if err != nil {
		return err
	}
	exists := vm.Status != ""
	replace := exists && opts.Recreate && opts.Command != cli.Update
	if opts.Command == cli.Update && !exists {
		return fmt.Errorf("VM %s does not exist, run pipod-vm first", name)
	}
	if exists && !replace && opts.Command != cli.Update {
		replace, err = a.confirmRecreateIfDrifted(ctx, l, vm.Mounts)
		if err != nil {
			return err
		}
	}
	if !exists || replace {
		return a.createVM(ctx, l, opts, replace)
	}
	switch vm.Status {
	case "Running", "Stopped", "Created", "Crashed", "Paused":
	default:
		return fmt.Errorf("VM %s is %s", name, vm.Status)
	}
	if err := a.VM.Modify(ctx, name, opts.Limits, vm.Status == "Running"); err != nil {
		return err
	}
	if vm.Status == "Running" {
		return nil
	}
	return a.VM.Start(ctx, name, vm.Status == "Paused")
}

func (a *App) createVM(ctx context.Context, l layout.Layout, opts cli.Options, replace bool) error {
	path := filepath.Join(l.StateDir, "config.json")
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	limits, err := opts.Limits.ForCreate(data)
	if err != nil {
		return fmt.Errorf("reading %s: %w", path, err)
	}
	if !a.DockerAvailable() {
		return errors.New("creating a VM requires Docker to build the local agent image")
	}
	a.say("Building local image %s", l.Spec.ImageTag)
	if err := a.buildImage(ctx, l, opts.NoCache); err != nil {
		return err
	}
	id, err := a.Docker.ImageID(ctx, l.Spec.ImageTag)
	if err != nil {
		return err
	}
	ref := l.Spec.ImageTag + ":" + strings.TrimPrefix(id, "sha256:")
	cached, err := a.VM.HasImage(ctx, ref)
	if err != nil {
		return err
	}
	if !cached {
		if err := a.importImage(ctx, id, ref); err != nil {
			return err
		}
	}
	env := append([]string{"HOME=/home/ubuntu"}, l.Spec.Env...)
	if tz := hostenv.Timezone(a.TZ, a.EtcDir); tz != "" {
		env = append(env, "TZ="+tz)
	}
	return a.VM.Create(ctx, l, ref, l.Binds(isDir(l.OverrideDir)), env, a.UID, a.GID, limits, replace)
}

// Stream the archive directly between the CLIs. Close both ends and reap
// both commands on failure so a short read cannot hang a large docker save.
func (a *App) importImage(ctx context.Context, id, ref string) error {
	r, w, err := os.Pipe()
	if err != nil {
		return err
	}
	var diagnostics bytes.Buffer
	saved := make(chan error, 1)
	go func() {
		err := a.Docker.Save(ctx, id, w, &diagnostics)
		w.Close()
		saved <- err
	}()
	loadErr := a.VM.Load(ctx, ref, r)
	r.Close()
	saveErr := <-saved
	if diagnostics.Len() > 0 {
		a.say("%s", strings.TrimSpace(diagnostics.String()))
	}
	if saveErr != nil {
		return fmt.Errorf("exporting Docker image: %w", saveErr)
	}
	if loadErr != nil {
		return fmt.Errorf("loading VM image: %w", loadErr)
	}
	return nil
}

func (a *App) vmLock(ctx context.Context, path string, mode int) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	for {
		err = syscall.Flock(int(f.Fd()), mode|syscall.LOCK_NB)
		if err == nil {
			return f, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			break
		}
		if err = a.Sleep(ctx, 100*time.Millisecond); err != nil {
			break
		}
	}
	f.Close()
	return nil, err
}

func (a *App) finishVM(ctx context.Context, name, gate string, lease *os.File) {
	lock, err := a.vmLock(ctx, gate, syscall.LOCK_EX)
	if err != nil {
		a.warn("leaving %s running: %v", name, err)
		return
	}
	defer lock.Close()
	if err := syscall.Flock(int(lease.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return
	}
	// msb exec can auto-start a stopped machine. Check before probing it.
	vm, err := a.VM.Inspect(ctx, name)
	if err == nil && vm.Status != "Running" {
		return
	}
	var idle bool
	if err == nil {
		idle, err = a.VM.Idle(ctx, name)
	}
	if err != nil {
		a.warn("could not check whether %s is idle: %v", name, err)
		return
	}
	if idle {
		if err := a.VM.Stop(ctx, name); err != nil {
			a.warn("could not stop %s: %v", name, err)
		}
	}
}
