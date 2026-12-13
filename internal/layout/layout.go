// Package layout computes where everything lives for one workspace and agent:
// host state paths, the container name, and the bind mounts. It is pure path
// arithmetic and never touches the filesystem or Docker.
package layout

import (
	"path/filepath"
	"strings"

	"github.com/perk11/pipod/internal/agent"
	"github.com/perk11/pipod/internal/docker"
)

// Workdir is where the workspace is mounted, and the working directory of
// every session.
const Workdir = "/workspace"

// HostAlias is the name the host is reachable under from inside a container.
const HostAlias = "host.docker.internal"

// StateDir is the root of all pipod state on the host.
func StateDir(home string) string {
	return filepath.Join(home, ".pipod")
}

// LegacyStateDir is where state lived before it moved to StateDir.
func LegacyStateDir(home string) string {
	return filepath.Join(home, ".pi", "pipod")
}

// Slug flattens a workspace path into a name usable for containers and
// directories. Existing containers and state directories are keyed by it, so
// changing this function orphans them.
func Slug(path string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_', r == '-':
			return r
		}
		return '_'
	}, path)
}

type Layout struct {
	NoNetwork bool
	Spec      agent.Spec
	Workspace string
	StateDir  string

	// ContainerName encodes agent, workspace, and network mode, so each
	// combination gets its own container with its own installed packages.
	ContainerName string

	// AgentDir holds this workspace's state for this agent.
	AgentDir string
	// SharedConfigDir holds the agent's config shared by every workspace.
	SharedConfigDir string
	// OverrideDir, if the user creates it, replaces the shared agent config for
	// this workspace only.
	OverrideDir string
	// HostConfigDir is the agent's own config directory on the host, the source
	// for bootstrapping.
	HostConfigDir string
}

func New(home, workspace string, spec agent.Spec, noNetwork bool) Layout {
	stateDir := StateDir(home)
	slug := Slug(workspace)
	agentDir := filepath.Join(stateDir, "workspaces", slug, spec.Key)
	name := spec.ContainerPrefix + "-" + slug
	if noNetwork {
		name += "-nonet"
	}
	return Layout{
		NoNetwork:       noNetwork,
		Spec:            spec,
		Workspace:       workspace,
		StateDir:        stateDir,
		ContainerName:   name,
		AgentDir:        agentDir,
		SharedConfigDir: filepath.Join(stateDir, spec.SharedConfigDir),
		OverrideDir:     filepath.Join(agentDir, "config"),
		HostConfigDir:   filepath.Join(home, spec.HostConfigDir),
	}
}

// DataDirs are the host directories backing the agent's per-workspace data mounts.
func (l Layout) DataDirs() []string {
	return l.dataPaths(l.Spec.DataDirs)
}

// DataFiles are the host files backing the agent's per-workspace file mounts.
func (l Layout) DataFiles() []string {
	return l.dataPaths(l.Spec.DataFiles)
}

func (l Layout) dataPath(m agent.Mount) string {
	if m.PerContainer && l.NoNetwork {
		return filepath.Join(l.AgentDir, m.Name+"-nonet")
	}
	return filepath.Join(l.AgentDir, m.Name)
}

func (l Layout) dataPaths(mounts []agent.Mount) []string {
	paths := make([]string, len(mounts))
	for i, m := range mounts {
		paths[i] = l.dataPath(m)
	}
	return paths
}

// Binds is the full set of bind mounts for the container. overrideExists says
// whether OverrideDir is present on the host.
func (l Layout) Binds(overrideExists bool) []docker.Bind {
	s := l.Spec
	binds := []docker.Bind{{Source: l.Workspace, Dest: Workdir}}
	sharedMount := docker.Bind{Source: filepath.Join(l.StateDir, s.ConfigMountSrc), Dest: s.ConfigMountDest}
	switch {
	case !overrideExists:
		binds = append(binds, sharedMount)
	case s.OverrideDest == s.ConfigMountDest:
		binds = append(binds, docker.Bind{Source: l.OverrideDir, Dest: s.ConfigMountDest})
	default:
		binds = append(binds, sharedMount, docker.Bind{Source: l.OverrideDir, Dest: s.OverrideDest})
	}
	for _, m := range append(append([]agent.Mount(nil), s.DataDirs...), s.DataFiles...) {
		binds = append(binds, docker.Bind{Source: l.dataPath(m), Dest: m.Dest})
	}
	return binds
}

// Manages reports whether a container path is one pipod is responsible for
// mounting. Mounts elsewhere (e.g. volumes declared by the image) are not
// pipod's and are ignored when checking a container for drift.
func (l Layout) Manages(dest string) bool {
	for _, root := range []string{Workdir, l.Spec.ConfigMountDest} {
		if dest == root || strings.HasPrefix(dest, root+"/") {
			return true
		}
	}
	return false
}
