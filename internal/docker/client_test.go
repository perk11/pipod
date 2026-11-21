package docker_test

import (
	"errors"
	"io"
	"reflect"
	"testing"

	"github.com/perk11/pipod/internal/docker"
)

// scripted is a Runner that returns canned output and records the last call.
type scripted struct {
	out  string
	err  error
	args []string
}

func (s *scripted) Output(args ...string) ([]byte, error) {
	s.args = args
	return []byte(s.out), s.err
}

func (s *scripted) Run(_ docker.Stdio, args ...string) error {
	s.args = args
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
	got, ok := docker.Client{Runner: r}.Inspect("c1")
	want := docker.Container{Status: "running", Init: true, Mounts: []docker.Bind{
		{Source: "/w/proj", Dest: "/workspace"},
		{Source: "/h/.pipod", Dest: "/home/ubuntu/.pi"},
	}}
	if !ok || !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, %v", got, ok)
	}
	if !reflect.DeepEqual(r.args, []string{"inspect", "--type", "container", "c1"}) {
		t.Errorf("args = %v", r.args)
	}
}

func TestInspectInitUnset(t *testing.T) {
	// Containers created without --init report null.
	r := &scripted{out: `[{"State":{"Status":"exited"},"HostConfig":{"Init":null},"Mounts":null}]`}
	got, ok := docker.Client{Runner: r}.Inspect("c1")
	if !ok || got.Init || got.Status != "exited" {
		t.Errorf("got %+v, %v", got, ok)
	}
}

func TestInspectMissing(t *testing.T) {
	for name, r := range map[string]*scripted{
		"docker fails":   {out: "[]", err: &docker.ExitError{Code: 1}},
		"empty list":     {out: "[]"},
		"not JSON":       {out: "Error: no such object"},
		"docker missing": {err: errors.New("executable file not found")},
	} {
		if _, ok := (docker.Client{Runner: r}).Inspect("c1"); ok {
			t.Errorf("%s: container reported as existing", name)
		}
	}
}

func TestInspectNetwork(t *testing.T) {
	r := &scripted{out: `[{"Name":"pipod-no-net","Internal":true,"IPAM":{"Driver":"default","Config":[{"Subnet":"172.20.0.0/16","Gateway":"172.20.0.1"}]}}]`}
	got, ok := docker.Client{Runner: r}.InspectNetwork("pipod-no-net")
	if !ok || got != (docker.Network{Internal: true, Gateway: "172.20.0.1"}) {
		t.Errorf("got %+v, %v", got, ok)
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
		if got := (docker.Client{Runner: &scripted{out: out}}).ProcessCount("c1"); got != want {
			t.Errorf("ProcessCount(%q) = %d, want %d", out, got, want)
		}
	}
	failing := &scripted{out: "PID\n1\n", err: &docker.ExitError{Code: 1}}
	if got := (docker.Client{Runner: failing}).ProcessCount("c1"); got != 0 {
		t.Errorf("failing top = %d, want 0", got)
	}
}

func TestCommandLines(t *testing.T) {
	r := &scripted{}
	c := docker.Client{Runner: r}

	c.Build(docker.Stdio{}, docker.BuildOptions{Tag: "img", ContextDir: "/ctx", NoCache: true, Args: []string{"A=1", "B=2"}})
	want := []string{"build", "--no-cache", "--build-arg", "A=1", "--build-arg", "B=2", "-t", "img", "/ctx"}
	if !reflect.DeepEqual(r.args, want) {
		t.Errorf("build = %v", r.args)
	}

	c.CreateIdle(io.Discard, docker.CreateOptions{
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

	c.CreateIdle(io.Discard, docker.CreateOptions{Name: "c1", Image: "img", Workdir: "/w"})
	want = []string{"run", "-d", "--name", "c1", "--init", "--entrypoint", "sleep", "-w", "/w", "img", "infinity"}
	if !reflect.DeepEqual(r.args, want) {
		t.Errorf("minimal run = %v", r.args)
	}

	for flags, o := range map[string]docker.ExecOptions{
		"-it": {Interactive: true, TTY: true},
		"-i":  {Interactive: true},
		"":    {},
	} {
		c.Exec(docker.Stdio{}, "c1", o, "cmd", "arg with space")
		want = []string{"exec", flags, "c1", "cmd", "arg with space"}
		if flags == "" {
			want = []string{"exec", "c1", "cmd", "arg with space"}
		}
		if !reflect.DeepEqual(r.args, want) {
			t.Errorf("exec %q = %v", flags, r.args)
		}
	}
}
