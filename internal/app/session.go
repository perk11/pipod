package app

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"time"

	"github.com/perk11/pipod/images"
	"github.com/perk11/pipod/internal/agent"
	"github.com/perk11/pipod/internal/cli"
	"github.com/perk11/pipod/internal/docker"
	"github.com/perk11/pipod/internal/hostenv"
	"github.com/perk11/pipod/internal/layout"
	"github.com/perk11/pipod/internal/state"
)

// How long to give a container that looks idle to finish a stop that the
// previous pipod kicked off in the background.
const stopGracePolls = 15

// The cleanup after a session runs even once pipod has been told to quit, so
// it must not be able to hang.
const stopTimeout = 10 * time.Second

// session runs the agent (or a shell) in the workspace's container, creating
// or reviving the container first, and stops it afterwards if nothing else is
// using it.
func (a *App) session(ctx context.Context, l layout.Layout, opts cli.Options) (int, error) {
	name := l.ContainerName
	ctr, exists, err := a.Docker.Inspect(ctx, name)
	if err != nil {
		return 0, err
	}
	if exists && opts.Recreate {
		a.Docker.Remove(ctx, name)
		exists = false
	}
	if exists {
		recreate, err := a.confirmRecreateIfDrifted(ctx, l, ctr.Mounts)
		if err != nil {
			return 0, err
		}
		if recreate {
			a.say("Recreating %s", name)
			a.Docker.Remove(ctx, name)
			exists = false
		}
	}

	if err := state.Prepare(l, a.host()); err != nil {
		return 0, err
	}
	// Nothing above stops for a signal by itself.
	if err := ctx.Err(); err != nil {
		return 0, err
	}

	if exists {
		err = a.bringUp(ctx, name)
	} else {
		err = a.create(ctx, l, opts)
	}
	if err != nil {
		return 0, err
	}

	code, err := a.runIn(ctx, l, opts)
	// However the session ended, and even if a signal kept it from starting:
	// this is why pipod outlives the signals that end a session.
	a.stopIfIdle(ctx, name)
	return code, err
}

// runIn runs the agent or shell in the workspace's running container.
func (a *App) runIn(ctx context.Context, l layout.Layout, opts cli.Options) (int, error) {
	name := l.ContainerName
	if opts.NoNetwork {
		a.reportIsolation(ctx, name)
	}
	a.syncGitIdentity(ctx, l, a.Docker.ExecQuiet)
	// A signal only fails the step it lands in, and those above carry on after
	// a failure. Without this, an interrupted startup would end in a session.
	if err := ctx.Err(); err != nil {
		return 0, err
	}

	cmd, execOpts := a.sessionCommand(l, opts, "container")
	return exitCode(a.Docker.Exec(ctx, a.stdio(), name, execOpts, cmd...))
}

func (a *App) sessionCommand(l layout.Layout, opts cli.Options, kind string) ([]string, docker.ExecOptions) {
	name := l.ContainerName
	execOpts := docker.ExecOptions{Interactive: true, TTY: !opts.NoTTY}
	cmd := l.Spec.RunCmd
	if opts.Command == cli.Shell {
		cmd = []string{"bash"}
		a.say("Opening bash shell inside %s %s", name, kind)
	} else {
		if opts.NoNetwork {
			execOpts.Env = append(execOpts.Env, "PIPOD_NO_NETWORK=1")
		}
		if opts.NoTTY {
			execOpts.Env = append(execOpts.Env, "PIPOD_NO_TTY=1")
		}
		a.say("Starting a new %s session inside %s %s", l.Spec.Label, name, kind)
	}
	cmd = append(append([]string(nil), cmd...), opts.ExtraArgs...)
	return cmd, execOpts
}

func (a *App) buildImage(ctx context.Context, l layout.Layout, noCache bool) error {
	dockerfile, err := images.Dockerfile(l.Spec.Key)
	if err != nil {
		return err
	}
	err = a.Docker.Build(ctx, a.Stderr, docker.BuildOptions{
		Tag:        l.Spec.ImageTag,
		Dockerfile: dockerfile,
		NoCache:    noCache,
		// The image maps its user to these, so files written in the container
		// are owned by the host user.
		Args: []string{"HOST_UID=" + strconv.Itoa(a.UID), "HOST_GID=" + strconv.Itoa(a.GID)},
	})
	if err != nil {
		return fmt.Errorf("building image %s: %w", l.Spec.ImageTag, err)
	}

	return nil
}

