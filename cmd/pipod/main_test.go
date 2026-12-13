package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// These tests run the real pipod binary against testdata/docker-mock, a fake
// docker executable placed first on PATH. Behavior is tested in depth,
// in-process, in internal/app; what is covered here is only what those tests
// bypass: main's wiring and launching docker as a real child process.

var pipodBin string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "pipod-bin-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	pipodBin = filepath.Join(dir, "pipod")
	if out, err := exec.Command("go", "build", "-o", pipodBin, ".").CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "building pipod: %v\n%s", err, out)
		os.Exit(1)
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

type result struct {
	code   int
	stdout string
	stderr string
	// calls are the argument lists docker was invoked with, in order.
	calls [][]string
	// log is the mock's call log, for calls that land after pipod exits.
	log string
}

func (r result) callsTo(sub string) [][]string {
	var matched [][]string
	for _, c := range r.calls {
		if c[0] == sub {
			matched = append(matched, c)
		}
	}
	return matched
}

// runPipod runs the binary from a throwaway workspace with an isolated HOME.
// mockEnv holds DOCKER_MOCK_* settings.
func runPipod(t *testing.T, mockEnv []string, args ...string) result {
	t.Helper()
	return startPipod(t, mockEnv, args...).wait(t)
}

// A pipod that is still running, for tests that signal it.
type running struct {
	cmd            *exec.Cmd
	stdout, stderr bytes.Buffer
	log            string
}

func startPipod(t *testing.T, mockEnv []string, args ...string) *running {
	t.Helper()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash is needed to run the docker mock")
	}
	work := t.TempDir()
	bin := filepath.Join(work, "bin")
	mock, err := os.ReadFile("testdata/docker-mock")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "docker"), mock, 0o755); err != nil {
		t.Fatal(err)
	}
	ws := filepath.Join(work, "ws")
	home := filepath.Join(work, "home")
	for _, dir := range []string{ws, home} {
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	log := filepath.Join(work, "docker.log")

	cmd := exec.Command(pipodBin, args...)
	cmd.Dir = ws
	// PWD must follow cmd.Dir, as it would in a shell: it is how pipod learns
	// the workspace path.
	cmd.Env = append([]string{
		"HOME=" + home,
		"PWD=" + ws,
		"PATH=" + bin + string(os.PathListSeparator) + filepath.Dir(bash) + string(os.PathListSeparator) + "/usr/bin" + string(os.PathListSeparator) + "/bin",
		"DOCKER_MOCK_LOG=" + log,
	}, mockEnv...)
	// A process group of its own, like a job started from a shell, so a test
	// can signal pipod together with its docker children as a terminal would.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	p := &running{cmd: cmd, log: log}
	cmd.Stdout, cmd.Stderr = &p.stdout, &p.stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	return p
}

func (p *running) wait(t *testing.T) result {
	t.Helper()
	res := result{log: p.log}
	stuck := time.AfterFunc(20*time.Second, func() { p.cmd.Process.Kill() })
	defer stuck.Stop()
	if err := p.cmd.Wait(); err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			t.Fatal(err)
		}
		res.code = exit.ExitCode()
	}
	res.stdout, res.stderr = p.stdout.String(), p.stderr.String()
	res.calls = readCalls(p.log)
	return res
}

