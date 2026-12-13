package agent_test

import (
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/perk11/pipod/images"
	"github.com/perk11/pipod/internal/agent"
)

func mustLookup(t *testing.T, key string) agent.Spec {
	t.Helper()
	s, ok := agent.Lookup(key)
	if !ok {
		t.Fatalf("agent %q not registered", key)
	}
	return s
}

func TestDefaultAgentIsRegisteredFirst(t *testing.T) {
	if got := agent.All()[0].Key; got != agent.Default {
		t.Fatalf("first agent = %q, want %q", got, agent.Default)
	}
}

func TestLookupUnknown(t *testing.T) {
	if _, ok := agent.Lookup("nope"); ok {
		t.Fatal("unknown agent was found")
	}
}

// Invariants the rest of pipod relies on for every agent.
func TestSpecInvariants(t *testing.T) {
	seenKey, seenPrefix, seenImage := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, s := range agent.All() {
		t.Run(s.Key, func(t *testing.T) {
			if s.Key == "" || s.Label == "" || len(s.RunCmd) == 0 || len(s.UpdateCmd) == 0 {
				t.Errorf("incomplete spec: %+v", s)
			}
			if seenKey[s.Key] || seenPrefix[s.ContainerPrefix] || seenImage[s.ImageTag] {
				t.Errorf("key, container prefix, or image tag collides with another agent")
			}
			seenKey[s.Key], seenPrefix[s.ContainerPrefix], seenImage[s.ImageTag] = true, true, true

			if _, err := images.Dockerfile(s.Key); err != nil {
				t.Errorf("no images/%s/Dockerfile", s.Key)
			}
			if !strings.HasPrefix(s.ConfigMountDest, agent.ContainerHome+"/") {
				t.Errorf("ConfigMountDest %q is outside the container home", s.ConfigMountDest)
			}
			if s.OverrideDest != s.ConfigMountDest && !strings.HasPrefix(s.OverrideDest, s.ConfigMountDest+"/") {
				t.Errorf("OverrideDest %q is not at or under ConfigMountDest %q", s.OverrideDest, s.ConfigMountDest)
			}
			// Drift detection only looks at mounts under ConfigMountDest.
			for _, m := range append(append([]agent.Mount(nil), s.DataDirs...), s.DataFiles...) {
				if !strings.HasPrefix(m.Dest, s.ConfigMountDest+"/") {
					t.Errorf("data mount %q is not under ConfigMountDest %q", m.Dest, s.ConfigMountDest)
				}
			}
			if s.DataDirs[0].Name != "sessions" {
				t.Errorf("first data dir = %q, want sessions", s.DataDirs[0].Name)
			}
		})
	}
}

func TestCommands(t *testing.T) {
	script, err := os.ReadFile("codex-session.sh")
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		key         string
		run, update []string
	}{
		{"pi", []string{"pi"}, []string{"sudo", "-H", "pi", "update", "--self"}},
		{"claude", []string{"claude"}, []string{"sudo", "-H", "claude", "update"}},
		{"codex", []string{"bash", "-c", string(script), "pipod-codex"}, []string{"sudo", "-H", "codex", "update"}},
		{"junie", []string{"junie"}, []string{"junie", "update"}},
	}
	for _, c := range cases {
		s := mustLookup(t, c.key)
		if !reflect.DeepEqual(s.RunCmd, c.run) {
			t.Errorf("%s RunCmd = %v, want %v", c.key, s.RunCmd, c.run)
		}
		if !reflect.DeepEqual(s.UpdateCmd, c.update) {
			t.Errorf("%s UpdateCmd = %v, want %v", c.key, s.UpdateCmd, c.update)
		}
	}
}

func TestPi(t *testing.T) {
	s := mustLookup(t, "pi")
	want := agent.Spec{
		Key: "pi", Label: "pi", ImageTag: "pipod-pi-coding-agent", ContainerPrefix: "pipod",
		SharedConfigDir: "agent", ConfigMountSrc: "",
		ConfigMountDest: "/home/ubuntu/.pi", OverrideDest: "/home/ubuntu/.pi/agent",
		DataDirs:       []agent.Mount{{Name: "sessions", Dest: "/home/ubuntu/.pi/agent/sessions"}},
		Env:            []string{"PI_CODING_AGENT_DIR=/home/ubuntu/.pi/agent"},
		HostConfigDir:  ".pi/agent",
		BootstrapFiles: []string{"models.json", "auth.json"},
		RunCmd:         s.RunCmd, UpdateCmd: s.UpdateCmd,
	}
	if !reflect.DeepEqual(s, want) {
		t.Errorf("pi spec = %+v\nwant %+v", s, want)
	}
}

