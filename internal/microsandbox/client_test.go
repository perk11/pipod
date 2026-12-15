package microsandbox

import (
	"context"
	"strings"
	"testing"

	"github.com/perk11/pipod/internal/docker"
)

type inspectRunner struct {
	docker.Runner
	response string
}

func (r inspectRunner) Output(context.Context, ...string) ([]byte, error) {
	return []byte(r.response), nil
}

func TestName(t *testing.T) {
	normal := "pipod-codex-_home_work"
	long := normal + strings.Repeat("_project", 20)
	if Name(normal) != normal || len(Name(long)) != 128 || Name(long) == Name(long+"-nonet") {
		t.Fatal("VM name lost its workspace or network identity")
	}
}

func TestInspect(t *testing.T) {
	c := Client{Runner: inspectRunner{response: `{"name":"example","status":"Running","config":{"labels":{"pipod":"vm"},"mounts":[{"host":"/src","guest":"/workspace"}]}}`}}
	vm, err := c.Inspect(t.Context(), "example")
	if err != nil || vm.Status != "Running" || len(vm.Mounts) != 1 || vm.Mounts[0] != (docker.Bind{Source: "/src", Dest: "/workspace"}) {
		t.Fatalf("inspect = %+v, %v", vm, err)
	}
	for _, bad := range []string{`{}`, `{"name":"example","status":"Running","config":{"labels":{}}}`, `not json`} {
		c.Runner = inspectRunner{response: bad}
		if _, err := c.Inspect(t.Context(), "example"); err == nil {
			t.Fatalf("accepted unrelated sandbox or malformed output: %s", bad)
		}
	}
}
