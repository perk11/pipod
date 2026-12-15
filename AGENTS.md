## What this project is

`pipod` and `pipod-vm` run a coding agent — the [pi coding agent](https://github.com/earendil-works/pi),
[Claude Code](https://code.claude.com/), [OpenAI Codex CLI](https://developers.openai.com/codex/cli), or
[JetBrains Junie CLI](https://junie.jetbrains.com/) — inside an
isolated Docker container (`pipod`) or Microsandbox VM (`pipod-vm`), one environment per workspace and agent (selected with the `claude`,
`codex`, or `junie` subcommand). **This repo does not contain any agent's source.** Each agent is installed from npm (latest
version) into the image built from its own `Dockerfile` under `images/pi/`, `images/claude/`, `images/codex/`, or
`images/junie/`. Both Go binaries embed the four image definitions (`go:embed`) so they run without the source checkout.

## Repository layout

| Path                                          | Role                                                                                                                                                       |
|-----------------------------------------------|------------------------------------------------------------------------------------------------------------------------------------------------------------|
| `cmd/pipod-vm/` | Runs local VMs via the shared `internal/entrypoint` and `app.NewVM`. |
| `internal/microsandbox/` | Installs and verifies the pinned runtime in `~/.pipod/bin/` and drives local VMs through the msb CLI. |
| `cmd/pipod/` | `main`: wires the real host (stdio, cwd, home, signals) into `app.App` and exits with its code. Its tests run the compiled binary against `testdata/docker-mock`, a fake `docker` executable. |
| `internal/cli/` | Argument parsing into `cli.Options`, and the `--help` text. Pure; no I/O. |
| `internal/agent/` | One declarative `agent.Spec` per agent (`pi.go`, `claude.go`, `codex.go`, `junie.go`) plus the registry. **Everything that differs between agents lives here**, as data. |
| `internal/layout/` | Pure path arithmetic: workspace slug, container name, host state paths, and the bind-mount plan (`Layout.Binds`). |
| `internal/docker/` | Typed client over the `docker` CLI (`Client`), behind the `Runner` interface. `dockertest/` is the in-memory fake `Runner` used by tests. |
| `internal/state/` | Host-side `~/.pipod` preparation: legacy migration, root-ownership recovery, directory creation, config bootstrap. |
| `internal/hostenv/` | Facts read from the host: timezone, git identity. |
| `internal/app/` | Orchestration: the `stop`, `update`, and session flows (`lifecycle.go`, `session.go`), `--no-network` (`network.go`), and mount-drift detection (`drift.go`). |
| `images/images.go` | Embeds the four Dockerfiles; `Dockerfile(key)` returns one. `docker build` reads it from stdin, so there is **no build context**: a Dockerfile can't `COPY`/`ADD` files from the repo (`TestDockerfilesNeedNoBuildContext`). |
| `images/pi/Dockerfile`                               | Ubuntu-based image: Node 22 + `npm` (distro packages, not nodesource), `fd`, `ripgrep`, pi installed globally, a `ubuntu` user uid/gid-mapped to the host. |
| `images/claude/Dockerfile`                           | Same base/user setup, plus `git` and `gh` (Claude Code's built-in GitHub workflows shell out to `gh`), `jq`, and `less`; no `fd` (Claude Code's Glob tool never shells out to it). Installs `@anthropic-ai/claude-code` globally. Used when invoked as `pipod claude`.                                      |
| `images/codex/Dockerfile`                            | Same base/user setup, plus `git` (no `fd`/`ripgrep` — Codex has built-in search); installs `@openai/codex` globally. Used when invoked as `pipod codex`.            |
| `images/junie/Dockerfile`                            | Same base/user setup, plus `git`, `curl`, `unzip`; installs `@jetbrains/junie` globally. Its postinstall downloads the platform binary into `~/.local/share/junie`, so the build forces `HOME=/home/ubuntu` so the launcher finds it at runtime (otherwise the build-as-root `HOME=/root` would put it in the wrong place). The build then runs `junie update` once to pre-download the latest release (the npm package is version-pinned and lags behind, so each container would otherwise auto-update and re-download the full binary on first run); the stale npm-pinned version is removed. Auto-update stays enabled. Used when invoked as `pipod junie`. |
| `Makefile` | `make build` (→ `./pipod` and `./pipod-vm`), `make install`, `make test`, `make check` (gofmt + vet + tests). |
| `README.md` | User-facing docs. |

All four images install `openssh-client`. It is only a *Recommends* of `git`, which the `--no-install-recommends`
builds drop, so without it `ssh://` and `git@` remotes can't be fetched or pushed from any container. They also all
install `tzdata` (with `DEBIAN_FRONTEND=noninteractive`, which skips its region prompt), so the `TZ` that `pipod` sets
resolves for glibc tools (`date`, git, python), not just Node.

> **All pipod state lives outside the repo**, at `~/.pipod/` on the host (`layout.StateDir`; written `$CONFIG_DIR` below). (On first run
> after the upgrade from the pre-split `~/.pi/pipod/`, pipod moves that directory to `~/.pipod/` once.) For pi the
> whole `$CONFIG_DIR` is mounted into the container as `/home/ubuntu/.pi`; its `agent/{models,auth,settings}.json`
> hold pi's models, API keys, and behavior, bootstrapped from the host's `~/.pi/agent/` on first run. For Claude Code
> the shared config lives under `$CONFIG_DIR/claude/` and is mounted at `/home/ubuntu/.claude` (via
> `CLAUDE_CONFIG_DIR`); `.credentials.json` (auth) and `settings.json` are bootstrapped from the host's `~/.claude/`.
> For Codex the shared config lives under `$CONFIG_DIR/codex/` and is mounted at `/home/ubuntu/.codex` (via
> `CODEX_HOME`); `auth.json` (auth) and `config.toml` are bootstrapped from the host's `~/.codex/`. For Junie the
> shared config lives under `$CONFIG_DIR/junie/` and is mounted at `/home/ubuntu/.junie` (Junie has **no config-dir
> env var**, so its fixed `~/.junie` home is mounted directly — the container `HOME` is `/home/ubuntu`);
> `config.json` (base settings), `settings.json` (user settings, which Junie resolves at HIGHER precedence than
> `config.json`), `allowlist.json` (action allowlist), and `secure_credentials.json` (Junie's credential store) are
> bootstrapped from the host's `~/.junie/`, as are the config DIRECTORIES `models/` (custom model profiles, which embed
> their own BYOK key/base URL and are referenced as `custom:<id>`), `mcp/`, `skills/`, `commands/`, and `agents/` — each
> copied recursively (file-by-file, only if missing) with the same localhost/127.0.0.1 → host.docker.internal rewrite.
> Junie's activation gate needs a JetBrains-Account credential (independent of the model profile); on the host it is
> usually in place with **no separate login** by reusing a JetBrains IDE/Toolbox sign-in. That credential lives in
> `~/.junie/secure_credentials.json` — which IS bootstrapped/mounted here, so it **carries across automatically** (no
> in-container login). The exception is hosts where Junie keeps the credential in the OS keyring instead (macOS Keychain /
> Windows Credential Manager / a Linux keyring Junie prefers): there is no file to copy, so log in once in the container
> (it then writes the shared `secure_credentials.json`), use `--auth`/`JUNIE_API_KEY`, or put provider keys in
> `config.json` `byok` (built-in provider models only). Per-workspace state
> is split by agent under `$CONFIG_DIR/workspaces/<ws>/<agent>/` (`pi`/`claude`/`codex`/`junie`): it holds that agent's
> per-project data (`sessions/`, plus `state/` and `log/` for Codex, `file-history/` for Claude, and `log/` for Junie, all bind-mounted
> over the shared agent home) and an optional `config/` override that replaces the shared agent config for that one
> workspace.

## How `pipod-vm` works

Docker builds the same embedded image for both runtimes. For VM creation, stream
`docker save` into `msb load` once per image ID. Reuse needs only Microsandbox.
VMs mount the shared agent configuration at the override destination, keeping
the parent directory containing the host executable out of the config mount.
Session data is under the agent workspace directory in `vm/` or `vm-nonet/`.
Microsandbox manages disks and imported images in its own local storage.

## How `pipod` works

All logic is agent-agnostic; the per-agent differences are captured in that agent's `agent.Spec` (image tag,
container prefix, config/override/data mounts, env, bootstrap file set, run and update commands). Values below are for the default (`pi`) agent unless a `claude`-, `codex`-, or `junie`-specific note is given.

- **Container name**: `pipod-<sanitized_workspace_path>` (or `pipod-claude-<sanitized_workspace_path>` for Claude
  Code, `pipod-codex-<sanitized_workspace_path>` for Codex, or `pipod-junie-<sanitized_workspace_path>` for Junie), with a `-nonet` suffix under `--no-network`, derived
  from the invocation directory (`WORKSPACE_DIR="$(pwd)"`). Network mode and agent are both encoded in the name, so
  each workspace has up to eight independent containers (pi/claude/codex/junie × net/nonet) that share workspace & config but
  keep their own installed packages; switching `-nn`, `claude`, `codex`, or `junie` just uses the other container.
- **Mounts** (set at `docker run`):
    - the invocation directory → `/workspace` (project files; also the work dir)
    - Shared config home (identical across every workspace): pi `$CONFIG_DIR` (`$HOME/.pipod`) → `/home/ubuntu/.pi`
      (settings, models, auth, skills); Claude `$CONFIG_DIR/claude` → `/home/ubuntu/.claude` (settings, CLAUDE.md,
      skills, agents, plugins, `.credentials.json`); Codex `$CONFIG_DIR/codex` → `/home/ubuntu/.codex` (`config.toml`,
      `AGENTS.md`, rules, `auth.json`); Junie `$CONFIG_DIR/junie` → `/home/ubuntu/.junie` (`config.json`,
      `settings.json`, `allowlist.json`, `secure_credentials.json`, plus the `models/`/`mcp/`/`skills/`/`commands/`/
      `agents/` config dirs; the JetBrains-Account credential for the activation gate lives in `secure_credentials.json`
      and carries across automatically — unless the host stores it in the OS keyring instead (then log in once in the
      container). See the Config bootstrap note).
    - Per-workspace **config override**, only if `workspaces/<ws>/<agent>/config` exists. For pi `…/pi/config` →
      `/home/ubuntu/.pi/agent` (a sub-mount shadowing just the agent dir, alongside the shared `~/.pi`); for Claude
      `…/claude/config` → `/home/ubuntu/.claude`, Codex `…/codex/config` → `/home/ubuntu/.codex`, and Junie
      `…/junie/config` → `/home/ubuntu/.junie` the override shares
      the config mount's destination, so it is mounted **instead of** the shared config (two binds can't occupy one
      path), wholesale-replacing it for that workspace.
    - Per-workspace **data** (`workspaces/<ws>/<agent>/…`), bind-mounted over the matching path in the shared agent
      home so each project keeps its own history (the in-container cwd is always `/workspace`, so without these
      overlays all workspaces would share/clobber the same project state):
        - pi `…/pi/sessions` → `/home/ubuntu/.pi/agent/sessions`.
        - Claude `…/claude/sessions` → `/home/ubuntu/.claude/projects` (transcripts, auto memory, subagents,
          tool-results); `…/claude/file-history` → `/home/ubuntu/.claude/file-history` (checkpoint snapshots);
          `…/claude/history.jsonl` → `/home/ubuntu/.claude/history.jsonl` (prompt history).
        - Codex `…/codex/sessions` → `/home/ubuntu/.codex/sessions` (rollout transcripts); `…/codex/state` →
          `/home/ubuntu/.codex/state` (SQLite DBs `state_5.sqlite`, `logs_2/goals_1/memories_1.sqlite`, relocated out
          of the shared `CODEX_HOME` via `CODEX_SQLITE_HOME` so concurrent projects can't corrupt the WAL state);
          `…/codex/log` → `/home/ubuntu/.codex/log`; `…/codex/history.jsonl` → `/home/ubuntu/.codex/history.jsonl`.
        - Junie `…/junie/sessions` → `/home/ubuntu/.junie/cli-sessions/sessions` (per-task transcripts:
          `events.jsonl`, `transcript.md`, `subagents/`); `…/junie/log` → `/home/ubuntu/.junie/logs` (app + upgrade
          logs).
    - Auto-cleaned ephemera (shell-snapshots, paste/image caches, session-env, debug, plans, tasks) and Codex's
      self-update package cache are intentionally left in the shared home: they are keyed by session UUID (never
      collide across workspaces) and are transient.
- **Env**: pi `PI_CODING_AGENT_DIR=/home/ubuntu/.pi/agent`; Claude `CLAUDE_CONFIG_DIR=/home/ubuntu/.claude`; Codex
  `CODEX_HOME=/home/ubuntu/.codex` plus `CODEX_SQLITE_HOME=/home/ubuntu/.codex/state`; Junie sets **no** env var — it
  has no documented config-dir override, so it uses its default `~/.junie` (which is `/home/ubuntu/.junie` in the
  container) and `~/.local/share/junie` for the binary/versions (baked into the image, not bind-mounted). Every agent also gets
  `TZ=<host IANA zone>` at `docker run` (from `hostenv.Timezone`: a non-path `$TZ`, else the `/etc/localtime` symlink
  target, else `/etc/timezone`; omitted if none resolves). It's captured once at creation, so a changed host timezone
  needs `-r`. Claude Code's `~/.claude.json`
  (app state/per-project trust) is **not** relocatable via `CLAUDE_CONFIG_DIR`; it lives in `$HOME` inside the
  container, and since containers are per-workspace each workspace keeps its own (auth persists through the shared
  `.credentials.json`).
- **Git identity**: before every session or shell, `syncGitIdentity` (`internal/app`) checks for `~/.gitconfig` in the container and
  does nothing if it exists. Otherwise it runs `git config --global` there for the host's `user.name`/`user.email`, read
  from the workspace dir so repo-local and `includeIf` config apply. Its own write creates the file, so this normally
  happens once per container, and a changed host identity isn't picked up until the file is removed. It uses global
  config rather than `GIT_AUTHOR_*`/`GIT_COMMITTER_*` so that the config of repos inside the container still wins. The
  rest of the host's git config isn't copied.
- **User**: runs as `ubuntu`, uid/gid remapped to the host user via `--build-arg HOST_UID`/`HOST_GID`, so files written
  in the container are owned by the host user.
- **Reuse vs recreate**: `pipod` reuses an existing container for the workspace/agent (`docker start` + `docker
  exec`); `pipod -r` force-recreates it. The image is built whenever a container is created (layer-cached, so cheap
  when unchanged), not when one is reused. A reused container whose mounts no longer match what pipod would create
  (`drift.go`) triggers a prompt to recreate it. Recreating discards what was installed in the container, so only an
  answer typed at a terminal counts: if stdin is not a terminal (piped input, a script), or ends without an answer,
  the container is kept with a warning and stdin is left untouched for the session.
- **Output**: stdout carries only the agent's (or shell's, or updater's) output, plus `--help`/`--version`. pipod's
  own progress messages, warnings, and the `docker build` log go to stderr, so `pipod --no-tty -- --print … > out.txt`
  captures just the agent.
- **Exit code and auto-stop**: pipod exits with the agent's (or shell's, or updater's) exit code; if docker was
  killed by a signal, that is `128 + signal`, as a shell reports it. After a session or update ends, whatever its
  exit code, the container is stopped in the background if it is running with only its idle processes (init +
  `sleep`) left. If pipod can't tell (docker fails to list the processes), it warns and leaves the container running
  rather than risk killing another session's container.
- **Signals**: `cmd/pipod` turns SIGINT, SIGHUP, and SIGTERM into cancellation of the context that is threaded
  through every flow and docker call. Cancellation sends SIGTERM to the docker command that is running, keeps any
  further one from starting, and makes pipod exit with `128 + signal` — in particular, a Ctrl-C during startup never
  ends in a session. The auto-stop still runs (under a detached, time-limited context), which is the reason the
  signals are caught at all. It starts by ignoring SIGHUP (`App.IgnoreHangup`): a closing terminal sends several, and
  only an *ignored* signal is inherited by the docker commands the cleanup spawns. A second Ctrl-C kills pipod.
- **Docker failures are not "missing"**: `Client.Inspect`/`InspectNetwork` report a missing object only when docker
  says so ("No such …"/"not found"); any other failure (daemon down, no permission) is an error carrying docker's
  message, so pipod never builds a second container or reports an existing one as absent because docker was
  unreachable.
- **Config bootstrap**: on run, missing essential files are copied from the host with `localhost`/`127.0.0.1`
  rewritten to `host.docker.internal`. pi: `models.json`/`auth.json` from `~/.pi/agent/`. Claude: `.credentials.json`
  (auth)/`settings.json` from `~/.claude/`. Codex: `auth.json` (auth)/`config.toml` from `~/.codex/`. Junie:
  `config.json`/`settings.json`/`allowlist.json`/`secure_credentials.json` plus the `models/`/`mcp/`/`skills/`/`commands/`/`agents/`
  config directories from `~/.junie/`. Note Junie's activation gate needs a JetBrains-Account credential (independent
  of the model profile); it lives in `secure_credentials.json` and so **carries across automatically** when the host
  stores it there (no in-container login). The exception is hosts where Junie keeps it in the OS keyring instead (macOS
  Keychain / Windows Credential Manager / a Linux keyring Junie prefers) — then there's no file to copy, so log in once
  in the container (which writes the shared `secure_credentials.json`), use `--auth`/`JUNIE_API_KEY`, or `byok` in
  `config.json` for built-in provider models. The same bootstrap
  also applies inside the per-workspace override dir if it exists.