// untilCall waits for docker to have been invoked with a matching call.
func (p *running) untilCall(t *testing.T, match func(call []string) bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if slices.ContainsFunc(readCalls(p.log), match) {
			return
		}
		if time.Now().After(deadline) {
			p.cmd.Process.Kill()
			t.Fatalf("docker was never called as expected; calls = %q", readCalls(p.log))
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func isSession(call []string) bool {
	return len(call) > 1 && call[0] == "exec" && (call[1] == "-it" || call[1] == "-i")
}

// Commands can contain embedded scripts with newlines. The mock terminates
// each call with NUL + newline. Ignore a final call still being written.
func readCalls(log string) [][]string {
	var calls [][]string
	data, _ := os.ReadFile(log)
	lines := strings.Split(string(data), "\x00\n")
	for _, line := range lines[:len(lines)-1] {
		if line != "" {
			calls = append(calls, strings.Split(line, "\x00"))
		}
	}
	return calls
}

func TestHelp(t *testing.T) {
	r := runPipod(t, nil, "--help")
	if r.code != 0 || !strings.HasPrefix(r.stdout, "Usage: pipod [claude|codex|junie]") || len(r.calls) != 0 {
		t.Errorf("code = %d, stdout = %q, docker calls = %v", r.code, r.stdout, r.calls)
	}
}

func TestVersion(t *testing.T) {
	r := runPipod(t, nil, "--version")
	if r.code != 0 || !strings.HasPrefix(r.stdout, "pipod ") || len(strings.TrimSpace(r.stdout)) == len("pipod") || len(r.calls) != 0 {
		t.Errorf("code = %d, stdout = %q, docker calls = %v", r.code, r.stdout, r.calls)
	}
}

func TestUnknownOption(t *testing.T) {
	r := runPipod(t, nil, "--bogus")
	if r.code != 1 || !strings.Contains(r.stderr, "pipod: unknown option: --bogus") || r.stdout != "" {
		t.Errorf("code = %d, stdout = %q, stderr = %q", r.code, r.stdout, r.stderr)
	}
}

func TestSessionInExistingContainer(t *testing.T) {
	r := runPipod(t, []string{"DOCKER_MOCK_STATE=running", "DOCKER_MOCK_TOP_N=3"}, "codex", "--no-tty", "--", "exec", "hello world")
	if r.code != 0 {
		t.Fatalf("code = %d, stderr = %q", r.code, r.stderr)
	}
	var session []string
	for _, c := range r.callsTo("exec") {
		if isSession(c) {
			session = c
		}
	}
	if len(session) < 8 || session[2] != "--env=PIPOD_NO_TTY=1" || !strings.HasPrefix(session[3], "pipod-codex-") {
		t.Fatalf("session exec = %q", session)
	}
	if want := []string{"pipod-codex", "exec", "hello world"}; !reflect.DeepEqual(session[7:], want) {
		t.Errorf("session arguments = %q, want %q", session[7:], want)
	}
	if len(r.callsTo("build"))+len(r.callsTo("run"))+len(r.callsTo("kill")) != 0 {
		t.Errorf("docker calls = %q", r.calls)
	}
	// stdout is the agent's alone; pipod's own messages are on stderr.
	if r.stdout != "" || !strings.Contains(r.stderr, "Starting a new Codex CLI session") {
		t.Errorf("stdout = %q, stderr = %q", r.stdout, r.stderr)
	}
}

func TestAgentExitCodeBecomesPipodsExitCode(t *testing.T) {
	r := runPipod(t, []string{"DOCKER_MOCK_STATE=running", "DOCKER_MOCK_TOP_N=3", "DOCKER_MOCK_SESSION_EXIT=42"}, "--no-tty")
	if r.code != 42 {
		t.Errorf("code = %d, want 42; stderr = %q", r.code, r.stderr)
	}
}

func TestNewContainerIsBuiltFromTheEmbeddedDockerfile(t *testing.T) {
	r := runPipod(t, nil, "claude")
	if r.code != 0 {
		t.Fatalf("code = %d, stderr = %q", r.code, r.stderr)
	}
	builds, runs := r.callsTo("build"), r.callsTo("run")
	if len(builds) != 1 || len(runs) != 1 {
		t.Fatalf("docker calls = %q", r.calls)
	}
	if !slices.Contains(builds[0], "pipod-claude") || !slices.Contains(builds[0], fmt.Sprintf("HOST_UID=%d", os.Getuid())) {
		t.Errorf("build = %q", builds[0])
	}
	// The Dockerfile reaches docker on stdin, so nothing has to be written
	// anywhere docker could fail to see it.
	dockerfile, _ := os.ReadFile(r.log + ".dockerfile")
	if builds[0][len(builds[0])-1] != "-" || !bytes.Contains(dockerfile, []byte("@anthropic-ai/claude-code")) {
		t.Errorf("build = %q, its stdin = %q", builds[0], dockerfile)
	}
	if !slices.Contains(runs[0], "--init") || !slices.Contains(runs[0], "CLAUDE_CONFIG_DIR=/home/ubuntu/.claude") {
		t.Errorf("run = %q", runs[0])
	}
}

func TestAutoStopOutlivesPipod(t *testing.T) {
	// TOP_N=2 is init + sleep: idle, so the container is killed in the
	// background. Entering through an exited container skips the wait-for-stop loop.
	r := runPipod(t, []string{"DOCKER_MOCK_STATE=exited", "DOCKER_MOCK_TOP_N=2"})
	if r.code != 0 || !strings.Contains(r.stderr, "Stopping pipod-") {
		t.Fatalf("code = %d, stderr = %q", r.code, r.stderr)
	}
	waitForKill(t, r.log)
}

// pipod doesn't wait for the kill, so it may land after pipod has exited.
func waitForKill(t *testing.T, log string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		calls := readCalls(log)
		if last := calls[len(calls)-1]; last[0] == "kill" && strings.HasPrefix(last[1], "pipod-") {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("docker kill never ran; calls = %q", calls)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestSignalDuringStartupAbortsBeforeTheSession(t *testing.T) {
	for sig, code := range map[syscall.Signal]int{syscall.SIGINT: 130, syscall.SIGTERM: 143} {
		p := startPipod(t, []string{"DOCKER_MOCK_STATE=running", "DOCKER_MOCK_TOP_N=3", "DOCKER_MOCK_HANG=probe"}, "-nn")
		p.untilCall(t, func(c []string) bool { return c[0] == "exec" && slices.Contains(c, "node") })
		// To pipod alone, as `kill` does: docker isn't told by anyone else, so
		// pipod has to pass it on rather than wait for the probe to finish.
		started := time.Now()
		p.cmd.Process.Signal(sig)
		r := p.wait(t)
		if r.code != code {
			t.Errorf("%v: code = %d, want %d; stderr = %q", sig, r.code, code, r.stderr)
		}
		if took := time.Since(started); took > 10*time.Second {
			t.Errorf("%v: pipod took %v to quit", sig, took)
		}
		if slices.ContainsFunc(r.calls, isSession) {
			t.Errorf("%v: a session was started anyway: %q", sig, r.calls)
		}
		// The interrupted probe says nothing about the network.
		if strings.Contains(r.stderr, "pipod:") {
			t.Errorf("%v: stderr = %q", sig, r.stderr)
		}
	}
}

func TestClosingTheTerminalStillStopsTheContainer(t *testing.T) {
	p := startPipod(t, []string{"DOCKER_MOCK_STATE=exited", "DOCKER_MOCK_TOP_N=2", "DOCKER_MOCK_HANG=session"})
	p.untilCall(t, isSession)
	// A hangup goes to the whole foreground process group, and more than
	// once: from the shell, and from the kernel when the shell exits. The
	// later ones find pipod cleaning up, so they keep coming here until it
	// is done: neither pipod nor the docker commands of its cleanup may die
	// of them.
	exited := make(chan struct{})
	go func() {
		for {
			select {
			case <-exited:
				return
			default:
				syscall.Kill(-p.cmd.Process.Pid, syscall.SIGHUP)
				time.Sleep(time.Millisecond)
			}
		}
	}()
	r := p.wait(t)
	close(exited)
	if r.code != 129 {
		t.Errorf("code = %d, want 129", r.code)
	}
	t.Logf("stderr = %q", r.stderr)
	waitForKill(t, r.log)
}

func TestStop(t *testing.T) {
	r := runPipod(t, []string{"DOCKER_MOCK_STATE=running"}, "-nn", "stop")
	kills := r.callsTo("kill")
	if r.code != 0 || len(kills) != 1 || !strings.HasSuffix(kills[0][1], "-nonet") {
		t.Errorf("code = %d, kills = %q", r.code, kills)
	}

	r = runPipod(t, nil, "stop")
	if r.code != 1 || !strings.Contains(r.stderr, "does not exist") {
		t.Errorf("missing container: code = %d, stderr = %q", r.code, r.stderr)
	}
}

func TestDockerNotInstalled(t *testing.T) {
	cmd := exec.Command(pipodBin)
	cmd.Dir = t.TempDir()
	cmd.Env = []string{"HOME=" + t.TempDir(), "PATH=" + t.TempDir()}
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 || !strings.Contains(string(out), "Docker is not installed") {
		t.Errorf("err = %v, output = %q", err, out)
	}
}
