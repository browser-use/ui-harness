#!/bin/sh
set -eu

usage() {
    printf 'Usage: [NO_PRIVACY_MASK=1] %s [--timeout seconds] [--text "<task>"] [--speak "<spoken task>"] <output-directory>\n       [NO_PRIVACY_MASK=1] PRIVACY_CHECK=1 %s\n\nWith --text, runs a generic computer-use task (no TextEdit/Desktop setup); without it, runs the built-in fish-website demo.\n' "$0" "$0"
}

root=$(CDPATH='' cd -- "$(dirname "$0")/.." && pwd)
if [ "${NO_PRIVACY_MASK:-0}" = 1 ]; then
    export UIH_NO_PRIVACY_MASK=1
fi
if [ "${PRIVACY_CHECK:-0}" = 1 ]; then
    exec "$root/ui-harness" live --privacy-check
fi

limit=300
task_text=
speak_text=
while [ "$#" -gt 0 ]; do
    case ${1:-} in
        -h|--help) usage; exit 0 ;;
        --timeout)
            [ "$#" -ge 2 ] || { usage >&2; exit 2; }
            limit=$2; shift 2 ;;
        --text)
            [ "$#" -ge 2 ] || { usage >&2; exit 2; }
            task_text=$2; shift 2 ;;
        --speak)
            [ "$#" -ge 2 ] || { usage >&2; exit 2; }
            speak_text=$2; shift 2 ;;
        --) shift; break ;;
        -*) usage >&2; exit 2 ;;
        *) break ;;
    esac
done
case $limit in
    ''|*[!0-9]*) usage >&2; exit 2 ;;
esac
if [ "$#" -ne 1 ] || ! [ "$limit" -gt 0 ] 2>/dev/null; then
    usage >&2
    exit 2
fi
[ "$(uname -s)" = Darwin ] || { echo "The live demo requires macOS." >&2; exit 1; }
command -v ffmpeg >/dev/null 2>&1 || { echo "Install FFmpeg to record the live frames." >&2; exit 1; }
: "${BH_COMPUTER_USE_COMMAND:?Set BH_COMPUTER_USE_COMMAND to the rebuilt UI Harness Mac Tools.app}"
chrome='/Applications/Google Chrome.app/Contents/MacOS/Google Chrome'
[ -x "$chrome" ] || { echo "Install Google Chrome in /Applications." >&2; exit 1; }

case $1 in
    /*) out=$1 ;;
    *) out=./$1 ;;
esac
umask 077
mkdir -p "$out"
out=$(CDPATH='' cd -- "$out" && pwd)
for name in timeline.jsonl relay-events.jsonl observations.jsonl screen.mov relay.log recording.log check.json chrome.log chrome-profile chrome-tab.json desktop-fish.log aqua-fish.log fish-readback.html; do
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

"$root/desktop/macos/sign-live-demo.sh" "$BH_COMPUTER_USE_COMMAND"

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
textedit_defaults() {
    defaults_action=$1
    shift
    LC_ALL=C aqua /usr/bin/defaults "$defaults_action" "$textedit_domain" "$@"
}

quit_textedit() {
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
}

set_textedit_pref() {
    key=$1
    case $2 in
        -bool) expected=0; expected_type='Type is boolean' ;;
        -string) expected=$3; expected_type='Type is string' ;;
    esac
    if prior=$(textedit_defaults read "$key" 2>&1); then
        case $(textedit_defaults read-type "$key") in
            'Type is boolean')
                prior_type=-bool
                case $prior in
                    0) prior=false ;;
                    1) prior=true ;;
                    *) printf 'Could not read TextEdit preference %s as a boolean.\n' "$key" >&2; return 1 ;;
                esac ;;
            'Type is integer') prior_type=-int ;;
            'Type is string') prior_type=-string ;;
            *) printf 'Could not back up the type of TextEdit preference %s.\n' "$key" >&2; return 1 ;;
        esac
    else
        case $prior in
            *'does not exist'*) prior_type='unset'; prior= ;;
            *) printf 'Could not read TextEdit preference %s\n%s\n' "$key" "$prior" >&2; return 1 ;;
        esac
    fi
    printf '%s\n%s' "$prior_type" "$prior" >"$prefs_backup/$key"
    if ! textedit_defaults write "$key" "$2" "$3" ||
        ! actual=$(textedit_defaults read "$key") || [ "$actual" != "$expected" ] ||
        ! actual_type=$(textedit_defaults read-type "$key") || [ "$actual_type" != "$expected_type" ]; then
        printf 'Could not set and verify TextEdit preference %s in %s (expected %s).\n' \
            "$key" "$textedit_domain" "$3" >&2
        return 1
    fi
}

# shellcheck disable=SC2317
restore_textedit_pref() {
    saved=$1
    key=${saved##*/}
    {
        IFS= read -r prior_type || return 1
        prior=$(cat) || return 1
    } <"$saved"
    if [ "$prior_type" = unset ]; then
        if actual=$(textedit_defaults read "$key" 2>&1); then
            textedit_defaults delete "$key"
        else
            case $actual in
                *'does not exist'*) return 0 ;;
                *) printf '%s\n' "$actual" >&2; return 1 ;;
            esac
        fi
    else
        textedit_defaults write "$key" "$prior_type" "$prior"
    fi
}