## Directory ownership

Docker creates bind-mount sources as `root` when the host path doesn't exist at `docker run`/`docker start` time. A
root-owned directory is unwritable by the in-container `ubuntu` user and causes `EACCES: permission denied`. This bites
in two scenarios: first container creation, **and** reusing an existing container after a config tree was deleted —
Docker then recreates the missing bind sources as root on `docker start`, and the (previously create-only) ownership fix
never ran.

`pipod` therefore runs `state.Prepare` on **every** session invocation, before both `docker run` and `docker start`
(and before the `docker start` of `pipod update`). It first
`chown`s any root-owned subtree under `~/.pipod` back to the invoking user (`recoverOwnership` scans the config root
and `chown -R`s each root-owned entry it finds — covering both ancestors that would block `mkdir -p` and stale descendants
from older mount layouts — via `sudo -n` if available, else exits with the exact command to run), then `mkdir -p`s the
shared config dir (`~/.pipod/agent` for pi, `~/.pipod/claude` for Claude, `~/.pipod/codex` for Codex, `~/.pipod/junie` for Junie) and that agent's
per-workspace data dirs/files under `~/.pipod/workspaces/<ws>/<agent>/` (`sessions/` for all; `state/` + `log/` for
Codex; `file-history/` for Claude; `log/` for Junie; plus the `history.jsonl` file for Claude/Codex), and bootstraps the agent's essential
config (`models.json`/`auth.json` for pi; `.credentials.json`/`settings.json` for Claude; `auth.json`/`config.toml` for
Codex; `config.json`/`settings.json`/`allowlist.json`/`secure_credentials.json` for Junie) from the host if missing.
Docker creates a missing bind source as a *directory* even when a file was to be mounted, so an empty directory found
where `history.jsonl` belongs is replaced by the file (a non-empty one is reported, not deleted).

