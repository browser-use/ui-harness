"""Record the shared frames with FFmpeg and check the fish demo."""

import colorsys
import errno
from html.parser import HTMLParser
import json
import os
from pathlib import Path
import re
import signal
import stat
import subprocess
import sys
import time
from urllib.request import build_opener, ProxyHandler

BACKGROUND = re.compile(r"(?:^|[;{])\s*background(?:-color)?\s*:\s*([^;}]+)", re.I)
BLUE_NAMES = {
    "aqua", "aquamarine", "blue", "cadetblue", "cornflowerblue", "cyan", "darkblue",
    "darkcyan", "darkslateblue", "darkturquoise", "deepskyblue", "dodgerblue",
    "lightblue", "lightcyan", "lightskyblue", "lightsteelblue", "mediumblue",
    "mediumturquoise", "midnightblue", "navy", "paleturquoise", "powderblue",
    "royalblue", "skyblue", "steelblue", "teal", "turquoise",
}
NAME_TAGS = {"li", "h1", "h2", "h3", "h4", "h5", "h6"}
HTML_TAGS = NAME_TAGS | {"html", "head", "body", "main", "title", "style", "div", "section", "p", "ul", "ol", "article"}


def fish_path():
    return Path.home() / "Desktop" / "fish.html"


def log_missing_fish(out):
    target = fish_path()
    try:
        target.stat()
    except FileNotFoundError:
        status = f"{target} is missing (ENOENT)."
    except PermissionError as exc:
        status = f"Could not determine whether {target} exists: {ssh_error(exc)}"
    else:
        return
    with (out / "desktop-fish.log").open("x", encoding="utf-8") as log:
        print(f"SSH context: {status}", file=log)
        try:
            entries = sorted(path for path in target.parent.iterdir() if path.name.startswith("fish"))
        except OSError as exc:
            print(f"Could not list Desktop: {ssh_error(exc)}", file=log)
            return
        if not entries:
            print("No fish* entries on the Desktop.", file=log)
        for path in entries:
            try:
                info = path.lstat()
                print(f"{path.name!r} ({info.st_size} bytes)", file=log)
                if path.name.startswith("fish.") and stat.S_ISREG(info.st_mode):
                    with path.open("rb") as saved:
                        print(f"  First 200 bytes: {saved.read(200)!r}", file=log)
            except OSError as exc:
                print(f"Could not inspect {path.name!r}: {ssh_error(exc)}", file=log)


def ssh_error(exc):
    if exc.errno == errno.EPERM:
        return f"EPERM (macOS TCC denied SSH-context access; file status unknown): {exc}"
    return str(exc)


def aqua_read(aqua, path, preview=False):
    read = ["/usr/bin/head", "-c", "300"] if preview else ["/bin/cat"]
    try:
        result = subprocess.run([*aqua, *read, str(path)], capture_output=True,
                                env=dict(os.environ, LC_ALL="C"), timeout=5)
    except (OSError, subprocess.SubprocessError) as exc:
        return None, False, f"read failed: {exc}"
    if result.returncode == 0:
        return result.stdout, False, f"read {len(result.stdout)} bytes"
    detail = result.stderr.decode(errors="replace").strip()
    if detail.endswith("Operation not permitted") or detail.endswith("Permission denied"):
        return None, False, f"Aqua-context access denied; file status unknown: {detail}"
    if detail.endswith("No such file or directory"):
        return None, True, f"missing (ENOENT): {detail}"
    return None, False, f"read failed (exit {result.returncode}): {detail}"


def verify_fish(out, aqua, launcher, log, record, events, recover):
    path = fish_path()
    contents, missing, status = aqua_read(aqua, path)
    print(f"Save read-back {path}: {status}", file=log, flush=True)
    model_attempted = any(event["event"] == "tool_call" and event.get("tool") == "save_file" for event in events)
    # A model save gets one retry. If the model left a sheet without calling
    # save_file, give the fallback its initial attempt and one retry.
    attempts = 0 if not recover else (1 if model_attempted else 2)
    for attempt in range(1, attempts + 1):
        if not missing:
            break
        record("save_fallback", attempt=attempt)
        print(f"Save fallback attempt {attempt} for {path}", file=log, flush=True)
        try:
            subprocess.run([*aqua, launcher, "live", "--save-file", path.name, "--save-folder", str(path.parent)],
                           stdout=log, stderr=log, check=True, timeout=40, start_new_session=True)
        except (OSError, subprocess.SubprocessError) as exc:
            print(f"Save fallback attempt {attempt} failed: {exc}", file=log, flush=True)
        contents, missing, status = aqua_read(aqua, path)
        print(f"Save read-back {path}: {status}", file=log, flush=True)
    if contents is None:
        message = f"Could not verify {path} after the live session: {status}"
        print(message, file=log, flush=True)
        print(message, file=sys.stderr)
        record("save_unverified", error=status)
        return False
    (out / "fish-readback.html").write_bytes(contents)
    record("save_verified", bytes=len(contents))
    return True


