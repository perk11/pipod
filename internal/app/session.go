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

// session runs the agent (or a shell) in the workspace's container, creating
// or reviving the container first, and stops it afterwards if nothing else is
// using it.
func (a *App) session(ctx context.Context, l layout.Layout, opts cli.Options) (int, error) {
	name := l.ContainerName
	ctr, exists := a.Docker.Inspect(name)
	if exists && opts.Recreate {
		a.Docker.Remove(name)
		exists = false
	}
	if exists {
		recreate, err := a.confirmRecreateIfDrifted(ctx, l, ctr)
		if err != nil {
			return 0, err
		}
		if recreate {
			a.say("Recreating %s", name)
			a.Docker.Remove(name)
			exists = false
		}
	}

	host := state.Host{Out: a.Stdout, UID: a.UID, GID: a.GID, Run: a.RunHost}
	if err := state.Prepare(l, host); err != nil {
		return 0, err
	}

	var err error
	if exists {
		err = a.bringUp(ctx, name)
	} else {
		err = a.create(l, opts)
	}
	if err != nil {
		return 0, err
	}

	if opts.NoNetwork {
		a.reportIsolation(name)
	}
	a.syncGitIdentity(l)

	cmd := l.Spec.RunCmd
	if opts.Command == cli.Shell {
		cmd = []string{"bash"}
		a.say("Opening bash shell inside %s container", name)
	} else {
		a.say("Starting a new %s session inside %s container", l.Spec.Label, name)
	}
	cmd = append(append([]string(nil), cmd...), opts.ExtraArgs...)
	code, err := exitCode(a.Docker.Exec(a.stdio(), name, docker.ExecOptions{Interactive: true, TTY: !opts.NoTTY}, cmd...))

	a.stopIfIdle(name)
	return code, err
}

func (a *App) create(l layout.Layout, opts cli.Options) error {
	name := l.ContainerName
	a.say("Building a new container %s", name)
	contextDir, cleanup, err := images.WriteContext(l.Spec.Key)
	if err != nil {
		return err
	}
	defer cleanup()
	err = a.Docker.Build(docker.Stdio{Out: a.Stdout, Err: a.Stderr}, docker.BuildOptions{
		Tag:        l.Spec.ImageTag,
		ContextDir: contextDir,
		NoCache:    opts.NoCache,
		// The image maps its user to these, so files written in the container
		// are owned by the host user.
		Args: []string{"HOST_UID=" + strconv.Itoa(a.UID), "HOST_GID=" + strconv.Itoa(a.GID)},
	})
	if err != nil {
		return fmt.Errorf("building image %s: %w", l.Spec.ImageTag, err)
	}

	create := docker.CreateOptions{
		Name:     name,
		Image:    l.Spec.ImageTag,
		AddHosts: []string{hostAlias + ":host-gateway"},
		Env:      append([]string(nil), l.Spec.Env...),
		Binds:    l.Binds(isDir(l.OverrideDir)),
		Workdir:  layout.Workdir,
	}
	if opts.NoNetwork {
		create.Network, create.AddHosts, err = a.isolatedNetwork()
		if err != nil {
			return err
		}
	}
	// Captured once, at creation: a changed host timezone needs --recreate.
	if tz := hostenv.Timezone(a.TZ, a.EtcDir); tz != "" {
		create.Env = append(create.Env, "TZ="+tz)
	}

	a.say("Starting container %s", name)
	if err := a.Docker.CreateIdle(a.Stderr, create); err != nil {
		return fmt.Errorf("creating container %s: %w", name, err)
	}
	return nil
}

// bringUp gets an existing container running and ready for a session.
func (a *App) bringUp(ctx context.Context, name string) error {
	for waited := 0; ; waited++ {
		ctr, exists := a.Docker.Inspect(name)
		if !exists {
			return fmt.Errorf("container %s disappeared while waiting for it", name)
		}
		switch ctr.Status {
		case docker.StatusRunning:
			// Running with only the idle processes left usually means the
			// previous session's background stop hasn't landed yet. Starting a
			// session now would have it killed underneath us.
			if a.isIdle(name, ctr) && waited < stopGracePolls {
				if waited == 0 {
					a.say("Waiting for %s to finish stopping", name)
				}
				break
			}
			return nil
		case docker.StatusExited, docker.StatusDead, docker.StatusCreated, docker.StatusPaused:
			return a.resume(name, ctr)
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
func (a *App) isIdle(name string, ctr docker.Container) bool {
	idle := 1
	if ctr.Init {
		idle = 2
	}
	return a.Docker.ProcessCount(name) <= idle
}

// stopIfIdle stops the container once the last session in it has ended. The
// kill is not waited for, so pipod returns to the prompt immediately.
func (a *App) stopIfIdle(name string) {
	ctr, exists := a.Docker.Inspect(name)
	if !exists || !a.isIdle(name, ctr) {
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
func (a *App) syncGitIdentity(l layout.Layout) {
	name := l.ContainerName
	if a.Docker.ExecQuiet(name, "test", "-e", agent.ContainerHome+"/.gitconfig") {
		return
	}
	for _, setting := range a.GitIdentity(l.Workspace) {
		if !a.Docker.ExecQuiet(name, "git", "config", "--global", setting.Key, setting.Value) {
			a.warn("warning: couldn't set the git identity inside %s.", name)
			return
		}
	}
}

func isDir(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.IsDir()
}