## Architecture

Dependencies point one way: `cmd/pipod` → `app` → {`cli`, `agent`, `layout`, `state`, `hostenv`, `docker`, `images`}.
The leaf packages don't know about each other, except that `cli` and `layout` read `agent.Spec`, `state` takes a
`layout.Layout`, and `layout` uses the
`docker.Bind` type.

Rules that keep this maintainable:

- **Standard library only.** No third-party modules; Docker is driven through its CLI, not the Engine SDK. That keeps
  the build trivial and makes pipod honor the user's Docker contexts and credential helpers. Don't add a dependency
  without a strong reason.
- **Agent differences are data, not code.** If a change needs `if agent == …` outside `internal/agent`, add a field to
  `agent.Spec` instead. To add an agent: add `internal/agent/<key>.go`, list it in `registry`, add
  `images/<key>/Dockerfile` (embedded by the `*/Dockerfile` pattern in `images/images.go`), and add its subcommand
  to the usage text in `internal/cli`. `TestSpecInvariants` checks the rest.
- **Docker and every other process go through `app.App`'s fields** (`Docker`, `RunHost`, `GitIdentity`), as do stdio,
  `Sleep`, and signal dispositions (`IgnoreHangup`). No package reads `os.Args`, the environment, or the cwd except
  `cmd/pipod` and `app.New`. This is what lets every flow be tested in-process against `dockertest.Fake`. The
  filesystem is the exception: `internal/state`, `hostenv.Timezone`, and `app` itself read and write real files, so
  tests point `Home`, `Workspace`, and `EtcDir` at throwaway directories instead of faking it.
