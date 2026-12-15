package cli_test

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/perk11/pipod/internal/cli"
)

func TestParse(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want cli.Options
	}{
		{"no args: all defaults", nil, cli.Options{Agent: "pi"}},
		{"claude", []string{"claude"}, cli.Options{Agent: "claude"}},
		{"codex", []string{"codex"}, cli.Options{Agent: "codex"}},
		{"junie", []string{"junie"}, cli.Options{Agent: "junie"}},
		{"bash", []string{"bash"}, cli.Options{Agent: "pi", Command: cli.Shell}},
		{"stop", []string{"stop"}, cli.Options{Agent: "pi", Command: cli.Stop}},
		{"update", []string{"update"}, cli.Options{Agent: "pi", Command: cli.Update}},
		{"-nn", []string{"-nn"}, cli.Options{Agent: "pi", NoNetwork: true}},
		{"--no-network", []string{"--no-network"}, cli.Options{Agent: "pi", NoNetwork: true}},
		{"-r", []string{"-r"}, cli.Options{Agent: "pi", Recreate: true}},
		{"--recreate", []string{"--recreate"}, cli.Options{Agent: "pi", Recreate: true}},
		{"--no-cache", []string{"--no-cache"}, cli.Options{Agent: "pi", NoCache: true}},
		{"--no-tty", []string{"--no-tty"}, cli.Options{Agent: "pi", NoTTY: true}},
		{"-h", []string{"-h"}, cli.Options{Agent: "pi", Help: true}},
		{"--help", []string{"--help"}, cli.Options{Agent: "pi", Help: true}},
		{"--version", []string{"claude", "--version", "--bogus"}, cli.Options{Agent: "claude", Version: true}},
		{
			"-- ends option parsing",
			[]string{"--", "--print", "summary"},
			cli.Options{Agent: "pi", ExtraArgs: []string{"--print", "summary"}},
		},
		{"-- with nothing after it", []string{"--"}, cli.Options{Agent: "pi", ExtraArgs: nil}},
		{
			"-- preserves args verbatim, even pipod's own words",
			[]string{"--", "--print", "hello world", "--flag", "stop", "-r"},
			cli.Options{Agent: "pi", ExtraArgs: []string{"--print", "hello world", "--flag", "stop", "-r"}},
		},
		{
			"options before -- are still parsed",
			[]string{"claude", "-nn", "--no-tty", "--", "--permission-mode", "plan"},
			cli.Options{Agent: "claude", NoNetwork: true, NoTTY: true, ExtraArgs: []string{"--permission-mode", "plan"}},
		},
		{
			"agent and -nn with stop",
			[]string{"claude", "-nn", "stop"},
			cli.Options{Agent: "claude", NoNetwork: true, Command: cli.Stop},
		},
		{
			"agent and -nn with update",
			[]string{"codex", "-nn", "update"},
			cli.Options{Agent: "codex", NoNetwork: true, Command: cli.Update},
		},
		{
			"flags combine freely",
			[]string{"--no-cache", "-r", "-nn", "--no-tty"},
			cli.Options{Agent: "pi", NoCache: true, Recreate: true, NoNetwork: true, NoTTY: true},
		},
		{"later agent wins", []string{"claude", "codex", "junie"}, cli.Options{Agent: "junie"}},
		{"stop beats update and bash in any order", []string{"stop", "bash", "update"}, cli.Options{Agent: "pi", Command: cli.Stop}},
		{"update beats bash", []string{"update", "bash"}, cli.Options{Agent: "pi", Command: cli.Update}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := cli.Parse(c.args)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if len(got.ExtraArgs) == 0 {
				got.ExtraArgs = nil
			}
			if !reflect.DeepEqual(got, c.want) {
				t.Errorf("Parse(%q)\n got %+v\nwant %+v", c.args, got, c.want)
			}
		})
	}
}

func TestParseUnknown(t *testing.T) {
	// `pi` is the default agent and deliberately not a subcommand.
	for _, arg := range []string{"--bogus", "pi", "-x", ""} {
		_, err := cli.Parse([]string{"-r", arg, "--help"})
		var unknown *cli.UnknownOptionError
		if !errors.As(err, &unknown) {
			t.Fatalf("Parse(%q) error = %v, want UnknownOptionError", arg, err)
		}
		if unknown.Arg != arg || err.Error() != "unknown option: "+arg {
			t.Errorf("error = %q for %q", err, arg)
		}
	}
}

func TestHelpStopsBeforeLaterErrors(t *testing.T) {
	o, err := cli.Parse([]string{"--help", "--bogus"})
	if err != nil || !o.Help {
		t.Fatalf("got %+v, %v", o, err)
	}
}

func TestUsage(t *testing.T) {
	for _, want := range []string{
		"Usage: pipod [claude|codex|junie] [OPTIONS] [COMMAND] [-- ARGS...]",
		"  stop              Stop the current workspace/agent container",
		"  update            Upgrade the agent inside the existing container via its own self-update",
		"global npm installs under /usr/local",
		"sudo -H",
		"recreates the container",
		"  junie             Run the JetBrains Junie CLI agent",
		"--no-tty",
		"no pseudo-tty",
		"-h, --help        Show this help message and exit",
		"Anything after `--` is forwarded",
		`pipod -- --print "summary"`,
	} {
		if !strings.Contains(cli.Usage, want) {
			t.Errorf("usage is missing %q", want)
		}
	}
}

func TestVMLimits(t *testing.T) {
	args := []string{"--cpus=all", "junie", "--disk", "40g", "--memory", "512M", "--", "--cpus", "42"}
	o, err := cli.ParseVM(args)
	if err != nil || o.Limits.CPUs != "all" || o.Limits.Disk != "40G" || o.Limits.Memory != "512M" || o.Agent != "junie" || !reflect.DeepEqual(o.ExtraArgs, []string{"--cpus", "42"}) {
		t.Fatalf("%+v, %v", o, err)
	}
	if _, err := cli.Parse(args); err == nil {
		t.Fatal("Docker accepted VM flags")
	}
	for _, bad := range [][]string{{"--memory"}, {"--memory", "-2G"}, {"--disk", "0G"}, {"--disk", "12"}, {"--memory", "1.5G"}, {"--cpus", "0"}, {"--cpus=256"}, {"--cpus", "1", "stop"}} {
		if _, err := cli.ParseVM(bad); err == nil {
			t.Errorf("accepted %v", bad)
		}
	}
}
