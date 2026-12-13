package app

import (
	"bytes"
	"context"
	"io"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/perk11/pipod/internal/agent"
	"github.com/perk11/pipod/internal/docker"
	"github.com/perk11/pipod/internal/docker/dockertest"
	"github.com/perk11/pipod/internal/hostenv"
)

// env is a pipod wired to a fake Docker and a throwaway home and workspace.
type env struct {
	t      *testing.T
	app    *App
	docker *dockertest.Fake
	out    bytes.Buffer
	errOut bytes.Buffer
	home   string
	ws     string
	slug   string
	sleeps int
	// hangupIgnoredAt is how many docker calls had been made when pipod
	// started ignoring SIGHUP, or -1 if it never did.
	hangupIgnoredAt int
}

func newEnv(t *testing.T) *env {
	t.Helper()
	e := &env{t: t, home: t.TempDir(), ws: t.TempDir(), hangupIgnoredAt: -1}
	e.slug = strings.NewReplacer("/", "_", ".", "_").Replace(e.ws)
	// Busy by default, so reusing a running container doesn't wait for a stop
	// and the session doesn't end in an auto-stop.
	e.docker = &dockertest.Fake{Processes: 3}
	e.app = &App{
		Docker:          docker.Client{Runner: e.docker},
		DockerAvailable: func() bool { return true },
		Stdin:           strings.NewReader(""),
		Stdout:          &e.out,
		Stderr:          &e.errOut,
		Home:            e.home,
		Workspace:       e.ws,
		UID:             os.Getuid(),
		GID:             os.Getgid(),
		EtcDir:          t.TempDir(),
		GitIdentity:     func(string) []hostenv.GitSetting { return nil },
		Version:         "v1.2.3-test",
		RunHost:         func(io.Writer, string, ...string) error { t.Error("unexpected host command"); return nil },
		Sleep: func(ctx context.Context, _ time.Duration) error {
			e.sleeps++
			return ctx.Err()
		},
		IgnoreHangup: func() {
			if e.hangupIgnoredAt < 0 {
				e.hangupIgnoredAt = e.count("")
			}
		},
	}
	return e
}

func (e *env) run(args ...string) int {
	e.t.Helper()
	return e.app.Run(context.Background(), args)
}

func (e *env) container(status string) *env {
	e.docker.Container = &docker.Container{Status: status, Init: true}
	return e
}

func (e *env) count(sub string) int {
	return len(e.docker.Calls(sub))
}

// sessionExec returns the one interactive exec, i.e. the agent or shell.
func (e *env) sessionExec() dockertest.ExecCall {
	e.t.Helper()
	var sessions []dockertest.ExecCall
	for _, c := range e.docker.ExecCalls() {
		if len(c.Flags) > 0 {
			sessions = append(sessions, c)
		}
	}
	if len(sessions) != 1 {
		e.t.Fatalf("want exactly one session exec, got %v", sessions)
	}
	return sessions[0]
}

func (e *env) wantOut(substr string) {
	e.t.Helper()
	if !strings.Contains(e.out.String(), substr) {
		e.t.Errorf("stdout = %q\nwant it to contain %q", e.out.String(), substr)
	}
}

// wantNoComplaint checks that pipod reported no warning or error of its own.
func (e *env) wantNoComplaint() {
	e.t.Helper()
	if strings.Contains(e.errOut.String(), "pipod:") {
		e.t.Errorf("stderr = %q\nwant no pipod warning or error", e.errOut.String())
	}
}

func (e *env) wantErr(substr string) {
	e.t.Helper()
	if !strings.Contains(e.errOut.String(), substr) {
		e.t.Errorf("stderr = %q\nwant it to contain %q", e.errOut.String(), substr)
	}
}

func wantCode(t *testing.T, got, want int) {
	t.Helper()
	if got != want {
		t.Fatalf("exit code = %d, want %d", got, want)
	}
}

// --- top level ---

func TestHelp(t *testing.T) {
	for _, flag := range []string{"-h", "--help"} {
		e := newEnv(t)
		e.app.DockerAvailable = func() bool { return false }
		wantCode(t, e.run(flag), 0)
		e.wantOut("Usage: pipod [claude|codex|junie]")
		if e.count("") != 0 {
			t.Errorf("help called docker: %v", e.docker.Calls(""))
		}
	}
}

func TestVersion(t *testing.T) {
	e := newEnv(t)
	e.app.DockerAvailable = func() bool { return false }
	wantCode(t, e.run("--version"), 0)
	if got := e.out.String(); got != "pipod v1.2.3-test\n" || e.count("") != 0 {
		t.Errorf("stdout = %q, docker calls = %v", got, e.docker.Calls(""))
	}
}

func TestUnknownOption(t *testing.T) {
	e := newEnv(t)
	wantCode(t, e.run("--bogus"), 1)
	e.wantErr("pipod: unknown option: --bogus")
	e.wantErr("Usage: pipod")
	if e.out.Len() != 0 || e.count("") != 0 {
		t.Errorf("stdout = %q, docker calls = %v", e.out.String(), e.docker.Calls(""))
	}
}

func TestDockerNotInstalled(t *testing.T) {
	e := newEnv(t)
	e.app.DockerAvailable = func() bool { return false }
	wantCode(t, e.run(), 1)
	e.wantErr("pipod: Docker is not installed (or not on PATH).")
	if _, err := os.Stat(e.home + "/.pipod"); err == nil {
		t.Error("state was created without docker")
	}
}

func TestLegacyStateIsMigratedBeforeAnythingElse(t *testing.T) {
	e := newEnv(t).container(docker.StatusExited)
	if err := os.MkdirAll(e.home+"/.pi/pipod/agent", 0o755); err != nil {
		t.Fatal(err)
	}
	wantCode(t, e.run("stop"), 0)
	if _, err := os.Stat(e.home + "/.pipod/agent"); err != nil {
		t.Errorf("legacy state was not moved: %v", err)
	}
}

// --- stop ---

func TestStop(t *testing.T) {
	cases := []struct {
		status string
		code   int
		kills  int
		msg    string
	}{
		{"", 1, 0, "does not exist"},
		{docker.StatusRunning, 0, 1, "Stopping pipod-"},
		{docker.StatusPaused, 0, 1, "Stopping pipod-"},
		{docker.StatusCreated, 0, 1, "Stopping pipod-"},
		{docker.StatusExited, 0, 0, "is not running"},
		{docker.StatusDead, 0, 0, "is not running"},
	}
	for _, c := range cases {
		t.Run("status="+c.status, func(t *testing.T) {
			e := newEnv(t)
			if c.status != "" {
				e.container(c.status)
			}
			wantCode(t, e.run("stop"), c.code)
			if e.count("kill") != c.kills {
				t.Errorf("kills = %d, want %d", e.count("kill"), c.kills)
			}
			e.wantErr(c.msg)
			for _, sub := range []string{"build", "run", "network", "exec", "start"} {
				if e.count(sub) != 0 {
					t.Errorf("stop called docker %s", sub)
				}
			}
			if _, err := os.Stat(e.home + "/.pipod"); err == nil {
				t.Error("stop created host state")
			}
		})
	}
}

