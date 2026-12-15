#!/bin/sh
set -eu

usage() {
    printf 'Usage: [NO_PRIVACY_MASK=1] %s [--timeout seconds] <output-directory>\n       [NO_PRIVACY_MASK=1] PRIVACY_CHECK=1 %s\n' "$0" "$0"
}

root=$(CDPATH= cd -- "$(dirname "$0")/.." && pwd)
if [ "${NO_PRIVACY_MASK:-0}" = 1 ]; then
    export UIH_NO_PRIVACY_MASK=1
fi
if [ "${PRIVACY_CHECK:-0}" = 1 ]; then
    exec "$root/ui-harness" live --privacy-check
fi

limit=300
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
command -v ffmpeg >/dev/null 2>&1 || { echo "Install FFmpeg to record the live frames." >&2; exit 1; }
# Use the installed helper as configured. See docs/live.md for optional builds.
: "${BH_COMPUTER_USE_COMMAND:?Set BH_COMPUTER_USE_COMMAND to the signed Mac Tools app}"
chrome='/Applications/Google Chrome.app/Contents/MacOS/Google Chrome'
[ -x "$chrome" ] || { echo "Install Google Chrome in /Applications." >&2; exit 1; }

case $1 in
    /*) out=$1 ;;
    *) out=./$1 ;;
esac
umask 077
mkdir -p "$out"
out=$(CDPATH= cd -- "$out" && pwd)
for name in timeline.jsonl relay-events.jsonl observations.jsonl screen.mov relay.log recording.log check.json chrome.log chrome-profile chrome-tab.json; do
    if [ -e "$out/$name" ] || [ -L "$out/$name" ]; then
        printf 'Output already exists: %s\n' "$out/$name" >&2
        exit 1
    fi
done

port=
if [ -n "${UIH_RELAY_URL:-}" ]; then
    : "${UIH_RELAY_TOKEN:?Set UIH_RELAY_TOKEN for the configured relay}"
else
    # Select a loopback port and generate a session token before resetting apps.
    port=$(python3 -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1])')
    UIH_RELAY_TOKEN=$(openssl rand -hex 32)
    UIH_RELAY_URL="http://127.0.0.1:$port"
fi
export UIH_RELAY_TOKEN UIH_RELAY_URL
if [ -n "${UIH_PROXY_TOKEN_FILE:-}" ]; then
    export UIH_PROXY_TOKEN_FILE
fi

# asuser selects the Aqua bootstrap namespace. It keeps the caller's UID,
# so start the demo as the account that owns the logged-in desktop.
gui_uid=$(/usr/bin/stat -f %u /dev/console)
if [ "$gui_uid" = 0 ] || [ "$gui_uid" != "$(/usr/bin/id -u)" ]; then
    printf 'Run the demo as the logged-in desktop user (UID %s).\n' "$gui_uid" >&2
    exit 1
fi
aqua() {
    /bin/launchctl asuser "$gui_uid" "$@"
}
textedit_domain=com.apple.TextEdit
textedit_prefs="$HOME/Library/Containers/com.apple.TextEdit/Data/Library/Preferences"
if [ -d "$textedit_prefs" ]; then
    textedit_domain="$textedit_prefs/com.apple.TextEdit"
fi
textedit_defaults() {
    action=$1
    shift
    aqua /usr/bin/defaults "$action" "$textedit_domain" "$@"
}

aqua /usr/bin/osascript -l JavaScript >/dev/null <<'JXA'
ObjC.import('AppKit');
function textEditApps() {
    return $.NSRunningApplication.runningApplicationsWithBundleIdentifier('com.apple.TextEdit');
}
function waitForQuit(milliseconds) {
    const deadline = Date.now() + milliseconds;
    while (textEditApps().count > 0) {
        if (Date.now() >= deadline) return false;
        $.NSThread.sleepForTimeInterval(0.25);
    }
    return true;
}
const apps = textEditApps();
for (let i = 0; i < apps.count; i++) {
    apps.objectAtIndex(i).terminate;
}
if (!waitForQuit(3000)) {
    const remaining = textEditApps();
    for (let i = 0; i < remaining.count; i++) {
        remaining.objectAtIndex(i).forceTerminate;
    }
    if (!waitForQuit(5000)) {
        throw new Error('TextEdit is still running after AppKit forceTerminate. Close it and rerun the demo.');
    }
}
JXA
rm -f "$HOME/Desktop/fish.html"

relay_pid=
demo_pid=
chrome_pid=
restore_rich_text=0
restore_save_directory=0
cleanup() {
    status=$?
    trap - 0
    trap '' HUP INT TERM
    if [ -n "$demo_pid" ]; then
        kill -TERM "$demo_pid" 2>/dev/null || :
        wait "$demo_pid" 2>/dev/null || :
    fi
    if [ -n "$chrome_pid" ]; then
        kill -TERM "$chrome_pid" 2>/dev/null || :
        wait "$chrome_pid" 2>/dev/null || :
    fi
    if [ -n "$relay_pid" ]; then
        kill -TERM "$relay_pid" 2>/dev/null || :
        wait "$relay_pid" 2>/dev/null || :
    fi
    if [ "$restore_rich_text" = 1 ]; then
        if [ "$prior_rich_text" = unset ]; then
            textedit_defaults delete RichText || status=1
        else
            textedit_defaults write RichText -bool "$prior_rich_text" || status=1
        fi
    fi
    if [ "$restore_save_directory" = 1 ]; then
        if [ "$save_directory_was_set" = 1 ]; then
            textedit_defaults write NSNavLastRootDirectory -string "$prior_save_directory" || status=1
        else
            textedit_defaults delete NSNavLastRootDirectory || status=1
        fi
    fi
    printf '%s\n' "$out"
    exit "$status"
}
trap cleanup 0
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM

# Start TextEdit in plain-text mode so the model can save real HTML.
if prior_rich_text=$(textedit_defaults read RichText 2>/dev/null); then
    case $prior_rich_text in
        0) prior_rich_text=false ;;
        1) prior_rich_text=true ;;
        *) echo "Could not read TextEdit's RichText setting as a boolean." >&2; exit 1 ;;
    esac
else
    prior_rich_text=unset
fi
restore_rich_text=1
textedit_defaults write RichText -bool false

# AppKit may choose a more recent location or iCloud instead of this default.
save_directory_was_set=0
if prior_save_directory=$(textedit_defaults read NSNavLastRootDirectory 2>/dev/null); then
    save_directory_was_set=1
fi
if [ "$save_directory_was_set" = 0 ] ||
    [ "$(textedit_defaults read-type NSNavLastRootDirectory)" = 'Type is string' ]; then
    if textedit_defaults write NSNavLastRootDirectory -string "$HOME/Desktop"; then
        restore_save_directory=1
    fi
fi

if [ -n "$port" ]; then
    UIH_MODEL_TOKEN_FILE="${UIH_MODEL_TOKEN_FILE:-}" \
        "$root/ui-harness" relay --listen "127.0.0.1:$port" --events "$out/relay-events.jsonl" >"$out/relay.log" 2>&1 &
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
fi

mkdir "$out/chrome-profile"
# Chrome selects a free port and records it in its private profile.
set -- "$chrome" "--user-data-dir=$out/chrome-profile" --no-first-run \
    --remote-debugging-address=127.0.0.1 --remote-debugging-port=0
"$@" about:blank >"$out/chrome.log" 2>&1 &
chrome_pid=$!
if [ "${UIH_NO_PRIVACY_MASK:-0}" != 1 ]; then
    aqua /usr/bin/osascript -l JavaScript - "$chrome_pid" >/dev/null <<'JXA'
ObjC.import('AppKit');
function run(argv) {
    const chromePID = Number(argv[0]);
    const apps = $.NSWorkspace.sharedWorkspace.runningApplications;
    for (let i = 0; i < apps.count; i++) {
        const app = apps.objectAtIndex(i);
        if (app.activationPolicy === 0 && app.processIdentifier !== chromePID &&
            ObjC.unwrap(app.bundleIdentifier) !== 'com.apple.finder') {
            app.hide;
        }
    }
}
JXA
fi
attempts=0
until [ -s "$out/chrome-profile/DevToolsActivePort" ]; do
    attempts=$((attempts + 1))
    if [ "$attempts" -ge 60 ] || ! kill -0 "$chrome_pid" 2>/dev/null; then
        printf 'Dedicated Chrome failed to start. See %s/chrome.log\n' "$out" >&2
        exit 1
    fi
    sleep 0.25
done
read -r chrome_port < "$out/chrome-profile/DevToolsActivePort"
UIH_LIVE_BROWSER=$(python3 -c 'import json, sys; print(json.dumps(sys.argv[1:]))' "$@")
UIH_LIVE_BROWSER_PID=$chrome_pid
export UIH_LIVE_BROWSER UIH_LIVE_BROWSER_PID

python3 "$root/tools/live-demo.py" run "$out" "$limit" "$chrome_port" "$root/ui-harness" live \
    --speak "Make a simple one-page fish-themed website in TextEdit, save it as fish.html on the Desktop and open it in Chrome." \
    --speak-at 12 "Make the background ocean blue and add three fish with names." \
    --timeline "$out/timeline.jsonl" --frame-stream &
demo_pid=$!
status=0
wait "$demo_pid" || status=$?
demo_pid=
exit "$status"
