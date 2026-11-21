package docker_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"

	"github.com/perk11/pipod/internal/docker"
)

var ctx = context.Background()

// scripted is a Runner that returns canned output and records the last call.
type scripted struct {
	out   string
	err   error
	args  []string
	stdin string
}

func (s *scripted) Output(_ context.Context, args ...string) ([]byte, error) {
	s.args = args
	return []byte(s.out), s.err
}

func (s *scripted) Run(_ context.Context, stdio docker.Stdio, args ...string) error {
	s.args = args
	s.stdin = ""
	if stdio.In != nil {
		in, _ := io.ReadAll(stdio.In)
		s.stdin = string(in)
	}
	return s.err
}

func (s *scripted) Start(args ...string) error {
	s.args = args
	return s.err
}

func TestInspectParsesDockerJSON(t *testing.T) {
	// Trimmed real `docker inspect` output.
	r := &scripted{out: `[{
		"Id": "abc",
		"State": {"Status": "running", "Running": true},
		"HostConfig": {"Init": true, "NetworkMode": "bridge"},
		"Mounts": [
			{"Type": "bind", "Source": "/w/proj", "Destination": "/workspace", "RW": true},
			{"Type": "bind", "Source": "/h/.pipod", "Destination": "/home/ubuntu/.pi"}
		]
	}]`}
	got, ok, err := docker.Client{Runner: r}.Inspect(ctx, "c1")
	want := docker.Container{Status: "running", Init: true, Mounts: []docker.Bind{
		{Source: "/w/proj", Dest: "/workspace"},
		{Source: "/h/.pipod", Dest: "/home/ubuntu/.pi"},
	}}
	if err != nil || !ok || !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, %v, %v", got, ok, err)
	}
	if !reflect.DeepEqual(r.args, []string{"inspect", "--type", "container", "c1"}) {
		t.Errorf("args = %v", r.args)
	}
}

func TestInspectInitUnset(t *testing.T) {
	// Containers created without --init report null.
	r := &scripted{out: `[{"State":{"Status":"exited"},"HostConfig":{"Init":null},"Mounts":null}]`}
	got, ok, err := docker.Client{Runner: r}.Inspect(ctx, "c1")
	if err != nil || !ok || got.Init || got.Status != "exited" {
		t.Errorf("got %+v, %v, %v", got, ok, err)
	}
}

func TestInspectMissing(t *testing.T) {
	for name, r := range map[string]*scripted{
		"no such container": {out: "[]", err: &docker.ExitError{Code: 1, Stderr: "Error response from daemon: No such container: c1\n"}},
		"no such object":    {out: "[]", err: &docker.ExitError{Code: 1, Stderr: "Error: No such object: c1\n"}},
		"empty list":        {out: "[]"},
	} {
		if _, ok, err := (docker.Client{Runner: r}).Inspect(ctx, "c1"); ok || err != nil {
			t.Errorf("%s: exists = %v, err = %v; want a missing container", name, ok, err)
		}
	}
}

// Not knowing is different from knowing there is none: callers would build a
// second container, or report one that is there as missing.
func TestInspectFailure(t *testing.T) {
	for name, r := range map[string]*scripted{
		"daemon down":    {out: "[]", err: &docker.ExitError{Code: 1, Stderr: "Cannot connect to the Docker daemon at unix:///var/run/docker.sock. Is the docker daemon running?\n"}},
		"no permission":  {err: &docker.ExitError{Code: 1, Stderr: "permission denied while trying to connect to the Docker daemon socket\n"}},
		"silent failure": {err: &docker.ExitError{Code: 1}},
		"not JSON":       {out: "something else"},
		"docker missing": {err: errors.New("executable file not found")},
		"interrupted":    {err: context.Canceled},
	} {
		_, ok, err := (docker.Client{Runner: r}).Inspect(ctx, "c1")
		if ok || err == nil || !strings.HasPrefix(err.Error(), "inspecting container c1: ") {
			t.Errorf("%s: exists = %v, err = %v", name, ok, err)
		}
		if r.err != nil && !errors.Is(err, r.err) {
			t.Errorf("%s: %v doesn't wrap the runner's error", name, err)
		}
	}
	daemonDown := &docker.ExitError{Code: 1, Stderr: "Cannot connect to the Docker daemon.\n"}
	_, _, err := (docker.Client{Runner: &scripted{err: daemonDown}}).Inspect(ctx, "c1")
	if got, want := err.Error(), "inspecting container c1: Cannot connect to the Docker daemon."; got != want {
		t.Errorf("error = %q, want %q", got, want)
	}
}