func (a *App) create(ctx context.Context, l layout.Layout, opts cli.Options) error {
	name := l.ContainerName
	a.say("Building a new container %s", name)
	if err := a.buildImage(ctx, l, opts.NoCache); err != nil {
		return err
	}
	create := docker.CreateOptions{
		Name:     name,
		Image:    l.Spec.ImageTag,
		AddHosts: []string{layout.HostAlias + ":host-gateway"},
		Env:      append([]string(nil), l.Spec.Env...),
		Binds:    l.Binds(isDir(l.OverrideDir)),
		Workdir:  layout.Workdir,
	}
	if opts.NoNetwork {
		var err error
		create.Network, create.AddHosts, err = a.isolatedNetwork(ctx)
		if err != nil {
			return err
		}
	}
	// Captured once, at creation: a changed host timezone needs --recreate.
	if tz := hostenv.Timezone(a.TZ, a.EtcDir); tz != "" {
		create.Env = append(create.Env, "TZ="+tz)
	}

	a.say("Starting container %s", name)
	if err := a.Docker.CreateIdle(ctx, a.Stderr, create); err != nil {
		return fmt.Errorf("creating container %s: %w", name, err)
	}
	return nil
}

// bringUp gets an existing container running and ready for a session.
func (a *App) bringUp(ctx context.Context, name string) error {
	for waited := 0; ; waited++ {
		ctr, exists, err := a.Docker.Inspect(ctx, name)
		if err != nil {
			return err
		}
		if !exists {
			return fmt.Errorf("container %s disappeared while waiting for it", name)
		}
		switch ctr.Status {
		case docker.StatusRunning:
			// Running with only the idle processes left usually means the
			// previous session's background stop hasn't landed yet. Starting a
			// session now would have it killed underneath us. Not being able to
			// list the processes is taken the same way: the likely reason is
			// that the stop landed just after the container was inspected.
			idle, err := a.isIdle(ctx, name, ctr)
			if (idle || err != nil) && waited < stopGracePolls {
				if waited == 0 {
					a.say("Waiting for %s to finish stopping", name)
				}
				break
			}
			return nil
		case docker.StatusExited, docker.StatusDead, docker.StatusCreated, docker.StatusPaused:
			return a.resume(ctx, name, ctr)
		default:
			if waited == 0 {
				a.say("Waiting for %s to reach a stable state", name)
			}
		}
		if err := a.Sleep(ctx, time.Second); err != nil {
			return err
		}
	}
}

// isIdle reports whether nothing but the container's own idle processes is
// running in it. With --init that is docker-init plus the sleep. Containers
// created before pipod used --init have only the sleep; they are reused as-is
// until recreated.
func (a *App) isIdle(ctx context.Context, name string, ctr docker.Container) (bool, error) {
	idle := 1
	if ctr.Init {
		idle = 2
	}
	count, err := a.Docker.ProcessCount(ctx, name)
	return count <= idle, err
}

// stopIfIdle stops the container once the last session in it has ended. The
// kill is not waited for, so pipod returns to the prompt immediately.
func (a *App) stopIfIdle(ctx context.Context, name string) {
	// What ended the session mustn't end the cleanup too. A closing terminal
	// sends SIGHUP more than once; the docker commands below have to be
	// started ignoring it, as catching it here wouldn't protect them.
	a.IgnoreHangup()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), stopTimeout)
	defer cancel()

	ctr, exists, err := a.Docker.Inspect(ctx, name)
	if err == nil && (!exists || ctr.Status != docker.StatusRunning) {
		return
	}
	idle := false
	if err == nil {
		idle, err = a.isIdle(ctx, name, ctr)
	}
	if err != nil {
		// Another session may be using the container; without knowing that
		// none is, it isn't pipod's to kill.
		a.warn("warning: couldn't tell whether %s is idle, so it is left running: %v", name, err)
		return
	}
	if !idle {
		return
	}
	a.say("Stopping %s", name)
	a.Docker.KillDetached(name)
}

// syncGitIdentity copies the host's git identity into the container's global
// git config, unless the container already has one. It is written as config
// rather than passed as GIT_AUTHOR_*/GIT_COMMITTER_* because those would
// override the config of any repo inside the container. The write itself
// creates ~/.gitconfig, so this normally happens once per container.
func (a *App) syncGitIdentity(ctx context.Context, l layout.Layout, quiet func(context.Context, string, ...string) bool) {
	name := l.ContainerName
	if quiet(ctx, name, "test", "-e", agent.ContainerHome+"/.gitconfig") {
		return
	}
	for _, setting := range a.GitIdentity(l.Workspace) {
		if !quiet(ctx, name, "git", "config", "--global", setting.Key, setting.Value) {
			if ctx.Err() == nil {
				a.warn("warning: couldn't set the git identity inside %s.", name)
			}
			return
		}
	}
}

func isDir(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.IsDir()
}
