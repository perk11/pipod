package images

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io/fs"
	"strings"
	"testing"
)

func TestDockerfile(t *testing.T) {
	data, err := Dockerfile("claude")
	if err != nil || !bytes.Contains(data, []byte("@anthropic-ai/claude-code")) {
		t.Errorf("claude's Dockerfile = %q, %v", data, err)
	}
	if _, err := Dockerfile("nope"); err == nil {
		t.Error("no error for an agent without an image")
	}
}

// The images are built from a Dockerfile on stdin, so there is no build
// context for COPY or ADD to read from.
func TestDockerfilesNeedNoBuildContext(t *testing.T) {
	paths, err := fs.Glob(dockerfiles, "*/Dockerfile")
	if err != nil || len(paths) == 0 {
		t.Fatalf("embedded Dockerfiles = %v, %v", paths, err)
	}
	for _, p := range paths {
		data, _ := dockerfiles.ReadFile(p)
		lines := bufio.NewScanner(bytes.NewReader(data))
		for n := 1; lines.Scan(); n++ {
			fields := strings.Fields(lines.Text())
			if len(fields) < 2 {
				continue
			}
			instruction := strings.ToUpper(fields[0])
			fromAnotherStage := strings.HasPrefix(fields[1], "--from=")
			if (instruction == "COPY" || instruction == "ADD") && !fromAnotherStage {
				t.Errorf("images/%s:%d: %s reads from the build context, which doesn't exist", p, n, instruction)
			}
		}
	}
}

// Microsandbox validates the first CMD element as an executable even when
// the image has an ENTRYPOINT. An empty string fails before the VM boots.
func TestDockerfilesNoEmptyCommand(t *testing.T) {
	paths, err := fs.Glob(dockerfiles, "*/Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range paths {
		data, err := dockerfiles.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		for line := range strings.Lines(string(data)) {
			fields := strings.Fields(line)
			if len(fields) == 0 || !strings.EqualFold(fields[0], "CMD") {
				continue
			}
			var cmd []string
			value := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), fields[0]))
			if json.Unmarshal([]byte(value), &cmd) == nil && len(cmd) > 0 && cmd[0] == "" {
				t.Errorf("images/%s: empty CMD executable prevents Microsandbox from creating the VM", p)
			}
		}
	}
}