func TestInspectNetwork(t *testing.T) {
	r := &scripted{out: `[{"Name":"pipod-no-net","Internal":true,"IPAM":{"Driver":"default","Config":[{"Subnet":"172.20.0.0/16","Gateway":"172.20.0.1"}]}}]`}
	got, ok, err := docker.Client{Runner: r}.InspectNetwork(ctx, "pipod-no-net")
	if err != nil || !ok || got != (docker.Network{Internal: true, Gateway: "172.20.0.1"}) {
		t.Errorf("got %+v, %v, %v", got, ok, err)
	}

	missing := &scripted{out: "[]", err: &docker.ExitError{Code: 1, Stderr: "Error response from daemon: network pipod-no-net not found\n"}}
	if _, ok, err := (docker.Client{Runner: missing}).InspectNetwork(ctx, "pipod-no-net"); ok || err != nil {
		t.Errorf("missing network: exists = %v, err = %v", ok, err)
	}
	down := &scripted{err: &docker.ExitError{Code: 1, Stderr: "Cannot connect to the Docker daemon.\n"}}
	if _, ok, err := (docker.Client{Runner: down}).InspectNetwork(ctx, "pipod-no-net"); ok || err == nil {
		t.Errorf("daemon down: exists = %v, err = %v", ok, err)
	}
}

func TestProcessCount(t *testing.T) {
	cases := map[string]int{
		"PID\n1\n7\n":     2,
		"PID\n1\n7\n42":   3,
		"PID\n":           0,
		"":                0,
		"PID\n1\n7\n42\n": 3,
	}
	for out, want := range cases {
		if got, err := (docker.Client{Runner: &scripted{out: out}}).ProcessCount(ctx, "c1"); got != want || err != nil {
			t.Errorf("ProcessCount(%q) = %d, %v; want %d", out, got, err, want)
		}
	}
	// A count of 0 would read as "idle" and get the container killed.
	failing := &scripted{out: "PID\n1\n", err: &docker.ExitError{Code: 1, Stderr: "Error response from daemon: container c1 is not running\n"}}
	_, err := (docker.Client{Runner: failing}).ProcessCount(ctx, "c1")
	if err == nil || !strings.Contains(err.Error(), "container c1 is not running") {
		t.Errorf("failing top: err = %v", err)
	}
}

func TestCommandLines(t *testing.T) {
	r := &scripted{}
	c := docker.Client{Runner: r}

	var buildLog bytes.Buffer
	c.Build(ctx, &buildLog, docker.BuildOptions{Tag: "img", Dockerfile: []byte("FROM scratch\n"), NoCache: true, Args: []string{"A=1", "B=2"}})
	want := []string{"build", "--no-cache", "--build-arg", "A=1", "--build-arg", "B=2", "-t", "img", "-"}
	if !reflect.DeepEqual(r.args, want) || r.stdin != "FROM scratch\n" {
		t.Errorf("build = %v, stdin = %q", r.args, r.stdin)
	}

	c.CreateIdle(ctx, io.Discard, docker.CreateOptions{
		Name: "c1", Image: "img", Network: "net", AddHosts: []string{"h:1.2.3.4"},
		Env: []string{"K=V"}, Binds: []docker.Bind{{Source: "/a", Dest: "/b"}}, Workdir: "/workspace",
	})
	want = []string{
		"run", "-d", "--name", "c1", "--init", "--entrypoint", "sleep",
		"--add-host=h:1.2.3.4", "--network=net", "-e", "K=V", "-v", "/a:/b",
		"-w", "/workspace", "img", "infinity",
	}
	if !reflect.DeepEqual(r.args, want) {
		t.Errorf("run = %v", r.args)
	}

	c.CreateIdle(ctx, io.Discard, docker.CreateOptions{Name: "c1", Image: "img", Workdir: "/w"})
	want = []string{"run", "-d", "--name", "c1", "--init", "--entrypoint", "sleep", "-w", "/w", "img", "infinity"}
	if !reflect.DeepEqual(r.args, want) {
		t.Errorf("minimal run = %v", r.args)
	}

	for flags, o := range map[string]docker.ExecOptions{
		"-it": {Interactive: true, TTY: true},
		"-i":  {Interactive: true},
		"":    {},
	} {
		c.Exec(ctx, docker.Stdio{}, "c1", o, "cmd", "arg with space")
		want = []string{"exec", flags, "c1", "cmd", "arg with space"}
		if flags == "" {
			want = []string{"exec", "c1", "cmd", "arg with space"}
		}
		if !reflect.DeepEqual(r.args, want) {
			t.Errorf("exec %q = %v", flags, r.args)
		}
	}
}