relay_pid=
demo_pid=
chrome_pid=
textedit_started=0
prefs_backup=
# shellcheck disable=SC2317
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
    if [ "$textedit_started" = 1 ]; then
        quit_textedit || status=1
    fi
    if [ -n "$prefs_backup" ]; then
        for saved in "$prefs_backup"/*; do
            [ -f "$saved" ] || continue
            if ! restore_textedit_pref "$saved"; then
                printf 'Could not restore TextEdit preference %s.\n' "${saved##*/}" >&2
                status=1
            fi
        done
        rm -rf "$prefs_backup"
    fi
    printf '%s\n' "$out"
    exit "$status"
}
trap cleanup 0
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM

# TextEdit/Desktop setup is only for the built-in fish demo. A generic --text
# task (e.g. research -> Apple Note) drives its own apps, so skip it.
if [ -z "$task_text" ] && [ -z "$speak_text" ]; then
    quit_textedit
    prefs_backup=$(mktemp -d)
    set_textedit_pref RichText -bool false
    set_textedit_pref RichTextWithGraphics -bool false
    set_textedit_pref AddExtensionToNewPlainTextFiles -bool false
    set_textedit_pref NSNavLastRootDirectory -string "$HOME/Desktop"
    set_textedit_pref NSNavLastCurrentDirectoryForOpen -string "$HOME/Desktop"
    if ! restart_error=$(LC_ALL=C aqua /usr/bin/killall cfprefsd 2>&1); then
        case $restart_error in
            *'No matching processes'*) ;;
            *) printf 'Could not restart cfprefsd in Aqua: %s\n' "$restart_error" >&2; exit 1 ;;
        esac
    fi
    if ! rich_text=$(textedit_defaults read RichText) || [ "$rich_text" != 0 ]; then
        printf 'TextEdit setup failed: expected RichText=0 in Aqua after restarting cfprefsd.\n' >&2
        exit 1
    fi
    aqua /bin/rm -f "$HOME/Desktop/fish.html"
fi

if [ -n "$port" ]; then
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
set -- "$chrome" "--user-data-dir=$out/chrome-profile" --no-first-run --disable-notifications \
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

if [ -z "$task_text" ] && [ -z "$speak_text" ]; then
    textedit_started=1
    aqua /usr/bin/open -F -b com.apple.TextEdit
    python3 "$root/tools/live-demo.py" run "$out" "$limit" "$chrome_port" "$gui_uid" "$root/ui-harness" live \
        --speak "Make a simple one-page fish-themed website in TextEdit, save it as fish.html on the Desktop and open it in Chrome." \
        --speak-at 12 "Make the background ocean blue and add three fish with names." \
        --timeline "$out/timeline.jsonl" --frame-stream &
else
    if [ -n "$speak_text" ]; then set -- --speak "$speak_text"; else set -- --text "$task_text"; fi
    python3 "$root/tools/live-demo.py" run "$out" "$limit" "$chrome_port" "$gui_uid" "$root/ui-harness" live \
        "$@" \
        --timeline "$out/timeline.jsonl" --frame-stream &
fi
demo_pid=$!
status=0
wait "$demo_pid" || status=$?
demo_pid=
exit "$status"
