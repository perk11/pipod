# pipod - Coding agents in containers and VMs

<p align="center">
<img src="./logo.webp" width="194" alt="pipod Logo">
</p>

Run the [pi coding agent](https://github.com/earendil-works/pi),
[Claude Code](https://code.claude.com/), [OpenAI Codex CLI](https://developers.openai.com/codex/cli),
or [JetBrains Junie CLI](https://junie.jetbrains.com/) in a persistent isolated environment for each workspace and agent.

| Command | Environment                                                                          |
| --- |--------------------------------------------------------------------------------------|
| `pipod` | Docker container                                                                     |
| `pipod-vm` | Local Linux VM using [Microsandbox](https://github.com/superradcompany/microsandbox) |

Both commands mount the current directory at `/workspace`. Agents can edit or delete
files in writable mounts. Use `-nn` to restrict guest networking to host services,
including local models reachable via `host.docker.internal`.

This isolates the agent from the host system, which makes the execution of custom code or shell commands significantly safer.
It is vastly more secure than sandbox method that rely on allowing or disallowing specific shell commands.

## Quick Start

Install Docker and [Go](https://go.dev/dl/) 1.24+. From the repository root, run
`make` to build `./pipod` and `./pipod-vm`, or `make install` to install both in
`GOBIN` (usually `~/go/bin`).

From your project directory, choose a runtime and agent.

```bash
pipod                            # pi in Docker
pipod-vm                         # pi in a VM
pipod claude bash                # shell in the Claude container
pipod-vm claude bash             # shell in the Claude VM
pipod-vm codex --no-tty -- --version
pipod-vm junie -nn               # host-only network
pipod-vm claude update
pipod-vm claude stop
```


Each project directory is assigned its own VM and/or Docker container (separate per agent).
The current directory is then mounted at `/workspace`. 

Starting another `pipod` instance reuses the existing container/VM for the requested agent/mode, so any installed packages persist between
sessions. The container is automatically stopped (but kept on disk for reuse) once every session exits.

Configuration is mounted from `~/.pipod/` and is shared across all containers. If this directory does not exist, it
will be bootstrapped from `~/.pi/agent/` during the first run.

Per-workspace state is stored under `~/.pipod/workspaces/`, organized by workspace path **and split by agent** — each
workspace gets a `pi/`, `claude/`, `codex/`, and `junie/` subdirectory holding that agent's per-project data (sessions and other
session-scoped files, bind-mounted over the shared agent home so projects don't clobber each other) plus an optional
`config/` override. If a `config/` folder exists for an agent, it replaces the shared agent config for that workspace,
allowing per-workspace model, auth, skills, plugins or settings overrides.

To access LLMs or anything else running on `localhost`, use `host.docker.internal` as the host, this works with both Docker and Microsandbox.

Your git identity carries over: if the container/VM has no `~/.gitconfig`, pipod creates one with the `user.name` and
`user.email`. An existing file is never changed, so this happens once per container. Nothing
else from your host git config is copied, so signing and credential helpers aren't passed through.

> **Permissions:** The host UID/GID are mapped directly into the container so that file permissions match your local
> host user.

## CLI Arguments

Both commands accept the same arguments. Container operations apply to the corresponding VM with `pipod-vm`.

| Flag                  | Description                                                                                            |
|-----------------------|--------------------------------------------------------------------------------------------------------|
| `claude`              | Run the Claude Code agent instead of pi (separate image & container). Can combine with the flags below.|
| `codex`               | Run the OpenAI Codex CLI agent instead of pi (separate image & container). Can combine with the flags below.|
| `junie`               | Run the JetBrains Junie CLI agent instead of pi (separate image & container). Can combine with the flags below.|
| `-r`, `--recreate`    | Force recreate the container (image rebuilt from cache); discards anything installed inside it         |
| `--no-cache`          | Build the image without Docker cache (forces an agent upgrade)                                         |
| `-nn`, `--no-network` | Block internet access; only allow reaching the host (host.docker.internal). Uses a separate container. |
| `--no-tty`            | Allocate stdin (`-i`) but no pseudo-tty (`-t`); for piping input or running the agent non-interactively.|
| `-h`, `--help`        | Show the help message                                                                                  |
| `--version`           | Show which build of pipod this is (useful to tell whether `./pipod` is stale after a `git pull`)       |
| `bash`                | Open an interactive shell inside the container                                                         |
| `stop`                | Stop the current workspace/agent container without removing it (it is reused next time). Honors the agent and `-nn`/`-r` selection, e.g. `pipod claude -nn stop`. |
| `update`              | Upgrade the agent inside the existing container via its own self-update (`pi update --self`, `claude update`, `codex update`, or `junie update`). pi/claude/codex are global npm installs under root-owned `/usr/local`, so they run as root (`sudo -H`); Junie updates its user-owned binary, so it needs no sudo. Doesn't rebuild the image or recreate the container, so packages installed inside are preserved, but updates won't carry over to other projects. Needs Internet, so it won't work with `--no-network`.|
| `--`                  | End of pipod's own options. Everything after `--` is forwarded verbatim to the agent (or to `bash` in shell mode). |

Flags can be combined, e.g. `pipod --no-cache -r -nn` rebuilds without cache and recreates the no-network container.

```bash
pipod stop                 # stop the pi container for this workspace
pipod claude stop          # stop the Claude container
pipod-vm codex stop           # stop the Codex VM
pipod -nn stop             # stop the no-network pi container

pipod update               # upgrade pi inside its existing container
pipod-vm claude update        # upgrade Claude Code inside its existing VM
pipod codex update         # upgrade Codex CLI inside its existing container
pipod junie update         # upgrade Junie inside its existing container

# Pass arguments through to the agent
pipod -- --print "Summarize this codebase"      # runs `pi --print "..."`
pipod claude -- --permission-mode plan          # runs `claude --permission-mode plan`

# Non-interactive: pipe input without allocating a TTY
pipod --no-tty -- --print "What files are here?" < /dev/null
```

Only the agent writes to stdout; pipod's own messages (and the `docker build` log) go to stderr. So
`pipod --no-tty -- --print "..." > answer.txt` captures just the agent's answer. pipod exits with the agent's exit
code.

If a container's mounts are out of date, pipod asks whether to recreate it — but only when it is run from a terminal.
In a script or with piped input it keeps the container as it is and prints a warning; use `-r` to recreate it.

## Network Isolation (--no-network)

By default, a pipod container has full internet access. Pass `-nn` / `--no-network` to lock it down to host-only:

```bash
pipod -nn
```

This puts the container on an isolated Docker network (`pipod-no-net`) with no route to the internet, while pointing
`host.docker.internal` at that network's on-link bridge gateway so the host (and any models running on your host) stays
reachable. On startup pipod probes real connectivity and warns if the internet is still reachable or the host isn't
to confirm that nothing went wrong.

Because the two modes use separate containers (`pipod-<slug>-nonet` for `--no-network` alongside the normal
`pipod-<slug>`), switching between them is instant, but each container keeps its own installed packages.
`-r` only recreates the corresponding container.

## Microsandbox VMs

On first use, `pipod-vm` downloads Microsandbox to `~/.pipod/bin/msb`. Docker builds
the agent image locally when creating or replacing a VM. Existing VMs start without Docker.
After the last session exits, `pipod-vm` stops the VM if it is idle. Run
`~/.pipod/bin/msb ls` to list VMs.

New VMs use all available logical CPUs, 8 GiB of memory and a 10 GiB root disk.
To override these defaults globally, set any of the following fields in `~/.pipod/config.json`.

```json
{
  "vm": {
    "cpus": 4,
    "memory": "4G",
    "disk": "20G"
  }
}
```

Use a positive CPU count or `"all"`. Sizes take a whole number followed by `M` (MiB)
or `G` (GiB). These defaults apply only when creating or replacing a VM.
The following flags are specific to `pipod-vm` and override the defaults.

```bash
pipod-vm codex --cpus 2 --memory 4G --disk 30G
pipod-vm codex --memory 6G    # change only memory
pipod-vm codex                # reuse the saved limits
```

Each VM keeps its own limits. Changes to an existing VM apply in place when possible.
If a change needs a restart, finish active sessions, stop the VM (e.g. `pipod-vm codex stop`)
and retry with the desired flags. **Shrinking the root disk requires replacing the VM.**
Use `-r` to replace it, discarding installed packages and applying the current defaults
plus any flags you specify. Add `--no-cache` to skip the Docker build cache.

## About the Docker Images

The Docker images are separate for each agent and are all based on Ubuntu 26.04 (with a plan to stick to Ubuntu LTS releases). 
Both commands build images locally with Docker. Passwordless sudo is enabled in the container to make dependency installation
simple.

I chose Ubuntu over Alpine to make it easier to run many different projects without compatibility surprises.

`images/pi/Dockerfile` installs the `@earendil-works/pi-coding-agent` npm package, `images/claude/Dockerfile` installs `@anthropic-ai/claude-code`,
`images/codex/Dockerfile` installs `@openai/codex`, and `images/junie/Dockerfile` installs `@jetbrains/junie`. They are embedded
into both binaries at build time. Each command builds the image for the selected agent
(so after editing a Dockerfile, rebuild the binary with `make build`; `pipod --version` shows which commit a binary
was built from). The Dockerfiles are built without a build context, so they can't `COPY` files from the repo. The images also all include `curl` and `git` and some agent-specific CLI tools.

I've only tested this on Linux; it may or may not work on macOS. Windows is not supported (pipod doesn't build
there); use WSL.

## Clean up

To clean up unused containers run `docker system prune`. You will lose any changes you made to the containers that are
not running at the moment this command runs.

## Tests

pipod is covered by Go tests, with no dependencies beyond the Go toolchain. None of them need Docker.

```bash
make test    # go test ./...
make check   # gofmt + go vet + tests
```

* Each package under `internal/` has unit tests next to its code.
* `internal/app` tests every command flow (session, `bash`, `stop`, `update`, `--no-network`, container creation,
  mount-drift detection) in-process against `internal/docker/dockertest`, an in-memory fake Docker that records
  every invocation.
* `cmd/pipod` runs the real compiled binary against `cmd/pipod/testdata/docker-mock`, a fake `docker` executable
  placed first on `PATH`, to cover what the in-process tests bypass.


## Codex remote control

1. Run `pipod codex` in the workspace. When upgrading, accept the recreation prompt to install the new
   mounts. Recreation preserves mounted files and sessions but discards packages installed in the container.
2. Sign in with ChatGPT and enable [multi-factor authentication](https://help.openai.com/en/articles/7967234-managing-multi-factor-authentication-mfa)
   on that account. Type `/rc` in Codex and select **Enable**, then **Add device**.
3. Keep a local session open while using the device. Codex remembers the setting for this workspace.
   Use `/rc` → **Disable** to turn it off.

Each workspace has its own installation ID and managed local server. New and resumed interactive sessions
use that server. Starting Codex with `--no-daemon` or an explicit `--remote` endpoint disables the local
`/rc` controls. The offline container has separate server directories with a `-nonet` suffix.

## Junie Authentication

Junie needs a JetBrains-Account credential, independent of your model profile (a `custom:` model's
own `apiKey` routes the LLM call but does **not** satisfy the gate). On your **host** this is usually already in place
with **no separate Junie login**: if you're signed into a JetBrains IDE or Toolbox, Junie reuses that sign-in.

That credential is stored in `~/.junie/secure_credentials.json`, which pipod bootstraps from your host on first run
and bind-mounts live thereafter — so **it carries across automatically**: sign in once on the host (directly, or via
the IDE/Toolbox) and every container is already authenticated, with no in-container login needed.

The exception is hosts where Junie keeps the credential in the **OS keyring** instead of the file (macOS Keychain,
Windows Credential Manager, or a Linux keyring Junie prefers): there's no file to copy, so the container starts
unauthenticated — then run `pipod junie` once and complete the login. Junie writes the result to the shared
`~/.junie/secure_credentials.json`, authenticating every later run, workspace container, and `pipod junie -r` recreation.


## Limitations

* The agent inside Docker container cannot run another Docker container.
* `--no-network` uses a separate container from the normal (Internet-enabled) one, so the two don't share installed
  packages - anything installed in one mode's container isn't visible in the other.
* The container name is derived from the absolute workspace path, slugified. A collision is possible if two
  directories slugify to the same value, e.g. `my-project` and `my_project`. If that happens, they will share a
  container.
* The agent can't follow symlinks that point outside of the current directory.

## Motivation

While isolating an environment in a Docker container is a simple task in principle, this project aims to provide an
easy-to-use interface and handle the edge cases (container reuse, automatic stopping, and getting permissions right).

Bash was chosen as the implementation language to avoid runtime dependencies, though I could see switching to something
like Go if there is significant future development.

## Vibe Coding

LLMs were heavily used to build this project, but everything was reviewed, understood, and carefully tested by a human.
This is not your run-of-the-mill AI slop.

