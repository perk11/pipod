package layout_test

import (
	"reflect"
	"slices"
	"testing"

	"github.com/perk11/pipod/internal/agent"
	"github.com/perk11/pipod/internal/docker"
	"github.com/perk11/pipod/internal/layout"
)

func spec(t *testing.T, key string) agent.Spec {
	t.Helper()
	s, ok := agent.Lookup(key)
	if !ok {
		t.Fatalf("no agent %q", key)
	}
	return s
}

func TestSlug(t *testing.T) {
	cases := map[string]string{
		"/home/me/my project": "_home_me_my_project",
		"/srv/app-1_x.y":      "_srv_app-1_x_y",
		"/tmp/проект":         "_tmp_______",
		"":                    "",
	}
	for in, want := range cases {
		if got := layout.Slug(in); got != want {
			t.Errorf("Slug(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestContainerNames(t *testing.T) {
	cases := []struct {
		agent     string
		noNetwork bool
		want      string
	}{
		{"pi", false, "pipod-_w_proj"},
		{"pi", true, "pipod-_w_proj-nonet"},
		{"claude", false, "pipod-claude-_w_proj"},
		{"codex", true, "pipod-codex-_w_proj-nonet"},
		{"junie", false, "pipod-junie-_w_proj"},
	}
	for _, c := range cases {
		l := layout.New("/home/me", "/w/proj", spec(t, c.agent), c.noNetwork)
		if l.ContainerName != c.want {
			t.Errorf("%s nonet=%v: name = %q, want %q", c.agent, c.noNetwork, l.ContainerName, c.want)
		}
	}
}

func TestPaths(t *testing.T) {
	l := layout.New("/home/me", "/w/proj", spec(t, "claude"), false)
	want := layout.Layout{
		Spec:            l.Spec,
		Workspace:       "/w/proj",
		StateDir:        "/home/me/.pipod",
		ContainerName:   "pipod-claude-_w_proj",
		AgentDir:        "/home/me/.pipod/workspaces/_w_proj/claude",
		SharedConfigDir: "/home/me/.pipod/claude",
		OverrideDir:     "/home/me/.pipod/workspaces/_w_proj/claude/config",
		HostConfigDir:   "/home/me/.claude",
	}
	if !reflect.DeepEqual(l, want) {
		t.Errorf("got %+v\nwant %+v", l, want)
	}
	if got := l.DataDirs(); !reflect.DeepEqual(got, []string{l.AgentDir + "/sessions", l.AgentDir + "/file-history"}) {
		t.Errorf("DataDirs = %v", got)
	}
	if got := l.DataFiles(); !reflect.DeepEqual(got, []string{l.AgentDir + "/history.jsonl"}) {
		t.Errorf("DataFiles = %v", got)
	}

	pi := layout.New("/home/me", "/w/proj", spec(t, "pi"), false)
	if pi.SharedConfigDir != "/home/me/.pipod/agent" || pi.HostConfigDir != "/home/me/.pi/agent" {
		t.Errorf("pi paths: %+v", pi)
	}
}

func TestBinds(t *testing.T) {
	const ws = "/home/me/.pipod/workspaces/_w_proj"
	cases := []struct {
		name     string
		agent    string
		override bool
		want     []docker.Bind
	}{
		{"pi mounts the whole state dir", "pi", false, []docker.Bind{
			{Source: "/w/proj", Dest: "/workspace"},
			{Source: "/home/me/.pipod", Dest: "/home/ubuntu/.pi"},
			{Source: ws + "/pi/sessions", Dest: "/home/ubuntu/.pi/agent/sessions"},
		}},
		{"pi override is a sub-mount alongside the shared config", "pi", true, []docker.Bind{
			{Source: "/w/proj", Dest: "/workspace"},
			{Source: "/home/me/.pipod", Dest: "/home/ubuntu/.pi"},
			{Source: ws + "/pi/config", Dest: "/home/ubuntu/.pi/agent"},
			{Source: ws + "/pi/sessions", Dest: "/home/ubuntu/.pi/agent/sessions"},
		}},
		{"claude", "claude", false, []docker.Bind{
			{Source: "/w/proj", Dest: "/workspace"},
			{Source: "/home/me/.pipod/claude", Dest: "/home/ubuntu/.claude"},
			{Source: ws + "/claude/sessions", Dest: "/home/ubuntu/.claude/projects"},
			{Source: ws + "/claude/file-history", Dest: "/home/ubuntu/.claude/file-history"},
			{Source: ws + "/claude/history.jsonl", Dest: "/home/ubuntu/.claude/history.jsonl"},
		}},
		{"claude override replaces the shared config mount", "claude", true, []docker.Bind{
			{Source: "/w/proj", Dest: "/workspace"},
			{Source: ws + "/claude/config", Dest: "/home/ubuntu/.claude"},
			{Source: ws + "/claude/sessions", Dest: "/home/ubuntu/.claude/projects"},
			{Source: ws + "/claude/file-history", Dest: "/home/ubuntu/.claude/file-history"},
			{Source: ws + "/claude/history.jsonl", Dest: "/home/ubuntu/.claude/history.jsonl"},
		}},
		{"junie", "junie", false, []docker.Bind{
			{Source: "/w/proj", Dest: "/workspace"},
			{Source: "/home/me/.pipod/junie", Dest: "/home/ubuntu/.junie"},
			{Source: ws + "/junie/sessions", Dest: "/home/ubuntu/.junie/cli-sessions/sessions"},
			{Source: ws + "/junie/log", Dest: "/home/ubuntu/.junie/logs"},
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := layout.New("/home/me", "/w/proj", spec(t, c.agent), false).Binds(c.override)
			if !reflect.DeepEqual(got, c.want) {
				t.Errorf("got  %v\nwant %v", got, c.want)
			}
		})
	}
}

func TestManages(t *testing.T) {
	l := layout.New("/home/me", "/w/proj", spec(t, "claude"), false)
	cases := map[string]bool{
		"/workspace":                    true,
		"/workspace/sub":                true,
		"/home/ubuntu/.claude":          true,
		"/home/ubuntu/.claude/projects": true,
		"/home/ubuntu/.claude.json":     false,
		"/workspace2":                   false,
		"/var/lib/data":                 false,
	}
	for dest, want := range cases {
		if got := l.Manages(dest); got != want {
			t.Errorf("Manages(%q) = %v, want %v", dest, got, want)
		}
	}
}

func TestCodexServerDirectories(t *testing.T) {
	for _, offline := range []bool{false, true} {
		l := layout.New("/home/me", "/w/proj", spec(t, "codex"), offline)
		for _, dir := range []string{"app-server-control", "app-server-daemon"} {
			src := l.AgentDir + "/" + dir
			if offline {
				src += "-nonet"
			}
			want := docker.Bind{Source: src, Dest: "/home/ubuntu/.codex/" + dir}
			if !slices.Contains(l.DataDirs(), src) || !slices.Contains(l.Binds(true), want) || !slices.Contains(l.Binds(false), want) {
				t.Errorf("missing directory or bind for %v", want)
			}
		}
	}
}
