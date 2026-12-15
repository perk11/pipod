//go:build linux

package agent_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCodexLocalSessions(t *testing.T) {
	for _, name := range []string{"bash", "flock"} {
		if _, err := exec.LookPath(name); err != nil {
			t.Skipf("missing %s", name)
		}
	}
	dir := t.TempDir()
	write := func(name, value string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(value), 0700); err != nil {
			t.Fatal(err)
		}
	}
	// A native invocation starts the local server. Neither --remote nor
	// --no-daemon will give the user a working /rc menu.
	write("codex", `#!/bin/bash
case "$*" in
    "app-server daemon version") test -f "$TMPDIR/running"; exit ;;
    "app-server daemon stop") rm "$TMPDIR/running"; exit ;;
    "exec task") exit 12 ;;
esac
printf '<%s>' "$@" >"$TMPDIR/$terminal.args"
touch "$TMPDIR/running" "$TMPDIR/$terminal.ready"
for ((i=0; i<500; i++)); do
    [[ -e "$TMPDIR/$terminal.done" ]] && exit 42
    sleep .01
done
exit 1
`)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := mustLookup(t, "codex").RunCmd
	run := func(terminal string, args ...string) *exec.Cmd {
		c := exec.CommandContext(ctx, cmd[0], append(cmd[1:], args...)...)
		c.Env = append(os.Environ(), "TMPDIR="+dir, "CODEX_HOME="+dir, "CODEX_SQLITE_HOME="+dir, "PATH="+dir+":"+os.Getenv("PATH"), "terminal="+terminal)
		c.Stderr = os.Stderr
		return c
	}
	read := func(name string) string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	exists := func(name string) bool {
		_, err := os.Stat(filepath.Join(dir, name))
		return err == nil
	}
	start := func(name string, args ...string) *exec.Cmd {
		t.Helper()
		c := run(name, args...)
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		for !exists(name + ".ready") {
			if ctx.Err() != nil {
				t.Fatal(ctx.Err())
			}
			time.Sleep(10 * time.Millisecond)
		}
		return c
	}
	finish := func(name string, c *exec.Cmd) {
		t.Helper()
		write(name+".done", "")
		if err := c.Wait(); err == nil || c.ProcessState.ExitCode() != 42 {
			t.Fatalf("%s: expected CLI exit 42, got %v", name, err)
		}
	}
	const settings = "app-server-daemon/settings.json"
	task := run("exec", "exec", "task")
	if err := task.Run(); err == nil || task.ProcessState.ExitCode() != 12 || exists(settings) {
		t.Fatalf("exec changed settings or failed: %v", err)
	}
	for _, mode := range []string{"PIPOD_NO_TTY=1", "PIPOD_NO_NETWORK=1"} {
		write("direct.done", "")
		c := run("direct", "resume", "session name", "", "$HOME; *")
		c.Env = append(c.Env, mode)
		if err := c.Run(); err == nil || c.ProcessState.ExitCode() != 42 || exists(settings) {
			t.Fatalf("%s: expected direct Codex exit 42 without server setup, got %v", mode, err)
		}
		if got := read("direct.args"); got != "<resume><session name><><$HOME; *>" {
			t.Fatalf("%s: args changed: %q", mode, got)
		}
		if err := os.Remove(filepath.Join(dir, "running")); err != nil {
			t.Fatal(err)
		}
	}
	first := start("first")
	if got := read("first.args"); got != "<>" {
		t.Fatalf("plain launch got %s", got)
	}
	if !strings.Contains(read(settings), `"remoteControlEnabled":false`) {
		t.Fatal("new workspace unexpectedly enabled remote access")
	}
	second := start("second", "resume", "session name")
	if got := read("second.args"); got != "<resume><session name>" {
		t.Fatalf("resume got %s", got)
	}
	finish("first", first)
	if !exists("running") {
		t.Fatal("stopped server with a client still attached")
	}
	finish("second", second)
	if exists("running") {
		t.Fatal("server still running after last client exited")
	}
	if err := os.Remove(filepath.Join(dir, settings)); err != nil {
		t.Fatal(err)
	}
	write("remote-control", "")
	migrated := start("migrated")
	if !strings.Contains(read(settings), `"remoteControlEnabled":true`) {
		t.Fatal("existing opt-in was lost")
	}
	finish("migrated", migrated)
	const disabled = `{"remoteControlEnabled":false}`
	write(settings, disabled)
	write("running", "")
	external := start("external")
	finish("external", external)
	if !exists("running") || read(settings) != disabled {
		t.Fatal("changed existing daemon or saved /rc preference")
	}
}
