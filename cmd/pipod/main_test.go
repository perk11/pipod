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
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	res := result{log: log}
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			t.Fatal(err)
		}
		res.code = exit.ExitCode()
	}
	res.stdout, res.stderr = stdout.String(), stderr.String()

	res.calls = readCalls(log)
	return res
}

// The mock logs one line per call, arguments separated by NUL.
func readCalls(log string) [][]string {
	var calls [][]string
	data, _ := os.ReadFile(log)
	for _, line := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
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

func TestUnknownOption(t *testing.T) {
	r := runPipod(t, nil, "--bogus")
	if r.code != 1 || !strings.Contains(r.stderr, "pipod: unknown option: --bogus") || r.stdout != "" {
		t.Errorf("code = %d, stdout = %q, stderr = %q", r.code, r.stdout, r.stderr)
	}
}

func TestSessionInExistingContainer(t *testing.T) {
	r := runPipod(t, []string{"DOCKER_MOCK_STATE=running", "DOCKER_MOCK_TOP_N=3"}, "codex", "--", "--print", "hello world")
	if r.code != 0 {
		t.Fatalf("code = %d, stderr = %q", r.code, r.stderr)
	}
	var session []string
	for _, c := range r.callsTo("exec") {
		if c[1] == "-it" {
			session = c
		}
	}
	if len(session) < 3 || !strings.HasPrefix(session[2], "pipod-codex-") {
		t.Fatalf("session exec = %q", session)
	}
	if want := []string{"codex", "--yolo", "--print", "hello world"}; !reflect.DeepEqual(session[3:], want) {
		t.Errorf("session command = %q, want %q", session[3:], want)
	}
	if len(r.callsTo("build"))+len(r.callsTo("run"))+len(r.callsTo("kill")) != 0 {
		t.Errorf("docker calls = %q", r.calls)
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
	if !slices.Contains(runs[0], "--init") || !slices.Contains(runs[0], "CLAUDE_CONFIG_DIR=/home/ubuntu/.claude") {
		t.Errorf("run = %q", runs[0])
	}
}

func TestAutoStopOutlivesPipod(t *testing.T) {
	// TOP_N=2 is init + sleep: idle, so the container is killed in the
	// background. Entering through an exited container skips the wait-for-stop loop.
	r := runPipod(t, []string{"DOCKER_MOCK_STATE=exited", "DOCKER_MOCK_TOP_N=2"})
	if r.code != 0 || !strings.Contains(r.stdout, "Stopping pipod-") {
		t.Fatalf("code = %d, stdout = %q", r.code, r.stdout)
	}
	// pipod doesn't wait for the kill, so it may land after pipod has exited.
	deadline := time.Now().Add(5 * time.Second)
	for {
		calls := readCalls(r.log)
		if last := calls[len(calls)-1]; last[0] == "kill" && strings.HasPrefix(last[1], "pipod-") {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("docker kill never ran; calls = %q", calls)
		}
		time.Sleep(10 * time.Millisecond)
	}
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
