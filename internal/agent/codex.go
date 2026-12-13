package agent

import _ "embed"

//go:embed codex-session.sh
var codexSession string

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
		{Name: "app-server-control", Dest: ContainerHome + "/.codex/app-server-control", PerContainer: true},
		{Name: "app-server-daemon", Dest: ContainerHome + "/.codex/app-server-daemon", PerContainer: true},
	},
	DataFiles: []Mount{
		{Name: "history.jsonl", Dest: ContainerHome + "/.codex/history.jsonl"},
		// Codex initializes an empty installation_id itself. Sharing it makes
		// separate workspaces compete for the same remote-control registration.
		{Name: "state/installation_id", Dest: ContainerHome + "/.codex/installation_id"},
	},
	Env: []string{
		"CODEX_HOME=" + ContainerHome + "/.codex",
		"CODEX_SQLITE_HOME=" + ContainerHome + "/.codex/state",
	},
	HostConfigDir:  ".codex",
	BootstrapFiles: []string{"auth.json", "config.toml"},
	BootstrapTOML: map[string][]TOMLDefault{
		"config.toml": {
			{Key: "sandbox_mode", Value: "danger-full-access", Alternative: "default_permissions"},
			{Key: "approval_policy", Value: "never"},
		},
	},
	// Bash consumes the word after the script as $0, leaving all user args in "$@".
	RunCmd: []string{"bash", "-c", codexSession, "pipod-codex"},
	// Global npm install under root-owned /usr/local; see pi's UpdateCmd.
	UpdateCmd: []string{"sudo", "-H", "codex", "update"},
}
