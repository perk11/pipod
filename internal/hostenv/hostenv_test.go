package hostenv_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/perk11/pipod/internal/hostenv"
)

func etcWith(t *testing.T, localtimeTarget, timezoneFile string) string {
	t.Helper()
	etc := t.TempDir()
	if localtimeTarget != "" {
		if err := os.Symlink(localtimeTarget, filepath.Join(etc, "localtime")); err != nil {
			t.Fatal(err)
		}
	}
	if timezoneFile != "" {
		if err := os.WriteFile(filepath.Join(etc, "timezone"), []byte(timezoneFile), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return etc
}

func TestTimezone(t *testing.T) {
	cases := []struct {
		name      string
		tz        string
		localtime string
		timezone  string
		want      string
	}{
		{"explicit TZ wins", "America/Chicago", "/usr/share/zoneinfo/Europe/Berlin", "", "America/Chicago"},
		{"leading colon in TZ is stripped", ":Asia/Tokyo", "", "", "Asia/Tokyo"},
		{"TZ that is a file path falls back to localtime", ":/etc/localtime", "/usr/share/zoneinfo/Europe/Berlin", "", "Europe/Berlin"},
		{"unset TZ: relative localtime symlink", "", "../usr/share/zoneinfo/America/New_York", "", "America/New_York"},
		{"macOS-style localtime target", "", "/var/db/timezone/zoneinfo/Europe/Kyiv", "", "Europe/Kyiv"},
		{"no symlink: Debian timezone file, first line", "", "", "Australia/Sydney\nignored\n", "Australia/Sydney"},
		{"symlink outside zoneinfo falls back to the timezone file", "", "/somewhere/else", "Asia/Dubai\n", "Asia/Dubai"},
		{"nothing resolves", "", "", "", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := hostenv.Timezone(c.tz, etcWith(t, c.localtime, c.timezone)); got != c.want {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}
}

// git runs against an isolated HOME so the developer's own config can't leak in.
func gitEnv(t *testing.T) (workspace string, git func(dir string, args ...string)) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	for _, v := range []string{"GIT_CONFIG_GLOBAL", "GIT_DIR", "GIT_AUTHOR_NAME", "GIT_AUTHOR_EMAIL"} {
		t.Setenv(v, "")
		os.Unsetenv(v)
	}
	return t.TempDir(), func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
}

func TestGitIdentity(t *testing.T) {
	ws, git := gitEnv(t)

	if got := hostenv.GitIdentity(ws); len(got) != 0 {
		t.Fatalf("no identity configured, got %v", got)
	}

	git(ws, "config", "--global", "user.email", "global@example.com")
	want := []hostenv.GitSetting{{Key: "user.email", Value: "global@example.com"}}
	if got := hostenv.GitIdentity(ws); !reflect.DeepEqual(got, want) {
		t.Fatalf("only email set: got %v, want %v", got, want)
	}

	git(ws, "config", "--global", "user.name", "Global Name")
	git(ws, "init", "-q")
	git(ws, "config", "user.email", "local@example.com")
	want = []hostenv.GitSetting{
		{Key: "user.name", Value: "Global Name"},
		{Key: "user.email", Value: "local@example.com"},
	}
	if got := hostenv.GitIdentity(ws); !reflect.DeepEqual(got, want) {
		t.Fatalf("repo-local email should win: got %v, want %v", got, want)
	}
}
