package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/perk11/pipod/internal/docker"
	"github.com/perk11/pipod/internal/microsandbox"
)

type fakeMSB struct {
	status, idle                   string
	cached                         bool
	inspectErr, loadErr, modifyErr error
	calls                          [][]string
	archive, stdin                 string
	exit                           int
}

func newVMEnv(t *testing.T) (*env, *fakeMSB) {
	e := newEnv(t)
	f := &fakeMSB{idle: "idle"}
	e.app.VM = &microsandbox.Client{Runner: f, Log: &e.errOut}
	e.app.EnsureVM = func(context.Context) error { return nil }
	return e, f
}

func (f *fakeMSB) Start(...string) error { panic("unexpected detached command") }

func (f *fakeMSB) Output(ctx context.Context, args ...string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f.calls = append(f.calls, args)
	name := args[len(args)-1]
	switch args[0] {
	case "inspect":
		if f.inspectErr != nil {
			return nil, f.inspectErr
		}
		if f.status == "" {
			return nil, &docker.ExitError{Code: 1, Stderr: "error: sandbox not found: " + name + "\n"}
		}
		return []byte(fmt.Sprintf(`{"name":%q,"status":%q,"config":{"labels":{"pipod":"vm"}}}`, name, f.status)), nil
	case "image":
		if !f.cached {
			return nil, &docker.ExitError{Code: 1, Stderr: "error: image not found: " + name}
		}
		return []byte("{}"), nil
	case "exec":
		return []byte(f.idle), nil
	default:
		panic(args[0])
	}
}

func (f *fakeMSB) Run(ctx context.Context, stdio docker.Stdio, args ...string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.calls = append(f.calls, args)
	switch args[0] {
	case "load":
		if f.loadErr != nil {
			return f.loadErr
		}
		b, err := io.ReadAll(stdio.In)
		f.archive = string(b)
		return err
	case "modify":
		return f.modifyErr
	case "create", "start", "resume":
		f.status = "Running"
	case "stop":
		f.status = "Stopped"
	case "exec":
		if slices.Contains(args, "root") || stdio.Out == nil {
			return nil
		}
		if stdio.In != nil {
			b, _ := io.ReadAll(stdio.In)
			f.stdin = string(b)
		}
		fmt.Fprint(stdio.Out, "agent output")
		if f.exit != 0 {
			return &docker.ExitError{Code: f.exit}
		}
	default:
		panic(args[0])
	}
	fmt.Fprint(stdio.Out, "progress")
	return nil
}

func (f *fakeMSB) call(sub string) []string {
	for _, c := range f.calls {
		if c[0] == sub {
			return c
		}
	}
	return nil
}

func (f *fakeMSB) session() []string {
	for _, c := range f.calls {
		if c[0] == "exec" && slices.Contains(c, "ubuntu") && !slices.Contains(c, "test") {
			return c
		}
	}
	return nil
}

func TestVMCreate(t *testing.T) {
	e, f := newVMEnv(t)
	e.app.Stdin = strings.NewReader("prompt")
	f.exit = 17
	if code := e.run("codex", "-nn", "--no-tty", "--no-cache", "--", "exec", "a b"); code != 17 {
		t.Fatalf("exit %d: %s", code, e.errOut.String())
	}
	if f.archive != "test image archive" || !strings.Contains(string(e.docker.Dockerfile), "@openai/codex") || !slices.Contains(e.docker.Calls("build")[0], "--no-cache") {
		t.Fatal("image transfer failed")
	}
	create := strings.Join(f.call("create"), " ")
	for _, want := range []string{
		"--local", "--net host", "--pull never", "--memory 8G",
		fmt.Sprintf("--cpus %d ", min(runtime.NumCPU(), math.MaxUint8)),
		"--user ubuntu", "--workdir /workspace", "CODEX_HOME=/home/ubuntu/.codex",
		e.ws + ":/workspace:", "host-perms=mirror",
		"/codex/vm-nonet/state/installation_id:/home/ubuntu/.codex/installation_id",
		"pipod-codex:" + strings.Repeat("a", 64),
	} {
		if !strings.Contains(create, want) {
			t.Errorf("missing %s in %s", want, create)
		}
	}
	if strings.Count(create, "--mount-file ") != 2 || strings.Count(create, "--mount-dir ") != 7 {
		t.Fatal(create)
	}
	session := f.session()
	for _, arg := range []string{"PIPOD_NO_TTY=1", "PIPOD_NO_NETWORK=1", "--no-tty", "a b"} {
		if !slices.Contains(session, arg) {
			t.Errorf("missing session argument %q", arg)
		}
	}
	if f.status != "Stopped" || f.stdin != "prompt" || e.out.String() != "agent output" {
		t.Fatalf("unexpected session result %s %q %q", f.status, f.stdin, e.out.String())
	}
}