// dockerDown makes the fake fail like a docker CLI that can't reach its daemon.
func (e *env) dockerDown(subs ...string) *env {
	e.docker.Fail = map[string]int{}
	for _, sub := range subs {
		e.docker.Fail[sub] = 1
	}
	e.docker.FailStderr = "Cannot connect to the Docker daemon at unix:///var/run/docker.sock.\n"
	return e
}

func TestDockerFailureIsNotMistakenForAMissingContainer(t *testing.T) {
	for _, args := range [][]string{{"stop"}, {"update"}, nil} {
		e := newEnv(t).container(docker.StatusRunning).dockerDown("inspect")
		wantCode(t, e.run(args...), 1)
		e.wantErr("pipod: inspecting container pipod-" + e.slug + ": Cannot connect to the Docker daemon")
		if strings.Contains(e.errOut.String(), "does not exist") {
			t.Errorf("%v: stderr = %q", args, e.errOut.String())
		}
		// In particular, no new container is built over the one that is there.
		if e.count("") != 1 {
			t.Errorf("%v: carried on after a failed inspect: %v", args, e.docker.Calls(""))
		}
	}
}

func TestStopTargetsTheRightContainer(t *testing.T) {
	cases := []struct {
		args []string
		want string
	}{
		{[]string{"stop"}, "pipod-%s"},
		{[]string{"claude", "stop"}, "pipod-claude-%s"},
		{[]string{"codex", "stop"}, "pipod-codex-%s"},
		{[]string{"junie", "stop"}, "pipod-junie-%s"},
		{[]string{"-nn", "stop"}, "pipod-%s-nonet"},
		{[]string{"stop", "claude", "-nn"}, "pipod-claude-%s-nonet"},
	}
	for _, c := range cases {
		e := newEnv(t).container(docker.StatusRunning)
		want := strings.Replace(c.want, "%s", e.slug, 1)
		wantCode(t, e.run(c.args...), 0)
		if got := e.docker.Calls("kill"); !reflect.DeepEqual(got, [][]string{{"kill", want}}) {
			t.Errorf("%v: kill calls = %v, want %s", c.args, got, want)
		}
		if got := e.docker.Calls("inspect")[0]; got[len(got)-1] != want {
			t.Errorf("%v: inspected %v, want %s", c.args, got, want)
		}
	}
}

// --- update ---

func TestUpdateRunsTheAgentsSelfUpdate(t *testing.T) {
	cases := []struct {
		args      []string
		container string
		cmd       []string
		label     string
	}{
		{[]string{"update"}, "pipod-%s", []string{"sudo", "-H", "pi", "update", "--self"}, "pi"},
		{[]string{"claude", "update"}, "pipod-claude-%s", []string{"sudo", "-H", "claude", "update"}, "Claude Code"},
		{[]string{"codex", "update"}, "pipod-codex-%s", []string{"sudo", "-H", "codex", "update"}, "Codex CLI"},
		{[]string{"junie", "update"}, "pipod-junie-%s", []string{"junie", "update"}, "Junie CLI"},
	}
	for _, c := range cases {
		e := newEnv(t).container(docker.StatusRunning)
		wantCode(t, e.run(c.args...), 0)
		name := strings.Replace(c.container, "%s", e.slug, 1)
		want := []dockertest.ExecCall{{Flags: []string{}, Container: name, Cmd: c.cmd}}
		if got := e.docker.ExecCalls(); !reflect.DeepEqual(got, want) {
			t.Errorf("%v: exec calls = %+v, want %+v", c.args, got, want)
		}
		e.wantErr("Updating " + c.label + " inside " + name)
		for _, sub := range []string{"build", "run", "network", "start", "unpause", "kill", "rm"} {
			if e.count(sub) != 0 {
				t.Errorf("%v: update called docker %s", c.args, sub)
			}
		}
	}
}

func TestUpdateBringsTheContainerUpFirst(t *testing.T) {
	cases := []struct {
		status string
		sub    string
		msg    string
	}{
		{docker.StatusExited, "start", "Starting container pipod-"},
		{docker.StatusDead, "start", "Starting container pipod-"},
		{docker.StatusCreated, "start", "Starting container pipod-"},
		{docker.StatusPaused, "unpause", "Unpausing container pipod-"},
	}
	for _, c := range cases {
		e := newEnv(t).container(c.status)
		wantCode(t, e.run("update"), 0)
		if e.count(c.sub) != 1 || e.count("exec") != 1 {
			t.Errorf("%s: %s calls = %d, exec calls = %d", c.status, c.sub, e.count(c.sub), e.count("exec"))
		}
		e.wantErr(c.msg)
	}
}

func TestUpdatePreparesHostStateBeforeStartingTheContainer(t *testing.T) {
	e := newEnv(t).container(docker.StatusExited)
	history := e.home + "/.pipod/workspaces/" + e.slug + "/claude/history.jsonl"
	// What docker leaves behind when it starts a container whose state tree
	// was deleted: a directory where the file mount's source should be.
	if err := os.MkdirAll(history, 0o755); err != nil {
		t.Fatal(err)
	}
	var atStart os.FileInfo
	e.docker.Before = func(_ *dockertest.Fake, args []string) {
		if args[0] == "start" {
			atStart, _ = os.Stat(history)
		}
	}
	wantCode(t, e.run("claude", "update"), 0)
	if atStart == nil || !atStart.Mode().IsRegular() {
		t.Errorf("history.jsonl at docker start = %v, want a regular file", atStart)
	}
}

func TestUpdateStopsAContainerNothingElseIsUsing(t *testing.T) {
	cases := []struct {
		status    string
		processes int
		stops     bool
	}{
		{docker.StatusExited, 2, true},
		{docker.StatusPaused, 2, true},
		// Another pipod has a session in it.
		{docker.StatusRunning, 3, false},
	}
	for _, c := range cases {
		e := newEnv(t).container(c.status)
		e.docker.Processes = c.processes
		e.docker.Exec = func([]string, docker.Stdio) int { return 3 }
		wantCode(t, e.run("update"), 3)
		if stopped := e.count("kill") == 1; stopped != c.stops {
			t.Errorf("%s with %d processes: stopped = %v, want %v", c.status, c.processes, stopped, c.stops)
		}
	}
}