def log_aqua_fish(out, aqua):
    home = Path.home()
    paths = (
        "Desktop/fish.html", "Documents/fish.html", "Desktop/Untitled copy",
        "Desktop/Untitled copy.txt", "Desktop/fish.html.txt", "Desktop/fish.rtf",
    )
    with (out / "aqua-fish.log").open("x", encoding="utf-8") as log:
        for path in paths:
            full_path = home / path
            contents, _, status = aqua_read(aqua, full_path, preview=True)
            if contents is not None:
                status = f"exists, first {len(contents)} bytes: {contents!r}"
            print(f"{full_path}: {status}", file=log)


def record_finder_reveals(aqua, launcher, recorder_input, log):
    failed = False
    for folder in ("Desktop", "Documents"):
        try:
            subprocess.run([*aqua, "/usr/bin/open", str(Path.home() / folder)],
                           stdout=log, stderr=log, check=True, timeout=5)
            time.sleep(2)
            subprocess.run([launcher, "live", "--capture-frame"], stdout=recorder_input,
                           stderr=log, check=True, timeout=45)
        except (OSError, subprocess.SubprocessError) as exc:
            print(f"Could not record Finder reveal for {folder}: {exc}", file=log, flush=True)
            failed = True
    return failed


def chrome_url(port, timeout=3):
    try:
        opener = build_opener(ProxyHandler({}))
        with opener.open(f"http://127.0.0.1:{port}/json", timeout=timeout) as response:
            targets = json.load(response)
        if not isinstance(targets, list):
            raise ValueError("expected a list of CDP targets")
    except (OSError, ValueError) as exc:
        return "", f"Could not query dedicated Chrome on port {port}: {exc}"
    # Chrome lists targets in most recently active order.
    for target in targets:
        if isinstance(target, dict) and target.get("type") == "page" and isinstance(target.get("url"), str):
            return target["url"], ""
    return "", "Dedicated Chrome returned no page tab"


def fish_url(url):
    return url.endswith("/fish.html")


def epoch_ms():
    return time.time_ns() // 1_000_000


def stop_process(process, sig=signal.SIGTERM, grace=3):
    if process.poll() is not None:
        return
    try:
        os.killpg(process.pid, sig)
        process.wait(timeout=grace)
    except ProcessLookupError:
        process.wait()
    except subprocess.TimeoutExpired:
        try:
            os.killpg(process.pid, signal.SIGKILL)
        except ProcessLookupError:
            pass
        process.wait()


def interrupted(_signum, _frame):
    raise InterruptedError("Live demo interrupted")


