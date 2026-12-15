# Embedded by pipod. Keep the native Codex local-daemon connection: /rc is
# unavailable both with --no-daemon and with an explicit --remote socket.
if [[ ${PIPOD_NO_NETWORK-} == 1 || ${PIPOD_NO_TTY-} == 1 ]]; then
    exec codex "$@"
fi
case "${1-}" in
    exec|e|review|login|logout|mcp|plugin|app-server|remote-control|completion|update|doctor|sandbox|debug|features|--help|-h|--version|-V)
        exec codex "$@" ;;
esac

# Each client holds a shared lock. Serialize joins and departures so the
# last client cannot stop the server underneath a new one.
dir="${TMPDIR:-/tmp}/pipod-codex-$UID"
mkdir -p -m 700 "$dir" || exit 1
exec 8>"$dir/gate" 9>"$dir/clients"
flock 8 || exit 1
if flock -nx 9; then
    settings="$CODEX_HOME/app-server-daemon/settings.json"
    mkdir -p -m 700 "${settings%/*}" || exit 1
    if [[ ! -e "$settings" ]]; then
        # Import the previous pipod opt-in once. After that /rc owns it.
        enabled=false
        [[ -f "$CODEX_SQLITE_HOME/remote-control" ]] && enabled=true
        # The separate updater otherwise outlives even a stopped daemon.
        (set -C; printf '{"remoteControlEnabled":%s,"updater":{"autoUpdateEnabled":false}}\n' "$enabled" > "$settings") || exit 1
    fi
    # Leave an independently started server running when pipod exits.
    if codex app-server daemon version >/dev/null 2>&1; then
        touch "$dir/external"
    else
        rm -f "$dir/external"
    fi
fi
flock -s 9 || exit 1
flock -u 8

leave() {
    flock 8 || return
    if flock -nx 9 && [[ ! -e "$dir/external" ]]; then
        codex app-server daemon stop 8>&- 9>&- >/dev/null
    fi
}
trap leave EXIT
codex "$@" 8>&- 9>&-
