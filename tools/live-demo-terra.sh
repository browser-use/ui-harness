#!/bin/sh
set -eu
set +x

demo=$(CDPATH='' cd -- "$(dirname "$0")" && pwd)/live-demo.sh
UIH_MODEL=gpt-6.1-terra
export UIH_MODEL
case ${1:-} in
    ''|-h|--help) exec "$demo" "$@" ;;
esac
if [ "${PRIVACY_CHECK:-0}" = 1 ]; then
    exec "$demo" "$@"
fi
if [ -n "${UIH_RELAY_URL:-}" ]; then
    : "${UIH_RELAY_TOKEN:?Set UIH_RELAY_TOKEN for the configured relay}"
    exec "$demo" "$@"
fi

[ "$(uname -s)" = Darwin ] || { echo 'The live demo requires macOS.' >&2; exit 1; }
host=skydive.exe.xyz
port=$(python3 -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1])')
UIH_RELAY_TOKEN=$(openssl rand -hex 32)
UIH_RELAY_URL="ws://127.0.0.1:$port"
export UIH_RELAY_TOKEN UIH_RELAY_URL
unset UIH_PROXY_TOKEN_FILE

umask 077
session=$(mktemp -d)
ssh_pid=
demo_pid=
# shellcheck disable=SC2317
cleanup() {
    trap '' HUP INT TERM
    if [ -n "$demo_pid" ]; then
        kill -TERM "$demo_pid" 2>/dev/null || :
        wait "$demo_pid" 2>/dev/null || :
    fi
    # EOF on SSH stdin tells the VM to stop its relay. SSH then closes the forward.
    exec 3>&-
    if [ -n "$ssh_pid" ]; then
        wait "$ssh_pid" 2>/dev/null || :
    fi
    rm -rf "$session"
}
trap cleanup EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM
mkfifo "$session/input"

# Keep the relay and its local forward on one SSH connection. Send the token
# over stdin so it never appears in an SSH command line.
# shellcheck disable=SC2016
ssh -T -o BatchMode=yes -o ConnectTimeout=10 -o ExitOnForwardFailure=yes \
    -o ControlPath=none -o ServerAliveInterval=10 -o ServerAliveCountMax=2 \
    -L "127.0.0.1:$port:127.0.0.1:$port" "$host" '
    set -eu
    IFS= read -r port
    IFS= read -r UIH_RELAY_TOKEN
    export UIH_RELAY_TOKEN
    unset UIH_MODEL UIH_MODEL_BASE UIH_MODEL_KEY_FILE UIH_MODEL_TOKEN_FILE
    if [ -x "$HOME/ui-harness/ui-harness" ]; then
        cli="$HOME/ui-harness/ui-harness"
    else
        cli=ui-harness
    fi
    exec 3<&0
    "$cli" relay --listen "127.0.0.1:$port" --model gpt-6.1-terra </dev/null 3<&- &
    relay_pid=$!
    (
        IFS= read -r unused <&3 || :
        kill -TERM "$relay_pid" 2>/dev/null || :
    ) &
    monitor_pid=$!
    trap "kill -TERM $relay_pid $monitor_pid 2>/dev/null || :; wait $relay_pid $monitor_pid || :" EXIT
    trap "exit 1" HUP INT TERM
    wait "$relay_pid"
' <"$session/input" >"$session/ssh.log" 2>&1 &
ssh_pid=$!
exec 3>"$session/input"

relay_failed() {
    cat "$session/ssh.log" >&2
    printf 'Could not start the Terra relay through SSH to %s. Have dispatch set UIH_RELAY_URL and UIH_RELAY_TOKEN via its own tunnel (Cyprus).\n' "$host" >&2
    exit 1
}
(trap '' PIPE; printf '%s\n' "$port" "$UIH_RELAY_TOKEN" >&3) || relay_failed

relay_ready() {
    # An authenticated request without a WebSocket upgrade receives HTTP 426.
    # This also rules out a different relay already listening on the VM port.
    response=$(printf 'header = "Authorization: Bearer %s"\n' "$UIH_RELAY_TOKEN" |
        curl --config - --noproxy '*' --max-time 1 -s -o /dev/null -w '%{http_code}' \
            "http://127.0.0.1:$port/v1/live") || return 1
    [ "$response" = 426 ]
}
attempts=0
until relay_ready; do
    attempts=$((attempts + 1))
    if [ "$attempts" -ge 60 ] || ! kill -0 "$ssh_pid" 2>/dev/null; then
        relay_failed
    fi
    sleep 0.5
done

# The wrapper owns the SSH connection until the demo finishes its cleanup.
"$demo" "$@" 3>&- &
demo_pid=$!
status=0
wait "$demo_pid" || status=$?
demo_pid=
exit "$status"