func TestClaude(t *testing.T) {
	s := mustLookup(t, "claude")
	if s.Label != "Claude Code" || s.ImageTag != "pipod-claude" || s.ContainerPrefix != "pipod-claude" {
		t.Errorf("identity: %+v", s)
	}
	if s.ConfigMountDest != "/home/ubuntu/.claude" || s.OverrideDest != s.ConfigMountDest || s.HostConfigDir != ".claude" {
		t.Errorf("config: %+v", s)
	}
	if !reflect.DeepEqual(s.BootstrapFiles, []string{".credentials.json", "settings.json"}) {
		t.Errorf("BootstrapFiles = %v", s.BootstrapFiles)
	}
	if !reflect.DeepEqual(s.Env, []string{"CLAUDE_CONFIG_DIR=/home/ubuntu/.claude"}) {
		t.Errorf("Env = %v", s.Env)
	}
	wantDirs := []agent.Mount{
		{Name: "sessions", Dest: "/home/ubuntu/.claude/projects"},
		{Name: "file-history", Dest: "/home/ubuntu/.claude/file-history"},
	}
	if !reflect.DeepEqual(s.DataDirs, wantDirs) {
		t.Errorf("DataDirs = %v", s.DataDirs)
	}
	if !reflect.DeepEqual(s.DataFiles, []agent.Mount{{Name: "history.jsonl", Dest: "/home/ubuntu/.claude/history.jsonl"}}) {
		t.Errorf("DataFiles = %v", s.DataFiles)
	}
}

func TestCodex(t *testing.T) {
	s := mustLookup(t, "codex")
	if s.Label != "Codex CLI" || s.ImageTag != "pipod-codex" || s.ContainerPrefix != "pipod-codex" {
		t.Errorf("identity: %+v", s)
	}
	if s.ConfigMountDest != "/home/ubuntu/.codex" || s.OverrideDest != s.ConfigMountDest || s.HostConfigDir != ".codex" {
		t.Errorf("config: %+v", s)
	}
	if !reflect.DeepEqual(s.BootstrapFiles, []string{"auth.json", "config.toml"}) {
		t.Errorf("BootstrapFiles = %v", s.BootstrapFiles)
	}
	wantEnv := []string{"CODEX_HOME=/home/ubuntu/.codex", "CODEX_SQLITE_HOME=/home/ubuntu/.codex/state"}
	if !reflect.DeepEqual(s.Env, wantEnv) {
		t.Errorf("Env = %v", s.Env)
	}
	wantDirs := []agent.Mount{
		{Name: "sessions", Dest: "/home/ubuntu/.codex/sessions"},
		{Name: "state", Dest: "/home/ubuntu/.codex/state"},
		{Name: "log", Dest: "/home/ubuntu/.codex/log"},
		{Name: "app-server-control", Dest: "/home/ubuntu/.codex/app-server-control", PerContainer: true},
		{Name: "app-server-daemon", Dest: "/home/ubuntu/.codex/app-server-daemon", PerContainer: true},
	}
	if !reflect.DeepEqual(s.DataDirs, wantDirs) {
		t.Errorf("DataDirs = %v", s.DataDirs)
	}
	wantFiles := []agent.Mount{
		{Name: "history.jsonl", Dest: "/home/ubuntu/.codex/history.jsonl"},
		{Name: "state/installation_id", Dest: "/home/ubuntu/.codex/installation_id"},
	}
	if !reflect.DeepEqual(s.DataFiles, wantFiles) {
		t.Errorf("DataFiles = %v", s.DataFiles)
	}
}

func TestJunie(t *testing.T) {
	s := mustLookup(t, "junie")
	if s.Label != "Junie CLI" || s.ImageTag != "pipod-junie" || s.ContainerPrefix != "pipod-junie" {
		t.Errorf("identity: %+v", s)
	}
	if s.ConfigMountDest != "/home/ubuntu/.junie" || s.OverrideDest != s.ConfigMountDest || s.HostConfigDir != ".junie" {
		t.Errorf("config: %+v", s)
	}
	if len(s.Env) != 0 {
		t.Errorf("Env = %v, want none (Junie has no config-dir env var)", s.Env)
	}
	if !reflect.DeepEqual(s.BootstrapFiles, []string{"config.json", "settings.json", "allowlist.json", "secure_credentials.json"}) {
		t.Errorf("BootstrapFiles = %v", s.BootstrapFiles)
	}
	if !reflect.DeepEqual(s.BootstrapDirs, []string{"models", "mcp", "skills", "commands", "agents"}) {
		t.Errorf("BootstrapDirs = %v", s.BootstrapDirs)
	}
	wantDirs := []agent.Mount{
		{Name: "sessions", Dest: "/home/ubuntu/.junie/cli-sessions/sessions"},
		{Name: "log", Dest: "/home/ubuntu/.junie/logs"},
	}
	if !reflect.DeepEqual(s.DataDirs, wantDirs) {
		t.Errorf("DataDirs = %v", s.DataDirs)
	}
	if len(s.DataFiles) != 0 {
		t.Errorf("DataFiles = %v, want none", s.DataFiles)
	}
}
