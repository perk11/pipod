// Package agent describes the coding agents pipod can run. Each agent is a
// declarative Spec in its own file; everything else in pipod is agent-agnostic
// and driven by these values. Adding an agent means adding a Spec here, listing
// it in registry, and adding its Dockerfile under images/<key>/.
package agent

// ContainerHome is the home directory of the in-container user in every image.
const ContainerHome = "/home/ubuntu"

// Default is the agent used when no agent subcommand is given.
const Default = "pi"

// Mount maps a per-workspace data entry to the container path it shadows.
type Mount struct {
	// Name is relative to the workspace's per-agent state directory.
	Name string
	// Dest is the absolute path inside the container.
	Dest string
	// PerContainer separates runtime files between network modes too.
	PerContainer bool
}

// TOMLDefault seeds a top-level string unless the host already sets it
// or an alternative key that selects the same policy.
type TOMLDefault struct {
	Key, Value  string
	Alternative string
}

// Spec is everything that differs between agents.
type Spec struct {
	// Key is the CLI subcommand, the images/ subdirectory, and the per-workspace
	// state subdirectory.
	Key string
	// Label is the human-readable name used in messages.
	Label           string
	ImageTag        string
	ContainerPrefix string

	// SharedConfigDir is where the agent's shared config files live, relative to
	// the pipod state directory.
	SharedConfigDir string
	// ConfigMountSrc is the directory mounted at ConfigMountDest, relative to the
	// pipod state directory ("" mounts the state directory itself).
	ConfigMountSrc  string
	ConfigMountDest string
	// OverrideDest is where a per-workspace config override is mounted. When it
	// equals ConfigMountDest the override replaces the shared config mount (two
	// binds can't share a destination); otherwise it is mounted alongside it.
	OverrideDest string

	// DataDirs and DataFiles are per-workspace state bind-mounted over the shared
	// agent home. The in-container cwd is always /workspace, so without them all
	// workspaces would share and clobber the same project state.
	DataDirs  []Mount
	DataFiles []Mount

	// Env holds KEY=VALUE pairs set at container creation.
	Env []string

	// HostConfigDir is the agent's config directory on the host, relative to the
	// host home. BootstrapFiles and BootstrapDirs are copied from it when missing.
	HostConfigDir  string
	BootstrapFiles []string
	BootstrapDirs  []string
	// BootstrapTOML supplies defaults by BootstrapFiles name, even when
	// the host has no file to copy.
	BootstrapTOML map[string][]TOMLDefault

	RunCmd    []string
	UpdateCmd []string
}

var registry = []Spec{pi, claude, codex, junie}

// All returns every known agent, default first.
func All() []Spec {
	return append([]Spec(nil), registry...)
}

func Lookup(key string) (Spec, bool) {
	for _, s := range registry {
		if s.Key == key {
			return s, true
		}
	}
	return Spec{}, false
}
