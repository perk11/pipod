package agent

// Junie has no config-dir env var, so its fixed ~/.junie home is mounted
// directly and Env is empty. The platform binary and versions live under
// ~/.local/share/junie, baked into the image rather than bind-mounted.
//
// Junie's activation gate needs a JetBrains-Account credential. It lives in
// secure_credentials.json, which is bootstrapped below, so it carries across
// without an in-container login. The exception is hosts where Junie keeps the
// credential in the OS keyring: there is no file to copy, so the user logs in
// once inside the container (which writes the shared secure_credentials.json).
var junie = Spec{
	Key:             "junie",
	Label:           "Junie CLI",
	ImageTag:        "pipod-junie",
	ContainerPrefix: "pipod-junie",
	SharedConfigDir: "junie",
	ConfigMountSrc:  "junie",
	ConfigMountDest: ContainerHome + "/.junie",
	OverrideDest:    ContainerHome + "/.junie",
	DataDirs: []Mount{
		// Per-task transcripts: events.jsonl, transcript.md, subagents/.
		{Name: "sessions", Dest: ContainerHome + "/.junie/cli-sessions/sessions"},
		// App and upgrade logs.
		{Name: "log", Dest: ContainerHome + "/.junie/logs"},
	},
	HostConfigDir: ".junie",
	// settings.json is resolved by Junie at higher precedence than config.json.
	BootstrapFiles: []string{"config.json", "settings.json", "allowlist.json", "secure_credentials.json"},
	// Features Junie discovers from per-user directories. models/ holds custom
	// model profiles that embed their own BYOK key and base URL. extensions/ is
	// left out: it is downloaded binaries, not config.
	BootstrapDirs: []string{"models", "mcp", "skills", "commands", "agents"},
	RunCmd:        []string{"junie"},
	// junie update only touches the user-owned ~/.local, never the root-owned npm
	// package, so it must run as the ubuntu user with HOME left alone.
	UpdateCmd: []string{"junie", "update"},
}