- **Every docker command line is built in `internal/docker/client.go`.** `app` calls typed methods and never
  assembles docker arguments itself.
- **`layout.Slug` and the container-name scheme are a compatibility contract**: existing containers and state
  directories are keyed by them. Changing either orphans users' containers and session history. One known, accepted
  difference from the bash script: `Slug` replaces each non-ASCII *character* with one `_`, whatever the locale. The
  script did the same under a UTF-8 locale but replaced each *byte* under `LC_ALL=C`/POSIX, so a workspace with a
  non-ASCII path that was only ever used from a non-UTF-8 locale gets a new container name and state directory.
  Don't "fix" this by making `Slug` depend on the locale.

## Development

```bash
make build   # build both binaries (also the default make target)
make test    # go test ./...   (no Docker needed)
make check   # gofmt + go vet + tests; run before committing
```

Test a behavior change at the lowest level that can see it: pure logic in its own package, a flow in
`internal/app/app_test.go` against the fake Docker. `cmd/pipod` tests only cover what in-process tests can't (main's
wiring, spawning a real `docker` process); keep them few.

## Commands

```bash
pipod             # build pi image, reuse or create container, run pi
pipod -r          # force recreate the pi container (image rebuilt from cache)
pipod claude      # use the Claude Code image/container instead, run claude
pipod claude -r   # force recreate the Claude container
pipod codex       # use the Codex image/container instead, run codex
pipod codex -r    # force recreate the Codex container
pipod junie       # use the Junie image/container instead, run junie
pipod junie -r    # force recreate the Junie container
pipod bash        # shell inside the pi container (add `claude`, `codex`, or `junie` for the others)
pipod update      # upgrade pi inside its existing container via `sudo -H pi update --self` (add `claude`/`codex`/`junie`
                    # for the others: `sudo -H claude update`/`sudo -H codex update`/`junie update`). pi/claude/codex
                    # are global npm installs under root-owned /usr/local, so they self-update as root (sudo -H,
                    # HOME pinned to /root so npm's cache doesn't become root-owned in the mounted user home);
                    # Junie updates its user-owned platform binary under ~/.local, so no sudo. Brings the container
                    # to a running state (start/unpause, never recreate), runs the agent's self-update in place,
                    # and stops the container again unless a session is using it.
pipod --version   # which build this is (the VCS version stamped by the Go toolchain; "+dirty" = uncommitted changes)
```

## Conventions & guardrails

- **All state is host-side**: both the shared config and the per-workspace `workspaces/` state live at `~/.pipod/`
  (outside the repo, never baked into the image; runtime bind-mounts). Don't rely on any of it being baked into the
  image.
- **Don't break UID/GID mapping**: the `--build-arg HOST_UID`/`HOST_GID` + `USER ubuntu` setup is what makes host-owned
  files writable in the container. Preserve it.
- **This repo wraps agents, it doesn't fork them**: behavior changes to pi, Claude Code, Codex, or Junie itself belong
  upstream, or in their own config/extensions — not as patches here. Each agent's own environment variables and
  config-file locations (e.g. `CLAUDE_CONFIG_DIR`, `.credentials.json`, `CODEX_HOME`, `auth.json`, Junie's fixed
  `~/.junie` home) are relied upon,
  not reimplemented.
