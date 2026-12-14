#!/bin/sh
set -eu

usage() {
    printf 'Usage: %s [--timeout seconds] <output-directory>\n' "$0"
}

limit=180
case ${1:-} in
    -h|--help) usage; exit 0 ;;
    --timeout)
        [ "$#" -ge 2 ] || { usage >&2; exit 2; }
        limit=$2
        shift 2 ;;
esac
case $limit in
    ''|*[!0-9]*) usage >&2; exit 2 ;;
esac
if [ "$#" -ne 1 ] || ! [ "$limit" -gt 0 ] 2>/dev/null; then
    usage >&2
    exit 2
fi
[ "$(uname -s)" = Darwin ] || { echo "The live demo requires macOS." >&2; exit 1; }
: "${BH_COMPUTER_USE_COMMAND:?Set BH_COMPUTER_USE_COMMAND to the signed Mac Tools app}"

root=$(CDPATH= cd -- "$(dirname "$0")/.." && pwd)
case $1 in
    /*) out=$1 ;;
    *) out=./$1 ;;
esac
umask 077
mkdir -p "$out"
out=$(CDPATH= cd -- "$out" && pwd)
for name in timeline.jsonl observations.jsonl screen.mov relay.log recording.log check.json; do
    if [ -e "$out/$name" ] || [ -L "$out/$name" ]; then
        printf 'Output already exists: %s\n' "$out/$name" >&2
        exit 1
    fi
done

# Select an available loopback port and generate the session token before resetting apps.
port=$(python3 -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1])')
UIH_RELAY_TOKEN=$(openssl rand -hex 32)
UIH_RELAY_URL="http://127.0.0.1:$port"
export UIH_RELAY_TOKEN UIH_RELAY_URL

osascript >/dev/null <<'APPLESCRIPT'
with timeout of 15 seconds
    if application "TextEdit" is running then tell application "TextEdit" to quit
    if application "Google Chrome" is running then tell application "Google Chrome" to quit
end timeout
repeat 40 times
    if not (application "TextEdit" is running) and not (application "Google Chrome" is running) then return
    delay 0.25
end repeat
error "TextEdit or Chrome did not quit. Resolve any save or quit prompts."
APPLESCRIPT
rm -f "$HOME/Desktop/fish.html"

relay_pid=
demo_pid=
cleanup() {
    status=$?
    trap - 0
    trap '' HUP INT TERM
    if [ -n "$demo_pid" ]; then
        kill -TERM "$demo_pid" 2>/dev/null || :
        wait "$demo_pid" 2>/dev/null || :
    fi
    if [ -n "$relay_pid" ]; then
        kill -TERM "$relay_pid" 2>/dev/null || :
        wait "$relay_pid" 2>/dev/null || :
    fi
    printf '%s\n' "$out"
    exit "$status"
}
trap cleanup 0
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM

"$root/ui-harness" relay --listen "127.0.0.1:$port" >"$out/relay.log" 2>&1 &
relay_pid=$!
attempts=0
until curl --noproxy '*' -fsS --max-time 1 "$UIH_RELAY_URL/healthz" >/dev/null 2>&1; do
    attempts=$((attempts + 1))
    if [ "$attempts" -ge 120 ] || ! kill -0 "$relay_pid" 2>/dev/null; then
        printf 'Relay failed to start. See %s/relay.log\n' "$out" >&2
        exit 1
    fi
    sleep 0.5
done

python3 "$root/tools/live-demo.py" run "$out" "$limit" "$root/ui-harness" live \
    --speak "Make a simple one-page fish-themed website in TextEdit, save it as fish.html on the Desktop and open it in Chrome." \
    --speak-at 12 "Make the background ocean blue and add three fish with names." \
    --timeline "$out/timeline.jsonl" &
demo_pid=$!
status=0
wait "$demo_pid" || status=$?
demo_pid=
exit "$status"