func TestUpdateWithoutContainer(t *testing.T) {
	e := newEnv(t)
	wantCode(t, e.run("claude", "update"), 1)
	e.wantErr("does not exist")
	e.wantErr("to upgrade Claude Code")
	if e.count("exec")+e.count("start")+e.count("unpause") != 0 {
		t.Errorf("docker calls = %v", e.docker.Calls(""))
	}
}

func TestUpdateNoNetworkWarns(t *testing.T) {
	e := newEnv(t).container(docker.StatusRunning)
	wantCode(t, e.run("-nn", "update"), 0)
	e.wantErr("no Internet access")
	if got := e.docker.ExecCalls()[0].Container; !strings.HasSuffix(got, "-nonet") {
		t.Errorf("container = %s", got)
	}
}

func TestUpdatePropagatesTheUpdatersExitCode(t *testing.T) {
	e := newEnv(t).container(docker.StatusRunning)
	e.docker.Exec = func([]string, docker.Stdio) int { return 7 }
	wantCode(t, e.run("update"), 7)
	// The updater's own failure needs no pipod error.
	e.wantNoComplaint()
}

func TestUpdateFailsWhenTheContainerWontStart(t *testing.T) {
	e := newEnv(t).container(docker.StatusExited)
	e.docker.Fail = map[string]int{"start": 125}
	wantCode(t, e.run("update"), 125)
	e.wantErr("pipod: starting pipod-")
	if e.count("exec") != 0 {
		t.Error("update ran in a container that failed to start")
	}
}

// --- session: the exec ---

func TestSessionExec(t *testing.T) {
	codex, _ := agent.Lookup("codex")
	codexCmd := func(args ...string) []string {
		return append(slices.Clone(codex.RunCmd), args...)
	}
	cases := []struct {
		name  string
		args  []string
		flags []string
		cmd   []string
	}{
		{"pi with no args", nil, []string{"-it"}, []string{"pi"}},
		{"-- forwards args verbatim", []string{"--", "--print", "hello world"}, []string{"-it"}, []string{"pi", "--print", "hello world"}},
		{"--no-tty drops the pseudo-tty", []string{"--no-tty", "--", "--print", "summary"}, []string{"-i", "--env=PIPOD_NO_TTY=1"}, []string{"pi", "--print", "summary"}},
		{"codex plain", []string{"codex"}, []string{"-it"}, codexCmd()},
		{"codex offline", []string{"codex", "-nn"}, []string{"-it", "--env=PIPOD_NO_NETWORK=1"}, codexCmd()},
		{"codex piped", []string{"codex", "--no-tty", "--", "exec", "task"}, []string{"-i", "--env=PIPOD_NO_TTY=1"}, codexCmd("exec", "task")},
		{"codex resume picker", []string{"codex", "--", "resume"}, []string{"-it"}, codexCmd("resume")},
		{"codex resume latest", []string{"codex", "--", "resume", "--last"}, []string{"-it"}, codexCmd("resume", "--last")},
		{"codex explicit flag passed once", []string{"codex", "--", "--yolo", "resume", "session name"}, []string{"-it"}, codexCmd("--yolo", "resume", "session name")},
		{"claude", []string{"claude", "--", "--permission-mode", "plan"}, []string{"-it"}, []string{"claude", "--permission-mode", "plan"}},
		{"junie", []string{"junie", "--", "--plan"}, []string{"-it"}, []string{"junie", "--plan"}},
		{"bash gets the extra args", []string{"bash", "--", "-c", "echo hi"}, []string{"-it"}, []string{"bash", "-c", "echo hi"}},
		{"bash with --no-tty", []string{"--no-tty", "bash"}, []string{"-i"}, []string{"bash"}},
		{"bash in another agent's container", []string{"claude", "bash"}, []string{"-it"}, []string{"bash"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t).container(docker.StatusRunning)
			wantCode(t, e.run(c.args...), 0)
			got := e.sessionExec()
			if !reflect.DeepEqual(got.Flags, c.flags) || !reflect.DeepEqual(got.Cmd, c.cmd) {
				t.Errorf("exec = %+v, want flags %v cmd %v", got, c.flags, c.cmd)
			}
			for _, sub := range []string{"build", "run", "rm", "start", "kill"} {
				if e.count(sub) != 0 {
					t.Errorf("reusing a running container called docker %s", sub)
				}
			}
		})
	}
}

func TestSessionContainerNames(t *testing.T) {
	cases := map[string][]string{
		"pipod-%s":              nil,
		"pipod-claude-%s-nonet": {"claude", "-nn", "--", "foo"},
		"pipod-junie-%s":        {"junie", "--", "task"},
		"pipod-codex-%s":        {"codex", "bash"},
	}
	for pattern, args := range cases {
		e := newEnv(t).container(docker.StatusRunning)
		wantCode(t, e.run(args...), 0)
		if got, want := e.sessionExec().Container, strings.Replace(pattern, "%s", e.slug, 1); got != want {
			t.Errorf("%v: container = %s, want %s", args, got, want)
		}
	}
}

func TestSessionMessages(t *testing.T) {
	e := newEnv(t).container(docker.StatusRunning)
	e.run("claude")
	e.wantErr("Starting a new Claude Code session inside pipod-claude-" + e.slug + " container")

	e = newEnv(t).container(docker.StatusRunning)
	e.run("bash")
	e.wantErr("Opening bash shell inside pipod-" + e.slug + " container")
}

func TestSessionIsAttachedToPipodsStdio(t *testing.T) {
	e := newEnv(t).container(docker.StatusRunning)
	e.app.Stdin = strings.NewReader("piped input")
	e.docker.Exec = func(cmd []string, stdio docker.Stdio) int {
		if cmd[0] != "pi" {
			return 1
		}
		in, _ := io.ReadAll(stdio.In)
		io.WriteString(stdio.Out, "agent saw: "+string(in))
		io.WriteString(stdio.Err, "agent stderr")
		return 0
	}
	wantCode(t, e.run("--no-tty"), 0)
	// Nothing of pipod's own is mixed into the agent's output.
	if got := e.out.String(); got != "agent saw: piped input" {
		t.Errorf("stdout = %q, want only the agent's output", got)
	}
	e.wantErr("agent stderr")
	e.wantErr("Starting a new pi session")
}

func TestSessionPropagatesTheAgentsExitCodeAndStillAutoStops(t *testing.T) {
	e := newEnv(t).container(docker.StatusRunning)
	e.docker.Exec = func(cmd []string, _ docker.Stdio) int {
		if cmd[0] == "pi" {
			e.docker.Processes = 2
			return 42
		}
		return 0
	}
	wantCode(t, e.run(), 42)
	if e.count("kill") != 1 {
		t.Error("the idle container was left running after a failed session")
	}
	// The agent's own failure needs no pipod error.
	e.wantNoComplaint()
}