func TestVMReuseWithoutDocker(t *testing.T) {
	for _, tc := range []struct{ cmd, status, start, last string }{
		{"bash", "Stopped", "start", "bash"},
		{"update", "Paused", "resume", "--self"},
		{"claude", "Running", "", "claude"},
	} {
		t.Run(tc.cmd, func(t *testing.T) {
			e, f := newVMEnv(t)
			f.status = tc.status
			f.idle = "busy"
			e.app.DockerAvailable = func() bool { return false }
			if code := e.run(tc.cmd); code != 0 {
				t.Fatal(e.errOut.String())
			}
			if len(e.docker.Calls("")) != 0 || f.call("create") != nil || f.status != "Running" || tc.start != "" && f.call(tc.start) == nil {
				t.Fatalf("unexpected lifecycle: %v", f.calls)
			}
			cmd := f.session()
			if len(cmd) == 0 || cmd[len(cmd)-1] != tc.last || slices.Contains(cmd, "--tty") != (tc.cmd != "update") {
				t.Fatalf("unexpected exec %v", cmd)
			}
			if e.run("stop", tc.cmd) != 0 || f.status != "Stopped" {
				t.Fatal("explicit stop failed")
			}
		})
	}
}

func TestVMRecreateCached(t *testing.T) {
	e, f := newVMEnv(t)
	f.status = "Stopped"
	f.cached = true
	if e.run("-r") != 0 {
		t.Fatal(e.errOut.String())
	}
	if !slices.Contains(f.call("create"), "--replace") || len(e.docker.Calls("save")) != 0 || f.call("load") != nil {
		t.Fatal("expected atomic replace with cached import")
	}
}

func TestVMFailureBeforeCreate(t *testing.T) {
	for _, failure := range []string{"inspect", "save", "load", "update"} {
		t.Run(failure, func(t *testing.T) {
			e, f := newVMEnv(t)
			args := []string{"-r"}
			switch failure {
			case "inspect":
				f.inspectErr = &docker.ExitError{Code: 1, Stderr: "unavailable"}
			case "save":
				e.docker.Fail = map[string]int{"save": 2}
			case "load":
				f.loadErr = errors.New("load failed")
			case "update":
				args = []string{"update"}
			}
			if e.run(args...) == 0 || f.call("create") != nil || f.call("exec") != nil {
				t.Fatal("continued after failure")
			}
		})
	}
}

func TestVMStaysRunningWithAnotherSession(t *testing.T) {
	e, f := newVMEnv(t)
	f.status = "Running"
	dir := filepath.Join(e.home, ".pipod", "workspaces", e.slug, "pi", "vm")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	lease, err := e.app.vmLock(t.Context(), filepath.Join(dir, "sessions.lock"), syscall.LOCK_SH)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Close()
	if e.run() != 0 || f.call("stop") != nil {
		t.Fatal("stopped another session")
	}
}

