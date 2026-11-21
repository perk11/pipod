package hostenv

import (
	"os/exec"
	"strings"
)

// GitSetting is one git config key and its value.
type GitSetting struct {
	Key   string
	Value string
}

// GitIdentity returns the host's user.name and user.email, whichever are set,
// as git resolves them in dir. Reading from the workspace directory means its
// repo-local and includeIf config apply. Returns nothing if git isn't installed.
func GitIdentity(dir string) []GitSetting {
	var identity []GitSetting
	for _, key := range []string{"user.name", "user.email"} {
		cmd := exec.Command("git", "config", "--get", key)
		cmd.Dir = dir
		out, err := cmd.Output()
		if err != nil {
			continue
		}
		identity = append(identity, GitSetting{Key: key, Value: strings.TrimRight(string(out), "\n")})
	}
	return identity
}
