package agent

var codex = Spec{
	Key:             "codex",
	Label:           "Codex CLI",
	ImageTag:        "pipod-codex",
	ContainerPrefix: "pipod-codex",
	SharedConfigDir: "codex",
	ConfigMountSrc:  "codex",
	ConfigMountDest: ContainerHome + "/.codex",
	OverrideDest:    ContainerHome + "/.codex",
	DataDirs: []Mount{
		// Rollout transcripts.
		{Name: "sessions", Dest: ContainerHome + "/.codex/sessions"},
		// SQLite DBs, relocated out of the shared CODEX_HOME via CODEX_SQLITE_HOME:
		// sharing them across projects corrupts the WAL and wedges startup with
		// SQLITE_CANTOPEN.
		{Name: "state", Dest: ContainerHome + "/.codex/state"},
		{Name: "log", Dest: ContainerHome + "/.codex/log"},
	},
	DataFiles: []Mount{
		{Name: "history.jsonl", Dest: ContainerHome + "/.codex/history.jsonl"},
	},
	Env: []string{
		"CODEX_HOME=" + ContainerHome + "/.codex",
		"CODEX_SQLITE_HOME=" + ContainerHome + "/.codex/state",
	},
	HostConfigDir:  ".codex",
	BootstrapFiles: []string{"auth.json", "config.toml"},
	RunCmd:         []string{"codex", "--yolo"},
	// Global npm install under root-owned /usr/local; see pi's UpdateCmd.
	UpdateCmd: []string{"sudo", "-H", "codex", "update"},
}
