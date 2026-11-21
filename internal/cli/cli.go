// Package cli parses pipod's own command line. It knows nothing about Docker
// or the filesystem.
package cli

import (
	"fmt"

	"github.com/perk11/pipod/internal/agent"
)

// Command is what pipod does with the workspace container. The values are
// ordered by precedence: when several are given, the highest wins.
type Command int

const (
	// Session runs the agent.
	Session Command = iota
	// Shell opens bash instead of the agent.
	Shell
	// Update runs the agent's self-update in the existing container.
	Update
	// Stop kills the container without removing it.
	Stop
)

type Options struct {
	Agent     string
	Command   Command
	Recreate  bool
	NoCache   bool
	NoNetwork bool
	NoTTY     bool
	// Help is set when -h/--help was reached; the other fields are then partial.
	Help bool
	// Version is set when --version was reached, likewise.
	Version bool
	// ExtraArgs is everything after `--`, forwarded verbatim to the agent or bash.
	ExtraArgs []string
}

type UnknownOptionError struct {
	Arg string
}

func (e *UnknownOptionError) Error() string {
	return fmt.Sprintf("unknown option: %s", e.Arg)
}

// Parse reads args (without the program name) left to right and stops at the
// first --help, --version, or unknown argument.
func Parse(args []string) (Options, error) {
	o := Options{Agent: agent.Default}
	for i, arg := range args {
		switch arg {
		case "--":
			o.ExtraArgs = append([]string(nil), args[i+1:]...)
			return o, nil
		case "-nn", "--no-network":
			o.NoNetwork = true
		case "-r", "--recreate":
			o.Recreate = true
		case "--no-cache":
			o.NoCache = true
		case "--no-tty":
			o.NoTTY = true
		case "-h", "--help":
			o.Help = true
			return o, nil
		case "--version":
			o.Version = true
			return o, nil
		case "bash":
			o.Command = max(o.Command, Shell)
		case "update":
			o.Command = max(o.Command, Update)
		case "stop":
			o.Command = max(o.Command, Stop)
		default:
			// The default agent has no subcommand of its own.
			if _, ok := agent.Lookup(arg); !ok || arg == agent.Default {
				return o, &UnknownOptionError{Arg: arg}
			}
			o.Agent = arg
		}
	}
	return o, nil
}

const Usage = `Usage: pipod [claude|codex|junie] [OPTIONS] [COMMAND] [-- ARGS...]

Run the pi, Claude Code, Codex, or Junie agent inside an isolated Docker
container. One persistent container is created per workspace directory, per
agent.

Commands:
  claude            Run the Claude Code agent instead of pi. This selects a
                    separate image and container (pipod-claude-...) and can be
                    combined with all options below, e.g. ` + "`pipod claude bash`" + `.
  codex             Run the OpenAI Codex CLI agent instead of pi. This selects a
                    separate image and container (pipod-codex-...) and can be
                    combined with all options below, e.g. ` + "`pipod codex bash`" + `.
  junie             Run the JetBrains Junie CLI agent instead of pi. This selects
                    a separate image and container (pipod-junie-...) and can be
                    combined with all options below, e.g. ` + "`pipod junie bash`" + `.
  bash              Open an interactive bash shell inside the container
  stop              Stop the current workspace/agent container without removing it
                    (it is reused next time)
  update            Upgrade the agent inside the existing container via its own self-update
                    (` + "`pi update --self`, `claude update`, `codex update`, or `junie update`" + `).
                    pi/claude/codex are global npm installs under /usr/local, so they run as
                    root (sudo -H); Junie updates its user-owned binary, so no sudo. Never
                    recreates the container or rebuilds the image, so apt/npm packages
                    installed inside it are preserved. Needs Internet (won't work with -nn).

Options:
  -nn, --no-network Only allow access to the host (host.docker.internal), block the Internet.
                    Uses a separate container, so toggling -nn keeps each mode's installed packages.
  -r, --recreate    Force recreate the container (image is rebuilt from cache)
  --no-cache        Build the image without Docker cache (forces an agent upgrade)
  --no-tty          Allocate stdin (-i) but no pseudo-tty; for piping input or running
                    the agent non-interactively, e.g. ` + "`pipod --no-tty -- --print \"...\"`" + `
  -h, --help        Show this help message and exit
  --version         Show which build of pipod this is and exit

Anything after ` + "`--`" + ` is forwarded to the agent (or to bash in shell mode) as its
own arguments, e.g. ` + "`pipod -- --print \"summary\"`" + ` runs ` + "`pi --print \"summary\"`" + `.
`