// --- session: bringing an existing container up ---

func TestSessionRevivesAStoppedContainer(t *testing.T) {
	cases := []struct {
		status string
		sub    string
		msg    string
	}{
		{docker.StatusExited, "start", "Starting container pipod-"},
		{docker.StatusDead, "start", "Starting container pipod-"},
		{docker.StatusCreated, "start", "Starting container pipod-"},
		{docker.StatusPaused, "unpause", "Unpausing container pipod-"},
	}
	for _, c := range cases {
		e := newEnv(t).container(c.status)
		wantCode(t, e.run(), 0)
		if e.count(c.sub) != 1 || e.count("build")+e.count("run") != 0 || e.sleeps != 0 {
			t.Errorf("%s: %s calls = %d, sleeps = %d, all calls = %v", c.status, c.sub, e.count(c.sub), e.sleeps, e.docker.Calls(""))
		}
		e.wantErr(c.msg)
		e.sessionExec()
	}
}

func TestSessionWaitsForAStopInProgress(t *testing.T) {
	// Running but idle: the previous pipod's background kill is about to land.
	e := newEnv(t).container(docker.StatusRunning)
	e.docker.Processes = 2
	inspects := 0
	e.docker.Before = func(f *dockertest.Fake, args []string) {
		if args[0] == "inspect" {
			if inspects++; inspects == 4 {
				f.Container.Status = docker.StatusExited
			}
		}
	}
	wantCode(t, e.run(), 0)
	e.wantErr("Waiting for pipod-" + e.slug + " to finish stopping")
	if strings.Count(e.errOut.String(), "Waiting for") != 1 {
		t.Errorf("the wait was announced more than once: %q", e.errOut.String())
	}
	if e.sleeps != 2 || e.count("start") != 1 {
		t.Errorf("sleeps = %d, start calls = %d", e.sleeps, e.count("start"))
	}
	e.sessionExec()
}

func TestSessionStopsWaitingForAnIdleContainerThatStaysUp(t *testing.T) {
	e := newEnv(t).container(docker.StatusRunning)
	e.docker.Processes = 2
	e.docker.Exec = func(cmd []string, _ docker.Stdio) int {
		if cmd[0] == "pi" {
			e.docker.Processes = 3
		}
		return 0
	}
	wantCode(t, e.run(), 0)
	if e.sleeps != stopGracePolls {
		t.Errorf("sleeps = %d, want %d", e.sleeps, stopGracePolls)
	}
	e.sessionExec()
}

func TestSessionWaitsOutATransitionalState(t *testing.T) {
	e := newEnv(t).container("restarting")
	inspects := 0
	e.docker.Before = func(f *dockertest.Fake, args []string) {
		if args[0] == "inspect" {
			if inspects++; inspects == 5 {
				f.Container.Status = docker.StatusRunning
			}
		}
	}
	wantCode(t, e.run(), 0)
	e.wantErr("to reach a stable state")
	if e.sleeps != 3 {
		t.Errorf("sleeps = %d, want 3", e.sleeps)
	}
	e.sessionExec()
}

func TestSessionFailsIfTheContainerVanishesWhileWaiting(t *testing.T) {
	e := newEnv(t).container("removing")
	inspects := 0
	e.docker.Before = func(f *dockertest.Fake, args []string) {
		if args[0] == "inspect" {
			if inspects++; inspects == 3 {
				f.Container = nil
			}
		}
	}
	wantCode(t, e.run(), 1)
	e.wantErr("disappeared")
	if e.count("exec") != 0 {
		t.Error("a session was started without a container")
	}
}

func TestInterruptWhileWaitingExits130(t *testing.T) {
	e := newEnv(t).container("restarting")
	ctx, cancel := context.WithCancel(context.Background())
	e.app.Sleep = func(ctx context.Context, _ time.Duration) error {
		cancel()
		return ctx.Err()
	}
	wantCode(t, e.app.Run(ctx, nil), 130)
	if e.count("exec") != 0 {
		t.Errorf("exec calls = %d", e.count("exec"))
	}
	e.wantNoComplaint()
}

// --- session: auto-stop ---

func TestAutoStop(t *testing.T) {
	cases := []struct {
		name      string
		init      bool
		processes int
		stops     bool
	}{
		{"only init + sleep remain", true, 2, true},
		{"a session process is still alive", true, 3, false},
		{"legacy container without --init: init-sized count is busy", false, 2, false},
		{"legacy container without --init: just the sleep", false, 1, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// Entering through an exited container skips the wait-for-stop loop.
			e := newEnv(t).container(docker.StatusExited)
			e.docker.Container.Init = c.init
			e.docker.Processes = c.processes
			wantCode(t, e.run(), 0)
			stopped := e.count("kill") == 1
			if stopped != c.stops {
				t.Errorf("stopped = %v, want %v", stopped, c.stops)
			}
			if strings.Contains(e.errOut.String(), "Stopping pipod-") != c.stops {
				t.Errorf("stdout = %q", e.errOut.String())
			}
		})
	}
}

func TestAutoStopLeavesTheContainerRunningWhenItCantTell(t *testing.T) {
	e := newEnv(t).container(docker.StatusExited).dockerDown("top")
	wantCode(t, e.run(), 0)
	if e.count("kill") != 0 {
		t.Error("the container was killed without knowing that nothing else was using it")
	}
	e.wantErr("pipod: warning: couldn't tell whether pipod-" + e.slug + " is idle, so it is left running: ")
	e.wantErr("Cannot connect to the Docker daemon")
}

func TestAutoStopIgnoresAContainerThatHasAlreadyStopped(t *testing.T) {
	e := newEnv(t).container(docker.StatusRunning)
	e.docker.Exec = func(cmd []string, _ docker.Stdio) int {
		if cmd[0] == "pi" {
			// `pipod stop` from another terminal is what ended the session.
			e.docker.Container.Status = docker.StatusExited
			return 137
		}
		return 0
	}
	wantCode(t, e.run(), 137)
	if e.count("kill") != 0 || strings.Contains(e.errOut.String(), "Stopping") {
		t.Errorf("kills = %d, stderr = %q", e.count("kill"), e.errOut.String())
	}
	e.wantNoComplaint()
}

func TestSessionKeepsPollingWhileItCantListProcesses(t *testing.T) {
	// The stop may have landed between the inspect and the listing.
	e := newEnv(t).container(docker.StatusRunning).dockerDown("top")
	wantCode(t, e.run(), 0)
	if e.sleeps != stopGracePolls {
		t.Errorf("sleeps = %d, want %d", e.sleeps, stopGracePolls)
	}
	e.sessionExec()
}

// --- session: signals ---

