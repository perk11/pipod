package state

import (
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/perk11/pipod/internal/agent"
	"github.com/perk11/pipod/internal/docker"
	"github.com/perk11/pipod/internal/layout"
)

func write(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func mode(t *testing.T, path string) os.FileMode {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Mode().Perm()
}

func newLayout(t *testing.T, home, key string) layout.Layout {
	t.Helper()
	spec, ok := agent.Lookup(key)
	if !ok {
		t.Fatalf("no agent %q", key)
	}
	return layout.New(home, "/w/proj", spec, false)
}

func host(out io.Writer) Host {
	return Host{
		Out: out, UID: os.Getuid(), GID: os.Getgid(),
		Run: func(io.Writer, string, ...string) error { return errors.New("unexpected host command") },
	}
}

func TestPrepareCreatesDirsAndFiles(t *testing.T) {
	home := t.TempDir()
	l := newLayout(t, home, "codex")
	if err := Prepare(l, host(io.Discard)); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{l.SharedConfigDir, l.AgentDir, l.AgentDir + "/sessions", l.AgentDir + "/state", l.AgentDir + "/log"} {
		if !isDir(dir) {
			t.Errorf("%s was not created", dir)
		}
	}
	if !isRegular(l.AgentDir + "/history.jsonl") {
		t.Error("history.jsonl was not created")
	}
	if isDir(l.OverrideDir) {
		t.Error("the override dir must only exist if the user creates it")
	}

	// Existing data survives the next run.
	write(t, l.AgentDir+"/history.jsonl", "kept", 0o600)
	if err := Prepare(l, host(io.Discard)); err != nil {
		t.Fatal(err)
	}
	if got := read(t, l.AgentDir+"/history.jsonl"); got != "kept" {
		t.Errorf("history.jsonl = %q, want it untouched", got)
	}
}

func TestPrepareReplacesADirectoryDockerLeftWhereAFileBelongs(t *testing.T) {
	l := newLayout(t, t.TempDir(), "claude")
	history := l.AgentDir + "/history.jsonl"
	if err := os.MkdirAll(history, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := Prepare(l, host(io.Discard)); err != nil {
		t.Fatal(err)
	}
	if !isRegular(history) {
		t.Error("the empty directory was not replaced by a file")
	}

	// A directory with something in it isn't pipod's to delete.
	if err := os.Remove(history); err != nil {
		t.Fatal(err)
	}
	write(t, history+"/keep", "x", 0o644)
	err := Prepare(l, host(io.Discard))
	if err == nil || !strings.Contains(err.Error(), "a file belongs where this directory is") || !strings.Contains(err.Error(), history) {
		t.Errorf("error = %v", err)
	}
	if read(t, history+"/keep") != "x" {
		t.Error("the directory's contents were removed")
	}
}

func TestBootstrapFiles(t *testing.T) {
	home := t.TempDir()
	l := newLayout(t, home, "pi")
	write(t, l.HostConfigDir+"/models.json", `{"a":"http://localhost:8080","b":"http://127.0.0.1:1234","c":"http://127x0x0x1"}`, 0o644)
	write(t, l.HostConfigDir+"/auth.json", `{"key":"secret"}`, 0o600)
	write(t, l.HostConfigDir+"/settings.json", `not in the bootstrap set`, 0o644)

	var out bytes.Buffer
	if err := Prepare(l, host(&out)); err != nil {
		t.Fatal(err)
	}
	want := `{"a":"http://host.docker.internal:8080","b":"http://host.docker.internal:1234","c":"http://127x0x0x1"}`
	if got := read(t, l.SharedConfigDir+"/models.json"); got != want {
		t.Errorf("models.json = %s", got)
	}
	if got := mode(t, l.SharedConfigDir+"/auth.json"); got != 0o600 {
		t.Errorf("auth.json mode = %o, want the source's 600", got)
	}
	if exists(l.SharedConfigDir + "/settings.json") {
		t.Error("a file outside the bootstrap set was copied")
	}
	wantMsg := "Using " + l.HostConfigDir + "/models.json for " + l.SharedConfigDir + "/models.json\n"
	if !strings.Contains(out.String(), wantMsg) {
		t.Errorf("output = %q, want it to contain %q", out.String(), wantMsg)
	}

	// Never overwritten once present, and nothing is announced the second time.
	write(t, l.SharedConfigDir+"/models.json", "edited in container", 0o644)
	out.Reset()
	if err := Prepare(l, host(&out)); err != nil {
		t.Fatal(err)
	}
	if got := read(t, l.SharedConfigDir+"/models.json"); got != "edited in container" {
		t.Errorf("models.json was overwritten: %s", got)
	}
	if out.Len() != 0 {
		t.Errorf("unexpected output on second run: %q", out.String())
	}
}

func TestBootstrapWithoutHostConfig(t *testing.T) {
	l := newLayout(t, t.TempDir(), "claude")
	if err := Prepare(l, host(io.Discard)); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(l.SharedConfigDir)
	if err != nil || len(entries) != 0 {
		t.Errorf("shared config = %v, %v; want empty", entries, err)
	}
}

func TestBootstrapSeedsOverrideDir(t *testing.T) {
	home := t.TempDir()
	l := newLayout(t, home, "claude")
	write(t, l.HostConfigDir+"/settings.json", `{"url":"http://localhost"}`, 0o644)
	if err := os.MkdirAll(l.OverrideDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := Prepare(l, host(io.Discard)); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{l.SharedConfigDir, l.OverrideDir} {
		if got := read(t, dir+"/settings.json"); got != `{"url":"http://host.docker.internal"}` {
			t.Errorf("%s/settings.json = %s", dir, got)
		}
	}
}

func TestBootstrapDirs(t *testing.T) {
	home := t.TempDir()
	l := newLayout(t, home, "junie")
	src := l.HostConfigDir
	write(t, src+"/models/local.json", `{"baseUrl":"http://localhost:11434"}`, 0o640)
	write(t, src+"/skills/deep/nested/run.sh", "#!/bin/sh\ncurl 127.0.0.1\n", 0o755)
	binary := "\x7fELF\x00localhost\x00"
	write(t, src+"/skills/tool.bin", binary, 0o755)
	write(t, src+"/extensions/cache.json", "localhost", 0o644)
	if err := os.Symlink("local.json", src+"/models/link.json"); err != nil {
		t.Fatal(err)
	}
	dst := l.SharedConfigDir
	write(t, dst+"/models/existing.json", "container's own", 0o644)
	write(t, src+"/models/existing.json", "host's", 0o644)

	if err := Prepare(l, host(io.Discard)); err != nil {
		t.Fatal(err)
	}
	if got := read(t, dst+"/models/local.json"); got != `{"baseUrl":"http://host.docker.internal:11434"}` {
		t.Errorf("models/local.json = %s", got)
	}
	if got := mode(t, dst+"/models/local.json"); got != 0o640 {
		t.Errorf("models/local.json mode = %o", got)
	}
	if got := read(t, dst+"/skills/deep/nested/run.sh"); got != "#!/bin/sh\ncurl host.docker.internal\n" {
		t.Errorf("run.sh = %q", got)
	}
	if got := mode(t, dst+"/skills/deep/nested/run.sh"); got != 0o755 {
		t.Errorf("run.sh mode = %o", got)
	}
	if got := read(t, dst+"/skills/tool.bin"); got != binary {
		t.Errorf("binary file was rewritten: %q", got)
	}
	if got := read(t, dst+"/models/existing.json"); got != "container's own" {
		t.Errorf("existing file was overwritten: %s", got)
	}
	if exists(dst + "/extensions") {
		t.Error("extensions/ is not in the bootstrap set but was copied")
	}
	if _, err := os.Lstat(dst + "/models/link.json"); err == nil {
		t.Error("symlinks are not copied")
	}
	// Host dirs that don't exist are not created empty.
	if exists(dst + "/mcp") {
		t.Error("mcp/ was created though the host has none")
	}
}

func TestMigrateLegacy(t *testing.T) {
	t.Run("moves the legacy dir", func(t *testing.T) {
		home := t.TempDir()
		write(t, home+"/.pi/pipod/agent/auth.json", "x", 0o600)
		var out bytes.Buffer
		if err := MigrateLegacy(home, host(&out)); err != nil {
			t.Fatal(err)
		}
		if got := read(t, home+"/.pipod/agent/auth.json"); got != "x" {
			t.Errorf("state was not moved")
		}
		if exists(home + "/.pi/pipod") {
			t.Error("legacy dir still exists")
		}
		if !strings.Contains(out.String(), "relocating state") {
			t.Errorf("output = %q", out.String())
		}
	})
	t.Run("leaves both alone when the new dir exists", func(t *testing.T) {
		home := t.TempDir()
		write(t, home+"/.pi/pipod/old", "old", 0o644)
		write(t, home+"/.pipod/new", "new", 0o644)
		if err := MigrateLegacy(home, host(io.Discard)); err != nil {
			t.Fatal(err)
		}
		if !exists(home+"/.pi/pipod/old") || !exists(home+"/.pipod/new") || exists(home+"/.pipod/old") {
			t.Error("state was moved over an existing state dir")
		}
	})
	t.Run("across filesystems", func(t *testing.T) {
		if _, err := exec.LookPath("cp"); err != nil {
			t.Skip("cp is needed")
		}
		rename = func(from, to string) error {
			return &os.LinkError{Op: "rename", Old: from, New: to, Err: syscall.EXDEV}
		}
		defer func() { rename = os.Rename }()

		home := t.TempDir()
		write(t, home+"/.pi/pipod/agent/auth.json", "secret", 0o600)
		write(t, home+"/.pi/pipod/workspaces/_w/pi/sessions/1.jsonl", "history", 0o644)
		// What a copy that was cut short last time left behind.
		write(t, home+"/.pipod.migrating/agent/stale", "partial", 0o644)

		h := host(io.Discard)
		h.Run = func(stderr io.Writer, name string, args ...string) error {
			cmd := exec.Command(name, args...)
			cmd.Stderr = stderr
			return cmd.Run()
		}
		if err := MigrateLegacy(home, h); err != nil {
			t.Fatal(err)
		}
		if got := read(t, home+"/.pipod/agent/auth.json"); got != "secret" {
			t.Errorf("auth.json = %q", got)
		}
		if got := mode(t, home+"/.pipod/agent/auth.json"); got != 0o600 {
			t.Errorf("auth.json mode = %o, want the original's 600", got)
		}
		if got := read(t, home+"/.pipod/workspaces/_w/pi/sessions/1.jsonl"); got != "history" {
			t.Errorf("session = %q", got)
		}
		if exists(home+"/.pi/pipod") || exists(home+"/.pipod.migrating") || exists(home+"/.pipod/agent/stale") {
			t.Error("the old state, the staging copy, or a leftover of an earlier attempt is still there")
		}
	})
	t.Run("a failed copy leaves the old state in charge", func(t *testing.T) {
		rename = func(from, to string) error {
			return &os.LinkError{Op: "rename", Old: from, New: to, Err: syscall.EXDEV}
		}
		defer func() { rename = os.Rename }()

		home := t.TempDir()
		write(t, home+"/.pi/pipod/agent/auth.json", "secret", 0o600)
		h := host(io.Discard)
		h.Run = func(io.Writer, string, ...string) error { return errors.New("exit status 1") }
		err := MigrateLegacy(home, h)
		if err == nil || !strings.Contains(err.Error(), "copying "+home+"/.pi/pipod") {
			t.Errorf("error = %v", err)
		}
		// So the next run tries again rather than starting from empty state.
		if exists(home+"/.pipod") || read(t, home+"/.pi/pipod/agent/auth.json") != "secret" {
			t.Error("the state dir exists, or the old state is gone")
		}
	})
	t.Run("nothing to migrate", func(t *testing.T) {
		home := t.TempDir()
		if err := MigrateLegacy(home, host(io.Discard)); err != nil {
			t.Fatal(err)
		}
		if exists(home + "/.pipod") {
			t.Error("state dir was created")
		}
	})
}

// A uid that owns nothing makes every entry look foreign, standing in for
// root-owned entries without needing root.
const nobodyElse = -2

func TestForeignEntriesAreTopmostOnly(t *testing.T) {
	root := t.TempDir()
	write(t, root+"/a/b/file", "x", 0o644)
	if got := foreignEntries(root, os.Getuid()); len(got) != 0 {
		t.Errorf("own files reported as foreign: %v", got)
	}
	if got := foreignEntries(root, nobodyElse); !reflect.DeepEqual(got, []string{root}) {
		t.Errorf("got %v, want just the root (no descent into foreign dirs)", got)
	}
	if got := foreignEntries(root+"/missing", nobodyElse); len(got) != 0 {
		t.Errorf("missing root: %v", got)
	}
}

func TestRecoverOwnershipWithSudo(t *testing.T) {
	root := t.TempDir()
	var cmds []string
	var errOut bytes.Buffer
	h := Host{Out: &errOut, UID: nobodyElse, GID: 7, Run: func(stderr io.Writer, name string, args ...string) error {
		cmds = append(cmds, name+" "+strings.Join(args, " "))
		// The probe's complaint is not for the user: pipod has its own to make.
		if probe := slices.Contains(args, "-n"); probe != (stderr == nil) {
			t.Errorf("%s %v: stderr = %v", name, args, stderr)
		}
		return nil
	}}
	if err := recoverOwnership(root, h); err != nil {
		t.Fatal(err)
	}
	want := []string{"sudo -n true", "sudo chown -R -2:7 " + root}
	if !reflect.DeepEqual(cmds, want) {
		t.Errorf("commands = %v, want %v", cmds, want)
	}
}

func TestRecoverOwnershipWithoutSudo(t *testing.T) {
	root := t.TempDir()
	h := Host{UID: nobodyElse, GID: 7, Run: func(io.Writer, string, ...string) error { return errors.New("sudo: a password is required") }}
	err := recoverOwnership(root, h)
	want := "'" + root + "' has root-owned entries; run: sudo chown -R -2:7 \"" + root + "\""
	if err == nil || err.Error() != want {
		t.Errorf("error = %v\nwant    %s", err, want)
	}
}

func TestRecoverOwnershipNothingToDo(t *testing.T) {
	if err := recoverOwnership(t.TempDir(), host(io.Discard)); err != nil {
		t.Errorf("sudo was invoked though everything is owned by the user: %v", err)
	}
}

func TestPrepareRecoversOwnershipBeforeCreatingAnything(t *testing.T) {
	home := t.TempDir()
	l := newLayout(t, home, "pi")
	if err := os.MkdirAll(l.StateDir, 0o755); err != nil {
		t.Fatal(err)
	}

	h := Host{Out: io.Discard, UID: nobodyElse, GID: 7, Run: func(io.Writer, string, ...string) error { return errors.New("no sudo") }}
	if err := Prepare(l, h); err == nil || !strings.Contains(err.Error(), "has root-owned entries") {
		t.Fatalf("error = %v", err)
	}
	if exists(l.SharedConfigDir) || exists(l.AgentDir) {
		t.Error("directories were created under a state dir the user doesn't own")
	}

	var chowned bool
	h.Run = func(_ io.Writer, name string, args ...string) error {
		if slices.Contains(args, "chown") {
			chowned = true
			if exists(l.SharedConfigDir) {
				t.Error("directories were created before ownership was repaired")
			}
		}
		return nil
	}
	if err := Prepare(l, h); err != nil {
		t.Fatal(err)
	}
	if !chowned || !isDir(l.SharedConfigDir) {
		t.Errorf("chowned = %v, shared config dir exists = %v", chowned, isDir(l.SharedConfigDir))
	}
}

func TestCodexFirstStartDefaults(t *testing.T) {
	const sandbox = "sandbox_mode = \"danger-full-access\"\n"
	const approval = "approval_policy = \"never\"\n"
	const defaults = sandbox + approval
	const profile = "[profiles.review]\nsandbox_mode = 'read-only'\n"
	for _, tc := range []struct{ name, src, want string }{
		{"no host file", "", defaults},
		{"before sections", "# approval_policy = 'on-request'\n" + profile, defaults + "# approval_policy = 'on-request'\n" + profile},
		{"sandbox set", "sandbox_mode='read-only'\n", approval + "sandbox_mode='read-only'\n"},
		{"approval set", "'approval_policy' = 'on-request'\n", sandbox + "'approval_policy' = 'on-request'\n"},
		{"permission profile", "default_permissions = ':workspace'\n", approval + "default_permissions = ':workspace'\n"},
		{"both set", defaults, defaults},
		{"loopback", "url = 'http://localhost'\n", defaults + "url = 'http://host.docker.internal'\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := newLayout(t, t.TempDir(), "codex")
			src := l.HostConfigDir + "/config.toml"
			wantMode := os.FileMode(0600)
			if tc.src != "" {
				wantMode = 0640
				write(t, src, tc.src, wantMode)
			}
			if err := os.MkdirAll(l.OverrideDir, 0700); err != nil {
				t.Fatal(err)
			}
			if err := Prepare(l, host(io.Discard)); err != nil {
				t.Fatal(err)
			}
			for _, dir := range []string{l.SharedConfigDir, l.OverrideDir} {
				path := dir + "/config.toml"
				if got := read(t, path); got != tc.want {
					t.Errorf("%s = %q, want %q", path, got, tc.want)
				}
				if got := mode(t, path); got != wantMode {
					t.Errorf("config mode = %o, want %o", got, wantMode)
				}
				write(t, path, "# edited\n", 0600)
			}
			if err := Prepare(l, host(io.Discard)); err != nil {
				t.Fatal(err)
			}
			for _, dir := range []string{l.SharedConfigDir, l.OverrideDir} {
				if got := read(t, dir+"/config.toml"); got != "# edited\n" {
					t.Errorf("existing config changed: %q", got)
				}
			}
			if tc.src == "" && exists(src) || tc.src != "" && read(t, src) != tc.src {
				t.Error("host config changed")
			}
		})
	}
}

func TestCodexInstallationIDPerWorkspace(t *testing.T) {
	home := t.TempDir()
	first := newLayout(t, home, "codex")
	second := layout.New(home, "/w/another", first.Spec, false)
	for _, l := range []layout.Layout{first, second} {
		if err := Prepare(l, host(io.Discard)); err != nil {
			t.Fatal(err)
		}
		path := l.AgentDir + "/state/installation_id"
		if got := read(t, path); got != "" {
			t.Fatalf("new workspace inherited an installation ID: %q", got)
		}
		for _, override := range []bool{false, true} {
			if !slices.ContainsFunc(l.Binds(override), func(b docker.Bind) bool {
				return b.Dest == "/home/ubuntu/.codex/installation_id" && b.Source == path
			}) {
				t.Fatalf("missing installation ID mount for %s", l.Workspace)
			}
		}
		write(t, path, l.Workspace, 0644)
	}
	if err := Prepare(first, host(io.Discard)); err != nil {
		t.Fatal(err)
	}
	if read(t, first.AgentDir+"/state/installation_id") != first.Workspace {
		t.Fatal("installation ID lost on reuse")
	}
}
