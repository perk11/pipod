package app

import (
	"fmt"

	"github.com/perk11/pipod/internal/cli"
	"github.com/perk11/pipod/internal/docker"
	"github.com/perk11/pipod/internal/layout"
)

// stop kills the workspace's container in place, leaving it to be reused.
func (a *App) stop(l layout.Layout) (int, error) {
	name := l.ContainerName
	ctr, _ := a.Docker.Inspect(name)
	switch ctr.Status {
	case docker.StatusRunning, docker.StatusPaused, docker.StatusCreated:
		a.say("Stopping %s", name)
		a.Docker.Kill(name)
	case docker.StatusExited, docker.StatusDead:
		a.say("%s is not running", name)
	default:
		return 0, fmt.Errorf("container %s does not exist", name)
	}
	return 0, nil
}

// update runs the agent's own self-update inside the existing container. It
// never rebuilds the image or recreates the container, so packages installed
// inside it survive and only the agent is upgraded.
func (a *App) update(l layout.Layout, opts cli.Options) (int, error) {
	name := l.ContainerName
	ctr, _ := a.Docker.Inspect(name)
	switch ctr.Status {
	case docker.StatusRunning:
	case docker.StatusExited, docker.StatusDead, docker.StatusCreated, docker.StatusPaused:
		if err := a.resume(name, ctr); err != nil {
			return 0, err
		}
	default:
		return 0, fmt.Errorf("container %s does not exist; run 'pipod' first to create it, then 'pipod update' to upgrade %s.", name, l.Spec.Label)
	}
	if opts.NoNetwork {
		a.warn("warning: --no-network is set; %s has no Internet access, so this update will likely fail.", name)
	}
	a.say("Updating %s inside %s", l.Spec.Label, name)
	return exitCode(a.Docker.Exec(a.stdio(), name, docker.ExecOptions{}, l.Spec.UpdateCmd...))
}

// resume brings a stopped or paused container back to running.
func (a *App) resume(name string, ctr docker.Container) error {
	if ctr.Status == docker.StatusPaused {
		a.say("Unpausing container %s", name)
		if err := a.Docker.Unpause(a.Stderr, name); err != nil {
			return fmt.Errorf("unpausing %s: %w", name, err)
		}
		return nil
	}
	a.say("Starting container %s", name)
	if err := a.Docker.Start(a.Stderr, name); err != nil {
		return fmt.Errorf("starting %s: %w", name, err)
	}
	return nil
}