// interruptAt returns a context that ends, as on a signal, during the first
// docker invocation that hit matches.
func (e *env) interruptAt(cause error, hit func(args []string) bool) context.Context {
	ctx, cancel := context.WithCancelCause(context.Background())
	e.docker.Before = func(_ *dockertest.Fake, args []string) {
		if hit(args) {
			cancel(cause)
		}
	}
	return ctx
}

func TestInterruptDuringStartupNeverStartsASession(t *testing.T) {
	dockerSub := func(sub string) func([]string) bool {
		return func(args []string) bool { return args[0] == sub }
	}
	inContainer := func(cmd string) func([]string) bool {
		return func(args []string) bool { return args[0] == "exec" && slices.Contains(args, cmd) }
	}
	cases := []struct {
		name   string
		status string
		args   []string
		at     func([]string) bool
		// stops is set where the container was up by then, and so is stopped again.
		stops bool
	}{
		{"image build", "", nil, dockerSub("build"), false},
		{"container creation", "", nil, dockerSub("run"), false},
		{"container start", docker.StatusExited, nil, dockerSub("start"), false},
		{"network probe", docker.StatusExited, []string{"-nn"}, inContainer("node"), true},
		{"git identity", docker.StatusExited, nil, inContainer("git"), true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t).withIdentity(ada...)
			if c.status != "" {
				e.container(c.status)
			}
			e.docker.Processes = 2
			e.docker.Exec = gitconfigExists(false)
			ctx := e.interruptAt(context.Canceled, c.at)
			wantCode(t, e.app.Run(ctx, c.args), 130)
			for _, call := range e.docker.ExecCalls() {
				if len(call.Flags) > 0 {
					t.Errorf("a session was started after the interrupt: %+v", call)
				}
			}
			// The step the signal landed in failed, but not for a reason worth reporting.
			e.wantNoComplaint()
			if strings.Contains(e.errOut.String(), "Starting a new") {
				t.Errorf("stderr = %q", e.errOut.String())
			}
			if stopped := e.count("kill") == 1; stopped != c.stops {
				t.Errorf("stopped = %v, want %v; calls = %v", stopped, c.stops, e.docker.Calls(""))
			}
		})
	}
}

func TestSignalDuringTheSessionStillAutoStops(t *testing.T) {
	e := newEnv(t).container(docker.StatusExited)
	e.docker.Processes = 2
	ctx, cancel := context.WithCancelCause(context.Background())
	e.docker.Exec = func(cmd []string, _ docker.Stdio) int {
		if cmd[0] == "pi" {
			// The terminal was closed: docker dies of the hangup as pipod is told of it.
			cancel(Interrupted{Signal: syscall.SIGHUP})
			return 129
		}
		return 0
	}
	wantCode(t, e.app.Run(ctx, nil), 129)
	if e.count("kill") != 1 {
		t.Errorf("the idle container was left running; calls = %v", e.docker.Calls(""))
	}
	// More hangups follow the first. The docker commands of the cleanup only
	// survive them if they were started with SIGHUP already ignored.
	calls := e.docker.Calls("")
	if at := e.hangupIgnoredAt; at < 1 || calls[at-1][0] != "exec" || calls[at][0] != "inspect" {
		t.Errorf("SIGHUP was ignored from call %d of %v, want from right after the session", at, calls)
	}
}

func TestInterruptExitStatusNamesTheSignal(t *testing.T) {
	for sig, want := range map[syscall.Signal]int{syscall.SIGINT: 130, syscall.SIGHUP: 129, syscall.SIGTERM: 143} {
		e := newEnv(t).container(docker.StatusRunning)
		ctx, cancel := context.WithCancelCause(context.Background())
		cancel(Interrupted{Signal: sig})
		wantCode(t, e.app.Run(ctx, nil), want)
		if e.count("") != 0 {
			t.Errorf("%v: docker was run after the signal: %v", sig, e.docker.Calls(""))
		}
		e.wantNoComplaint()
	}
}

// --- session: creating a container ---

func argsAfter(args []string, flag string) []string {
	var values []string
	for i, a := range args {
		if a == flag && i+1 < len(args) {
			values = append(values, args[i+1])
		}
	}
	return values
}

func TestCreate(t *testing.T) {
	e := newEnv(t)
	e.app.TZ = "Europe/Berlin"
	wantCode(t, e.run("claude"), 0)

	name := "pipod-claude-" + e.slug
	build := e.docker.Calls("build")
	wantBuild := []string{
		"build",
		"--build-arg", "HOST_UID=" + strconv.Itoa(os.Getuid()),
		"--build-arg", "HOST_GID=" + strconv.Itoa(os.Getgid()),
		"-t", "pipod-claude", "-",
	}
	if len(build) != 1 || !reflect.DeepEqual(build[0], wantBuild) {
		t.Errorf("build = %v\nwant    %v", build, wantBuild)
	}
	if !bytes.Contains(e.docker.Dockerfile, []byte("@anthropic-ai/claude-code")) {
		t.Errorf("docker build wasn't fed claude's Dockerfile on stdin: %q", e.docker.Dockerfile)
	}

	ws := e.home + "/.pipod/workspaces/" + e.slug + "/claude"
	wantRun := []string{
		"run", "-d", "--name", name, "--init", "--entrypoint", "sleep",
		"--add-host=host.docker.internal:host-gateway",
		"-e", "CLAUDE_CONFIG_DIR=/home/ubuntu/.claude",
		"-e", "TZ=Europe/Berlin",
		"-v", e.ws + ":/workspace",
		"-v", e.home + "/.pipod/claude:/home/ubuntu/.claude",
		"-v", ws + "/sessions:/home/ubuntu/.claude/projects",
		"-v", ws + "/file-history:/home/ubuntu/.claude/file-history",
		"-v", ws + "/history.jsonl:/home/ubuntu/.claude/history.jsonl",
		"-w", "/workspace", "pipod-claude", "infinity",
	}
	if got := e.docker.Calls("run"); len(got) != 1 || !reflect.DeepEqual(got[0], wantRun) {
		t.Errorf("run = %v\nwant  %v", got, wantRun)
	}

	// Every bind source exists before docker sees it; otherwise docker would
	// create it root-owned.
	for _, bind := range argsAfter(wantRun, "-v") {
		src, _, _ := strings.Cut(bind, ":")
		if _, err := os.Stat(src); err != nil {
			t.Errorf("bind source %s doesn't exist: %v", src, err)
		}
	}
	e.wantErr("Building a new container " + name)
	e.wantErr("Starting container " + name)
	if got := e.sessionExec(); !reflect.DeepEqual(got.Cmd, []string{"claude"}) {
		t.Errorf("session = %+v", got)
	}
	if e.count("network") != 0 {
		t.Error("a normal container touched docker networks")
	}
}

