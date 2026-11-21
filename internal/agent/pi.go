package agent

// The whole pipod state directory is pi's ~/.pi; its agent/ subdirectory holds
// models, auth, and settings. A per-workspace override therefore shadows just
// ~/.pi/agent, alongside the shared mount.
var pi = Spec{
	Key:             "pi",
	Label:           "pi",
	ImageTag:        "pipod-pi-coding-agent",
	ContainerPrefix: "pipod",
	SharedConfigDir: "agent",
	ConfigMountSrc:  "",
	ConfigMountDest: ContainerHome + "/.pi",
	OverrideDest:    ContainerHome + "/.pi/agent",
	DataDirs: []Mount{
		{Name: "sessions", Dest: ContainerHome + "/.pi/agent/sessions"},
	},
	Env:            []string{"PI_CODING_AGENT_DIR=" + ContainerHome + "/.pi/agent"},
	HostConfigDir:  ".pi/agent",
	BootstrapFiles: []string{"models.json", "auth.json"},
	RunCmd:         []string{"pi"},
	// pi is a global npm install under root-owned /usr/local, so it self-updates
	// as root. sudo -H pins HOME=/root so npm's cache doesn't become root-owned
	// in the mounted user home.
	UpdateCmd: []string{"sudo", "-H", "pi", "update", "--self"},
}