def run(out, limit, chrome_port, gui_uid, command):
    screen = out / "screen.mov"
    recorder = [
        "ffmpeg", "-nostdin", "-loglevel", "warning", "-n", "-f", "image2pipe",
        "-framerate", "1", "-c:v", "mjpeg", "-i", "pipe:0", "-c:v", "copy", str(screen),
    ]
    # An asynchronous POSIX shell command may inherit SIGINT ignored.
    signal.signal(signal.SIGINT, interrupted)
    signal.signal(signal.SIGTERM, interrupted)
    with (out / "recording.log").open("w") as log, (out / "observations.jsonl").open("w", buffering=1) as observations:
        def record(event, **fields):
            print(json.dumps({"event": event, "unix_ms": epoch_ms(), **fields}), file=observations)

        recording = subprocess.Popen(recorder, stdin=subprocess.PIPE, stdout=log, stderr=log, start_new_session=True)
        live = None
        result = None
        reveal_failed = False
        save_verified = False
        aqua = ["/bin/launchctl", "asuser", gui_uid]
        try:
            start = time.monotonic()
            record("live_start")
            live = subprocess.Popen(command, stdout=recording.stdin, start_new_session=True)
            deadline = start + limit
            previous_save = None
            reported_denial = False
            opened = False
            while True:
                try:
                    info = fish_path().stat()
                except FileNotFoundError:
                    previous_save = None
                except PermissionError as exc:
                    previous_save = None
                    if not reported_denial:
                        record("fish_stat_denied", error=ssh_error(exc))
                        reported_denial = True
                else:
                    signature = (info.st_ino, info.st_mtime_ns, info.st_size)
                    if signature != previous_save:
                        record("fish_saved", saved_unix_ms=info.st_mtime_ns // 1_000_000)
                        previous_save = signature
                result = live.poll()
                remaining = deadline - time.monotonic()
                if not opened and remaining > 0:
                    url, _ = chrome_url(chrome_port, timeout=min(0.5, remaining))
                    if fish_url(url):
                        record("fish_opened")
                        opened = True
                if result is not None:
                    break
                remaining = deadline - time.monotonic()
                if remaining <= 0:
                    stop_process(live)
                    print(f"Live session exceeded {limit} seconds.", file=sys.stderr)
                    result = 124
                    break
                time.sleep(min(0.25, remaining))
        finally:
            if live is not None:
                record("live_end", elapsed_ms=round((time.monotonic() - start) * 1000))
                stop_process(live)
            try:
                if result is not None:
                    # A stopped session can return zero without a done event.
                    events = read_events(out / "timeline.jsonl")
                    ended = result != 0 or any(event["event"] == "done" for event in events)
                    save_verified = verify_fish(out, aqua, command[0], log, record, events, ended)
                    reveal_failed = record_finder_reveals(aqua, command[0], recording.stdin, log)
            finally:
                recording.stdin.close()
                try:
                    recording.wait(timeout=10)
                except subprocess.TimeoutExpired:
                    stop_process(recording)
            try:
                log_aqua_fish(out, aqua)
            except OSError as exc:
                print(f"Could not log Aqua save diagnostics: {exc}", file=sys.stderr)
            try:
                log_missing_fish(out)
            except OSError as exc:
                print(f"Could not log Desktop save diagnostics: {exc}", file=sys.stderr)
        # The launcher shuts down this Chrome instance after we return.
        url, error = chrome_url(chrome_port)
        (out / "chrome-tab.json").write_text(json.dumps({"url": url, "error": error}) + "\n", encoding="utf-8")
        if result == 0 and (recording.returncode != 0 or not screen.is_file() or not screen.stat().st_size):
            raise RuntimeError("Screen recorder produced no video. See recording.log.")
        if result == 0 and reveal_failed:
            raise RuntimeError("Screen recording is missing a Finder reveal. See recording.log.")
        return (result or int(not save_verified)) if result >= 0 else 128 - result


class FishHTML(HTMLParser):
    def __init__(self):
        super().__init__()
        self.has_html = False
        self.styles = []
        self.in_style = False
        self.in_script = False
        self.name_tag = None
        self.name_text = []
        self.names = set()

    def handle_starttag(self, tag, attrs):
        self.has_html |= tag in HTML_TAGS
        if tag in NAME_TAGS:
            self.finish_name()
            self.name_tag = tag
        self.in_style |= tag == "style"
        self.in_script |= tag == "script"
        for key, value in attrs:
            if key == "style" and value:
                self.styles.append(value)
            elif key == "bgcolor" and value:
                self.styles.append("background-color:" + value)

    def handle_endtag(self, tag):
        if tag == self.name_tag:
            self.finish_name()
        if tag == "style":
            self.in_style = False
        if tag == "script":
            self.in_script = False

    def handle_data(self, data):
        if self.in_style:
            self.styles.append(data)
        elif self.name_tag and not self.in_script:
            self.name_text.append(data)

    def finish_name(self):
        name = " ".join("".join(self.name_text).split()).casefold()
        if any(char.isalpha() for char in name):
            self.names.add(name)
        self.name_text.clear()
        self.name_tag = None


def blue_rgb(rgb):
    hue, lightness, saturation = colorsys.rgb_to_hls(*rgb)
    return 172 <= hue * 360 <= 260 and 0.03 < lightness < 0.97 and saturation >= 0.2


def blue_background(styles):
    css = re.sub(r"/\*.*?\*/", "", ";".join(styles), flags=re.S)
    for value in BACKGROUND.findall(css):
        value = re.sub(r"url\([^)]*\)", "", value, flags=re.I)
        if BLUE_NAMES.intersection(re.findall(r"(?<![#\w-])[a-z]+(?![\w-])", value.lower())):
            return True
        for color in re.findall(r"#([\da-f]{8}|[\da-f]{6}|[\da-f]{4}|[\da-f]{3})(?![\w-])", value, re.I):
            if len(color) in (3, 4):
                color = "".join(char * 2 for char in color)
            if blue_rgb([int(color[i:i+2], 16) / 255 for i in (0, 2, 4)]):
                return True
        for channels in re.findall(r"rgba?\(\s*([\d.% ,]+)", value, re.I):
            parts = re.split(r"[,\s]+", channels.strip())[:3]
            try:
                rgb = [float(p.removesuffix("%")) / (100 if p.endswith("%") else 255) for p in parts]
            except ValueError:
                continue
            if len(rgb) == 3 and blue_rgb(rgb):
                return True
        for hue, saturation, lightness in re.findall(
            r"hsla?\(\s*(-?[\d.]+)(?:deg)?[,\s]+([\d.]+)%[,\s]+([\d.]+)%", value, re.I,
        ):
            try:
                if 172 <= float(hue) % 360 <= 260 and 3 < float(lightness) < 97 and float(saturation) >= 20:
                    return True
            except ValueError:
                continue
    return False


def read_events(path):
    try:
        lines = path.read_text(encoding="utf-8", errors="replace").splitlines()
    except OSError:
        return []
    events = []
    for line in lines:
        try:
            event = json.loads(line)
        except ValueError:
            continue
        if isinstance(event, dict) and "event" in event:
            events.append(event)
    return events


def timings(out):
    timeline = read_events(out / "timeline.jsonl")
    observations = read_events(out / "observations.jsonl")
    requests = [event for event in timeline if event["event"] == "request_end"]
    first = requests[0] if requests else {}
    followup = requests[1].get("unix_ms") if len(requests) > 1 else None
    action = next((event for event in timeline if event["event"] == "first_tool_call"), {})
    opened = next((event.get("unix_ms") for event in observations if event["event"] == "fish_opened"), None)
    saved = next((event["saved_unix_ms"] for event in observations
                  if event["event"] == "fish_saved" and followup is not None and event.get("saved_unix_ms", 0) >= followup), None)
    last = next((event for event in observations if event["event"] == "live_end"), {})

    def delta(end, start):
        return end - start if end is not None and start is not None else None

    return {
        "request_end_to_first_action_ms": delta(action.get("at_ms"), first.get("at_ms")),
        "request_end_to_chrome_open_ms": delta(opened, first.get("unix_ms")),
        "request_end_to_change_visible_ms": delta(saved, first.get("unix_ms")),
        "followup_end_to_change_visible_ms": delta(saved, followup),
        "total_ms": last.get("elapsed_ms", timeline[-1].get("at_ms") if timeline else None),
    }


def check(out):
    reasons = []
    try:
        try:
            html = (out / "fish-readback.html").read_text(encoding="utf-8-sig")
        except FileNotFoundError:
            html = fish_path().read_text(encoding="utf-8-sig")
    except PermissionError as exc:
        reasons.append(f"SSH context could not read Desktop/fish.html: {ssh_error(exc)}")
    except (OSError, UnicodeError):
        reasons.append("Desktop/fish.html is missing or unreadable as UTF-8")
    else:
        page = FishHTML()
        try:
            page.feed(html)
            page.close()
            page.finish_name()
        except AssertionError:  # HTMLParser can raise on malformed declarations.
            page.has_html = False
        if not html.lstrip().startswith("<") or not page.has_html:
            reasons.append("Desktop/fish.html is not plain-text HTML")
        else:
            if not blue_background(page.styles):
                reasons.append("No blue-ish background color found in the HTML")
            if len(page.names) < 3:
                reasons.append("Fewer than three distinct names in list items or headings")
    try:
        tab = json.loads((out / "chrome-tab.json").read_text(encoding="utf-8"))
        url, error = tab["url"], tab["error"]
        if not isinstance(url, str) or not isinstance(error, str):
            raise ValueError("invalid URL or error in Chrome tab snapshot")
    except (OSError, ValueError, KeyError, TypeError):
        url, error = "", "Dedicated Chrome tab snapshot is missing or invalid"
    if not fish_url(url):
        reasons.append(error or "Dedicated Chrome's tab URL does not end with fish.html")

    metrics = timings(out)
    report = {"pass": not reasons, "reasons": reasons, "chrome_url": url, "timings": metrics}
    (out / "check.json").write_text(json.dumps(report, indent=2) + "\n", encoding="utf-8")
    print("FAIL: " + "; ".join(reasons) if reasons else "PASS")
    for metric, value in metrics.items():
        print(f"{metric} = {value if value is not None else 'unavailable'}")
    return int(bool(reasons))


if __name__ == "__main__":
    try:
        mode, directory, *args = sys.argv[1:]
        if mode == "run":
            sys.exit(run(Path(directory), int(args[0]), int(args[1]), args[2], args[3:]))
        if mode == "check":
            sys.exit(check(Path(directory)))
        raise ValueError(f"Unknown mode: {mode}")
    except (OSError, RuntimeError, ValueError) as exc:
        sys.exit(str(exc))