func TestCreateOrder(t *testing.T) {
	e := newEnv(t)
	wantCode(t, e.run(), 0)
	var subs []string
	for _, c := range e.docker.Calls("") {
		if len(subs) == 0 || subs[len(subs)-1] != c[0] {
			subs = append(subs, c[0])
		}
	}
	want := []string{"inspect", "build", "run", "exec", "inspect", "top"}
	if !reflect.DeepEqual(subs, want) {
		t.Errorf("docker call order = %v, want %v", subs, want)
	}
}

func TestCreateOptions(t *testing.T) {
	t.Run("--no-cache reaches docker build", func(t *testing.T) {
		e := newEnv(t)
		wantCode(t, e.run("--no-cache"), 0)
		if build := e.docker.Calls("build")[0]; build[1] != "--no-cache" {
			t.Errorf("build = %v", build)
		}
	})
	t.Run("no TZ env when the host zone is unknown", func(t *testing.T) {
		e := newEnv(t)
		wantCode(t, e.run(), 0)
		if env := argsAfter(e.docker.Calls("run")[0], "-e"); !reflect.DeepEqual(env, []string{"PI_CODING_AGENT_DIR=/home/ubuntu/.pi/agent"}) {
			t.Errorf("env = %v", env)
		}
	})
	t.Run("junie has no agent env", func(t *testing.T) {
		e := newEnv(t)
		wantCode(t, e.run("junie"), 0)
		if env := argsAfter(e.docker.Calls("run")[0], "-e"); len(env) != 0 {
			t.Errorf("env = %v", env)
		}
	})
	t.Run("a config override replaces claude's shared config mount", func(t *testing.T) {
		e := newEnv(t)
		override := e.home + "/.pipod/workspaces/" + e.slug + "/claude/config"
		if err := os.MkdirAll(override, 0o755); err != nil {
			t.Fatal(err)
		}
		wantCode(t, e.run("claude"), 0)
		binds := argsAfter(e.docker.Calls("run")[0], "-v")
		if !slices.Contains(binds, override+":/home/ubuntu/.claude") || slices.Contains(binds, e.home+"/.pipod/claude:/home/ubuntu/.claude") {
			t.Errorf("binds = %v", binds)
		}
	})
	t.Run("a config override is mounted alongside pi's shared config", func(t *testing.T) {
		e := newEnv(t)
		override := e.home + "/.pipod/workspaces/" + e.slug + "/pi/config"
		if err := os.MkdirAll(override, 0o755); err != nil {
			t.Fatal(err)
		}
		wantCode(t, e.run(), 0)
		binds := argsAfter(e.docker.Calls("run")[0], "-v")
		if !slices.Contains(binds, override+":/home/ubuntu/.pi/agent") || !slices.Contains(binds, e.home+"/.pipod:/home/ubuntu/.pi") {
			t.Errorf("binds = %v", binds)
		}
	})
}

func TestCreateFailures(t *testing.T) {
	t.Run("build", func(t *testing.T) {
		e := newEnv(t)
		e.docker.Fail = map[string]int{"build": 17}
		wantCode(t, e.run(), 17)
		e.wantErr("pipod: building image pipod-pi-coding-agent")
		if e.count("run")+e.count("exec") != 0 {
			t.Errorf("carried on after a failed build: %v", e.docker.Calls(""))
		}
	})
	t.Run("run", func(t *testing.T) {
		e := newEnv(t)
		e.docker.Fail = map[string]int{"run": 125}
		wantCode(t, e.run(), 125)
		e.wantErr("pipod: creating container pipod-")
		if e.count("exec") != 0 {
			t.Errorf("carried on after a failed run: %v", e.docker.Calls(""))
		}
	})
}

func TestRecreate(t *testing.T) {
	for _, flag := range []string{"-r", "--recreate"} {
		e := newEnv(t).container(docker.StatusRunning)
		wantCode(t, e.run(flag), 0)
		if e.count("rm") != 1 || e.count("build") != 1 || e.count("run") != 1 {
			t.Errorf("%s: calls = %v", flag, e.docker.Calls(""))
		}
		if got := e.docker.Calls("rm")[0]; !reflect.DeepEqual(got, []string{"rm", "-f", "pipod-" + e.slug}) {
			t.Errorf("rm = %v", got)
		}
	}
}

