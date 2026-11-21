package agent

// Claude Code's ~/.claude.json (app state, per-project trust) is not relocatable
// via CLAUDE_CONFIG_DIR. It stays in the container's $HOME, so each per-workspace
// container keeps its own; auth persists through the shared .credentials.json.
var claude = Spec{
	Key:             "claude",
	Label:           "Claude Code",
	ImageTag:        "pipod-claude",
	ContainerPrefix: "pipod-claude",
	SharedConfigDir: "claude",
	ConfigMountSrc:  "claude",
	ConfigMountDest: ContainerHome + "/.claude",
	OverrideDest:    ContainerHome + "/.claude",
	DataDirs: []Mount{
		// Transcripts, auto memory, subagents, tool-results.
		{Name: "sessions", Dest: ContainerHome + "/.claude/projects"},
		// Checkpoint snapshots.
		{Name: "file-history", Dest: ContainerHome + "/.claude/file-history"},
	},
	DataFiles: []Mount{
		// Prompt history.
		{Name: "history.jsonl", Dest: ContainerHome + "/.claude/history.jsonl"},
	},
	Env:            []string{"CLAUDE_CONFIG_DIR=" + ContainerHome + "/.claude"},
	HostConfigDir:  ".claude",
	BootstrapFiles: []string{".credentials.json", "settings.json"},
	RunCmd:         []string{"claude"},
	// Global npm install under root-owned /usr/local; see pi's UpdateCmd.
	UpdateCmd: []string{"sudo", "-H", "claude", "update"},
}