func TestVMRuntimeSetup(t *testing.T) {
	e, f := newVMEnv(t)
	e.app.EnsureVM = func(context.Context) error { return errors.New("download failed") }
	for _, arg := range []string{"--help", "--version"} {
		if e.run(arg) != 0 {
			t.Fatalf("%s attempted runtime setup", arg)
		}
	}
	if e.run() == 0 || len(f.calls) != 0 || !strings.Contains(e.errOut.String(), "download failed") {
		t.Fatal("runtime setup failure was ignored")
	}
}

func TestVMConfigExcludesHostRuntime(t *testing.T) {
	e, f := newVMEnv(t)
	if e.run() != 0 {
		t.Fatal(e.errOut.String())
	}
	mounts := strings.Join(f.call("create"), " ")
	if strings.Contains(mounts, e.home+"/.pipod:") || !strings.Contains(mounts, e.home+"/.pipod/agent:/home/ubuntu/.pi/agent:") {
		t.Fatal(mounts)
	}
}

func TestVMSymlinkedWorkspace(t *testing.T) {
	e, f := newVMEnv(t)
	root := t.TempDir()
	target := filepath.Join(root, "cloud", "Dropbox")
	if err := os.MkdirAll(filepath.Join(target, "Projects", "pipod"), 0755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "Dropbox")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	e.app.Workspace = filepath.Join(link, "Projects", "pipod")
	if e.run("codex") != 0 {
		t.Fatal(e.errOut.String())
	}
	args := f.call("create")
	found := false
	for _, arg := range args {
		workspace := strings.HasPrefix(arg, e.app.Workspace+":/workspace:")
		if strings.Contains(arg, "follow-root-symlinks") != workspace {
			t.Errorf("unexpected symlink policy: %s", arg)
		}
		found = found || workspace
	}
	if !found {
		t.Fatal("missing logical workspace mount")
	}
}

func TestVMGlobalDefaults(t *testing.T) {
	e, f := newVMEnv(t)
	path := filepath.Join(e.home, ".pipod", "config.json")
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"vm":{"cpus":3,"memory":"2G","disk":"12G"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if e.run("codex", "--memory", "3G") != 0 {
		t.Fatal(e.errOut.String())
	}
	create := strings.Join(f.call("create"), " ")
	if !strings.Contains(create, "--cpus 3 --memory 3G --root-disk 12G") {
		t.Fatal(create)
	}
	f.calls = nil
	if e.run("codex", "--disk=16G") != 0 {
		t.Fatal(e.errOut.String())
	}
	modify := f.call("modify")
	if !slices.Equal(modify, []string{"modify", "--local", "pipod-codex-" + e.slug, "--root-disk", "16G"}) {
		t.Fatal(modify)
	}
	if f.call("start") == nil || f.call("create") != nil {
		t.Fatal("expected in-place resize before restart")
	}
	f.calls = nil
	if e.run("codex") != 0 || f.call("modify") != nil {
		t.Fatal("reapplied defaults on reuse")
	}
	f.calls = nil
	if e.run("codex", "-r") != 0 || !strings.Contains(strings.Join(f.call("create"), " "), "--cpus 3 --memory 2G --root-disk 12G") {
		t.Fatal("recreation should use current defaults")
	}
}

func TestVMResizeFailure(t *testing.T) {
	e, f := newVMEnv(t)
	f.status = "Running"
	f.modifyErr = errors.New("restart needed")
	if e.run("--memory", "16G") == 0 {
		t.Fatal("resize error ignored")
	}
	if !slices.Contains(f.call("modify"), "--wait") || f.call("stop") != nil || f.call("create") != nil || f.call("exec") != nil {
		t.Fatalf("unexpected calls: %v", f.calls)
	}
}

func TestVMInvalidGlobalConfig(t *testing.T) {
	e, f := newVMEnv(t)
	path := filepath.Join(e.home, ".pipod", "config.json")
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"vm":{"memory":"bad"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if e.run() == 0 || !strings.Contains(e.errOut.String(), path) || f.call("create") != nil || len(e.docker.Calls("")) != 0 {
		t.Fatal("invalid config should fail before build")
	}
}