func TestBootstrapHappensBeforeTheContainerStarts(t *testing.T) {
	e := newEnv(t).container(docker.StatusExited)
	if err := os.MkdirAll(e.home+"/.pi/agent", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(e.home+"/.pi/agent/auth.json", []byte(`{"u":"localhost"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var seeded string
	e.docker.Before = func(_ *dockertest.Fake, args []string) {
		if args[0] == "start" {
			data, _ := os.ReadFile(e.home + "/.pipod/agent/auth.json")
			seeded = string(data)
		}
	}
	wantCode(t, e.run(), 0)
	if seeded != `{"u":"host.docker.internal"}` {
		t.Errorf("auth.json at docker start = %q", seeded)
	}
}

// --- session: mount drift ---

// driftedContainer leaves the user at a terminal with a container whose
// mounts are out of date.
func (e *env) driftedContainer() *env {
	e.app.StdinIsTerminal = true
	e.docker.Container = &docker.Container{Status: docker.StatusRunning, Init: true, Mounts: []docker.Bind{
		{Source: e.ws, Dest: "/workspace"},
		{Source: e.home + "/.pi/pipod", Dest: "/home/ubuntu/.pi"},
		{Source: "/var/lib/docker/volumes/x/_data", Dest: "/unrelated"},
	}}
	return e
}

func TestDriftPromptDefaultsToRecreate(t *testing.T) {
	for _, answer := range []string{"\n", "y\n", "y", "Yes\n", "  y \n"} {
		e := newEnv(t).driftedContainer()
		e.app.Stdin = strings.NewReader(answer)
		wantCode(t, e.run(), 0)
		name := "pipod-" + e.slug
		e.wantErr("Configuration for " + name + " is out of date:")
		e.wantErr("missing mount: " + e.home + "/.pipod -> /home/ubuntu/.pi\n")
		e.wantErr("missing mount: " + e.home + "/.pipod/workspaces/" + e.slug + "/pi/sessions -> /home/ubuntu/.pi/agent/sessions\n")
		e.wantErr("  extra mount: " + e.home + "/.pi/pipod -> /home/ubuntu/.pi\n")
		e.wantErr("Recreating " + name)
		e.wantErr("Recreate " + name + "? (Y/n) ")
		if strings.Contains(e.errOut.String(), "/unrelated") {
			t.Errorf("a mount pipod doesn't manage was reported: %q", e.errOut.String())
		}
		if e.count("rm") != 1 || e.count("build") != 1 || e.count("run") != 1 {
			t.Errorf("answer %q: calls = %v", answer, e.docker.Calls(""))
		}
	}
}

func TestDriftPromptDeclined(t *testing.T) {
	// The last one is input that ended without an answer, e.g. /dev/null.
	for _, answer := range []string{"n\n", "N\n", "no\n", " n\n", "\tNo\n", "n", ""} {
		e := newEnv(t).driftedContainer()
		e.app.Stdin = strings.NewReader(answer)
		wantCode(t, e.run(), 0)
		e.wantErr("Keeping pipod-" + e.slug)
		if e.count("rm")+e.count("build")+e.count("run") != 0 {
			t.Errorf("answer %q: calls = %v", answer, e.docker.Calls(""))
		}
		e.sessionExec()
	}
}

func TestDriftPromptLeavesTheRestOfStdinForTheSession(t *testing.T) {
	e := newEnv(t).driftedContainer()
	e.app.Stdin = strings.NewReader("n\nfor the agent\n")
	var agentInput string
	e.docker.Exec = func(cmd []string, stdio docker.Stdio) int {
		if cmd[0] == "pi" {
			in, _ := io.ReadAll(stdio.In)
			agentInput = string(in)
		}
		return 0
	}
	wantCode(t, e.run("--no-tty"), 0)
	if agentInput != "for the agent\n" {
		t.Errorf("agent stdin = %q", agentInput)
	}
}

func TestDriftWithoutATerminalKeepsTheContainerAndLeavesStdinAlone(t *testing.T) {
	e := newEnv(t).driftedContainer()
	e.app.StdinIsTerminal = false
	e.app.Stdin = strings.NewReader("fix the bug\nsecond line\n")
	var agentInput string
	e.docker.Exec = func(cmd []string, stdio docker.Stdio) int {
		if cmd[0] == "pi" {
			in, _ := io.ReadAll(stdio.In)
			agentInput = string(in)
		}
		return 0
	}
	wantCode(t, e.run("--no-tty"), 0)
	if agentInput != "fix the bug\nsecond line\n" {
		t.Errorf("agent stdin = %q, want all of pipod's", agentInput)
	}
	if e.count("rm")+e.count("build")+e.count("run") != 0 {
		t.Errorf("calls = %v", e.docker.Calls(""))
	}
	e.wantErr("missing mount: ")
	e.wantErr("pipod: warning: not asking whether to recreate pipod-" + e.slug + ", because stdin is not a terminal.")
	e.wantErr("Keeping pipod-" + e.slug)
	if strings.Contains(e.errOut.String(), "(Y/n)") {
		t.Errorf("prompted without a terminal: %q", e.errOut.String())
	}
}

func TestNoDriftNoPrompt(t *testing.T) {
	t.Run("mounts match", func(t *testing.T) {
		e := newEnv(t)
		wantCode(t, e.run("codex"), 0)
		e.errOut.Reset()
		wantCode(t, e.run("codex"), 0)
		if strings.Contains(e.errOut.String(), "out of date") || e.count("build") != 1 {
			t.Errorf("stdout = %q, builds = %d", e.errOut.String(), e.count("build"))
		}
	})
	t.Run("container reports no managed mounts", func(t *testing.T) {
		e := newEnv(t).container(docker.StatusRunning)
		wantCode(t, e.run(), 0)
		if strings.Contains(e.errOut.String(), "out of date") {
			t.Errorf("stdout = %q", e.errOut.String())
		}
	})
	t.Run("adding a config override is drift", func(t *testing.T) {
		e := newEnv(t)
		wantCode(t, e.run("claude"), 0)
		override := e.home + "/.pipod/workspaces/" + e.slug + "/claude/config"
		if err := os.MkdirAll(override, 0o755); err != nil {
			t.Fatal(err)
		}
		e.errOut.Reset()
		wantCode(t, e.run("claude"), 0)
		e.wantErr("missing mount: " + override + " -> /home/ubuntu/.claude\n")
		e.wantErr("  extra mount: " + e.home + "/.pipod/claude -> /home/ubuntu/.claude\n")
	})
}

func TestInterruptAtTheDriftPromptExits130(t *testing.T) {
	e := newEnv(t).driftedContainer()
	blocked, unblock := io.Pipe()
	defer unblock.Close()
	e.app.Stdin = blocked
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	wantCode(t, e.app.Run(ctx, nil), 130)
	if e.count("rm")+e.count("exec") != 0 {
		t.Errorf("calls = %v", e.docker.Calls(""))
	}
}

// --- session: --no-network ---

func probes(internet, host bool) func([]string, docker.Stdio) int {
	return func(cmd []string, _ docker.Stdio) int {
		if cmd[0] != "node" {
			return 0
		}
		reachable := host
		if strings.Contains(cmd[2], "1.1.1.1") {
			reachable = internet
		}
		if reachable {
			return 0
		}
		return 1
	}
}

func TestNoNetworkCreate(t *testing.T) {
	e := newEnv(t)
	e.docker.NetworkGateway = "172.30.0.1"
	e.docker.Exec = probes(false, true)
	wantCode(t, e.run("-nn"), 0)

	wantNet := [][]string{
		{"network", "inspect", "pipod-no-net"},
		{"network", "create", "--internal", "pipod-no-net"},
		{"network", "inspect", "pipod-no-net"},
	}
	if got := e.docker.Calls("network"); !reflect.DeepEqual(got, wantNet) {
		t.Errorf("network calls = %v", got)
	}
	run := e.docker.Calls("run")[0]
	if !slices.Contains(run, "--network=pipod-no-net") || !slices.Contains(run, "--add-host=host.docker.internal:172.30.0.1") {
		t.Errorf("run = %v", run)
	}
	if slices.Contains(run, "--add-host=host.docker.internal:host-gateway") {
		t.Errorf("host-gateway is unreachable from an internal network: %v", run)
	}
	if !slices.Contains(run, "pipod-"+e.slug+"-nonet") {
		t.Errorf("run = %v", run)
	}
	e.wantErr("Creating no-Internet network pipod-no-net")
	e.wantErr("Network: isolated (pipod-no-net) — host reachable, no Internet.")
}

func TestNoNetworkReusesAnInternalNetwork(t *testing.T) {
	e := newEnv(t)
	e.docker.Networks = map[string]docker.Network{"pipod-no-net": {Internal: true, Gateway: "10.9.0.1"}}
	wantCode(t, e.run("-nn"), 0)
	for _, c := range e.docker.Calls("network") {
		if c[1] != "inspect" {
			t.Errorf("unexpected %v", c)
		}
	}
	if run := e.docker.Calls("run")[0]; !slices.Contains(run, "--add-host=host.docker.internal:10.9.0.1") {
		t.Errorf("run = %v", run)
	}
}

func TestNoNetworkReplacesAStaleNonInternalNetwork(t *testing.T) {
	e := newEnv(t)
	e.docker.Networks = map[string]docker.Network{"pipod-no-net": {Internal: false, Gateway: "10.9.0.1"}}
	e.docker.NetworkGateway = "10.10.0.1"
	wantCode(t, e.run("-nn"), 0)
	if !e.docker.Networks["pipod-no-net"].Internal {
		t.Error("the network was not recreated as internal")
	}
}

func TestNoNetworkStaleNetworkStillInUse(t *testing.T) {
	e := newEnv(t)
	e.docker.Networks = map[string]docker.Network{"pipod-no-net": {Internal: false}}
	e.docker.Before = func(f *dockertest.Fake, args []string) {
		f.Fail = nil
		if len(args) > 1 && args[0] == "network" && args[1] == "rm" {
			f.Fail = map[string]int{"network": 1}
		}
	}
	wantCode(t, e.run("-nn"), 1)
	e.wantErr("pipod: 'pipod-no-net' exists with the wrong config and can't be removed")
	e.wantErr("Run 'pipod -r -nn'")
	if e.count("run") != 0 {
		t.Error("a container was created on a network that doesn't isolate")
	}
}

func TestNoNetworkGatewayUnknownFallsBackToHostGateway(t *testing.T) {
	e := newEnv(t)
	wantCode(t, e.run("-nn"), 0)
	if run := e.docker.Calls("run")[0]; !slices.Contains(run, "--add-host=host.docker.internal:host-gateway") {
		t.Errorf("run = %v", run)
	}
}

func TestNoNetworkIsolationIsVerifiedOnReuseToo(t *testing.T) {
	cases := []struct {
		name           string
		internet, host bool
		msg            string
		warns          bool
	}{
		{"isolated", false, true, "Network: isolated", false},
		{"internet reachable", true, true, "can still reach the Internet", true},
		{"host unreachable", false, false, "can't reach the host (host.docker.internal)", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t).container(docker.StatusRunning)
			e.docker.Exec = probes(c.internet, c.host)
			wantCode(t, e.run("-nn"), 0)
			e.wantErr(c.msg)
			if c.warns {
				// The command to copy is on a line of its own, unprefixed.
				e.wantErr("\n         docker network rm pipod-no-net && pipod -r -nn\n")
			} else {
				e.wantNoComplaint()
			}
			// A failed check warns; it doesn't keep the user out of the container.
			e.sessionExec()
		})
	}
}

func TestProbesOnlyRunUnderNoNetwork(t *testing.T) {
	e := newEnv(t).container(docker.StatusRunning)
	wantCode(t, e.run(), 0)
	for _, c := range e.docker.ExecCalls() {
		if c.Cmd[0] == "node" {
			t.Errorf("probe ran without --no-network: %v", c.Cmd)
		}
	}
}

// --- session: git identity ---

func (e *env) withIdentity(settings ...hostenv.GitSetting) *env {
	e.app.GitIdentity = func(dir string) []hostenv.GitSetting {
		if dir != e.ws {
			e.t.Errorf("git identity read from %s, want the workspace %s", dir, e.ws)
		}
		return settings
	}
	return e
}

func (e *env) gitExecs() [][]string {
	var cmds [][]string
	for _, c := range e.docker.ExecCalls() {
		if c.Cmd[0] == "git" {
			cmds = append(cmds, c.Cmd)
		}
	}
	return cmds
}

var ada = []hostenv.GitSetting{{Key: "user.name", Value: "Ada Lovelace"}, {Key: "user.email", Value: "ada@example.com"}}

func gitconfigExists(exists bool) func([]string, docker.Stdio) int {
	return func(cmd []string, _ docker.Stdio) int {
		if cmd[0] == "test" && !exists {
			return 1
		}
		return 0
	}
}

func TestGitIdentityIsWrittenBeforeTheSession(t *testing.T) {
	for _, mode := range [][]string{nil, {"bash"}, {"claude"}} {
		e := newEnv(t).container(docker.StatusRunning).withIdentity(ada...)
		e.docker.Exec = gitconfigExists(false)
		wantCode(t, e.run(mode...), 0)
		var cmds [][]string
		for _, c := range e.docker.ExecCalls() {
			cmds = append(cmds, c.Cmd)
		}
		want := [][]string{
			{"test", "-e", "/home/ubuntu/.gitconfig"},
			{"git", "config", "--global", "user.name", "Ada Lovelace"},
			{"git", "config", "--global", "user.email", "ada@example.com"},
		}
		if !reflect.DeepEqual(cmds[:3], want) || len(cmds) != 4 {
			t.Errorf("%v: execs = %v", mode, cmds)
		}
	}
}

func TestGitIdentityOnlyConfiguredKeys(t *testing.T) {
	e := newEnv(t).container(docker.StatusRunning).withIdentity(ada[1])
	e.docker.Exec = gitconfigExists(false)
	wantCode(t, e.run(), 0)
	if got := e.gitExecs(); !reflect.DeepEqual(got, [][]string{{"git", "config", "--global", "user.email", "ada@example.com"}}) {
		t.Errorf("git execs = %v", got)
	}
}

func TestGitIdentityNoneOnHost(t *testing.T) {
	e := newEnv(t).container(docker.StatusRunning)
	e.docker.Exec = gitconfigExists(false)
	wantCode(t, e.run(), 0)
	if got := e.gitExecs(); len(got) != 0 {
		t.Errorf("git execs = %v", got)
	}
}

func TestGitIdentityLeftAloneWhenTheContainerHasAGitconfig(t *testing.T) {
	e := newEnv(t).container(docker.StatusRunning).withIdentity(ada...)
	e.docker.Exec = gitconfigExists(true)
	wantCode(t, e.run(), 0)
	if got := e.gitExecs(); len(got) != 0 {
		t.Errorf("git execs = %v", got)
	}
	e.sessionExec()
}

func TestGitIdentityFailureWarnsOnceAndStillStartsTheSession(t *testing.T) {
	e := newEnv(t).container(docker.StatusRunning).withIdentity(ada...)
	e.docker.Exec = func(cmd []string, _ docker.Stdio) int {
		if cmd[0] == "test" || cmd[0] == "git" {
			return 1
		}
		return 0
	}
	wantCode(t, e.run(), 0)
	if got := strings.Count(e.errOut.String(), "couldn't set the git identity"); got != 1 {
		t.Errorf("warnings = %d, stderr = %q", got, e.errOut.String())
	}
	if got := e.gitExecs(); len(got) != 1 {
		t.Errorf("kept trying after the first failure: %v", got)
	}
	e.sessionExec()
}
