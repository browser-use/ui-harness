# Live desktop sessions

Set `UIH_RELAY_TOKEN` to a shared secret and start the relay. It listens on port 8000 by default.

```sh
ui-harness relay
```

The relay serves `GET /healthz` and accepts one authenticated WebSocket at `/v1/live`. It uses `gemini-3.8-live` by default. Set `UIH_MODEL` to override the model selected by `--model` or the default. For extended thinking, set `UIH_MODEL=gemini-3.8-live-extended-thinking` and `UIH_THINKING_LEVEL=LOW` (or `MEDIUM` or `HIGH`). Leave `UIH_THINKING_LEVEL` unset with other models. Use `--model gemini-4-live --scheduling WHEN_IDLE` to try Gemini 4 with non-blocking tool results. Set `UIH_MODEL_BASE` to override the default integration at `wss://gemini-voice.int.exe.xyz`. The integration handles model credentials.

To run the relay directly on the Mac with a Gemini Live ephemeral token, mint the token on another machine via `POST /v1beta/auth_tokens` without locking the setup. Store the returned token on the Mac in a regular file with mode `0600`, with one token per file. Export `UIH_MODEL_TOKEN_FILE` with the file path. The relay sends the token as the `access_token` query parameter on the constrained Gemini Live WebSocket and sends its usual setup message. If the token expires or runs out of uses, replace the file and restart the relay.

For direct authentication with a Gemini API key, store the key in a regular file with mode `0600` and export `UIH_MODEL_KEY_FILE` with its path. The relay sends the key in the `x-goog-api-key` handshake header. Set only one of `UIH_MODEL_TOKEN_FILE` and `UIH_MODEL_KEY_FILE`. Both direct modes use `wss://generativelanguage.googleapis.com`. If you set `UIH_MODEL_BASE` explicitly in direct mode, use that URL.

## GPT-6.1 Terra relay

Start the relay with `UIH_MODEL=gpt-6.1-terra` or `--model gpt-6.1-terra`. With `UIH_MODEL_BASE` and the model credential files unset, the relay uses the keyless integration at `https://openai-voice.int.exe.xyz`. Start the relay on the exe.dev VM when the Mac cannot reach the integration. For direct authentication, `UIH_MODEL_KEY_FILE` can point to an OpenAI API key in a regular file with mode `0600`. That option uses `https://api.openai.com`.

Terra uses the Responses API with low reasoning effort by default. Change it with `--reasoning-effort`. The relay sends the latest desktop image with each user turn and tool continuation. It queues follow-up requests until the current turn finishes. Use `--text` or scripted `--speak` and `--speak-at` requests. The latter send their source text as a transcript. Model replies appear on stderr. Use Gemini Live for microphone input and spoken model replies.

## Relay on a remote VM

On the exe.dev VM, store the shared relay token in a private file at `~/.uih-relay-token` and listen on a port in the range 3000–9999. Leave `UIH_MODEL_TOKEN_FILE` and `UIH_MODEL_KEY_FILE` unset so the integration supplies the model credentials.

```sh
export UIH_RELAY_TOKEN="$(cat ~/.uih-relay-token)"
UIH_MODEL=gpt-6.1-terra ui-harness relay --listen :8000
```

On the Mac, store the same relay token in `~/.uih-relay-token` and the exe.dev proxy token in `~/.uih-proxy-token`. Use regular files with mode `0600` and one token per file. Replace `<vm>` with the VM name and use the port from the relay command.

```sh
export UIH_RELAY_URL='wss://<vm>.exe.xyz:8000/v1/live'
export UIH_RELAY_TOKEN="$(cat ~/.uih-relay-token)"
export UIH_PROXY_TOKEN_FILE="$HOME/.uih-proxy-token"
```

Live mode sends the proxy credential in `X-Exedev-Authorization`, which the exe.dev HTTPS proxy strips before forwarding. The relay authenticates the session using `Authorization`.

## Run live mode on the Mac

Set `BH_COMPUTER_USE_COMMAND` to the absolute path of the installed Mac Tools app that has Accessibility and Screen Recording access in the logged-in desktop session. Set `UIH_RELAY_TOKEN` to the relay's shared secret and `UIH_RELAY_URL` to its HTTP(S) or WebSocket URL. For a relay running locally, use `http://127.0.0.1:8000`.

Live mode supports the main-branch app and reads display size and the frontmost app from AppKit when the helper lacks those capabilities. It prints one notice to stderr when the live controls, microphone input, voice playback, and highlights are unavailable. Use `--text`, `--speak`, or `--speak-at` with that app.

For direct desktop clicks, live controls, microphone input, voice playback, and highlights, build and sign the current Mac Tools app with `desktop/macos/build.sh` and set `BH_COMPUTER_USE_COMMAND` to the resulting app. Also grant it Input Monitoring and, for microphone input, Microphone access. If macOS prompts for a new permission, grant it and restart live mode. To reuse an installed app's macOS privacy grants, build with its bundle ID and designated requirement. For example, on the Mini use the actual path to its installed app.

```sh
MAC_TOOLS_BUNDLE_ID=local.codex.mac-tools \
MAC_TOOLS_REQUIREMENTS_FROM="/Applications/Mac Tools.app" \
  desktop/macos/build.sh
```

Live can use older helpers that take a target PID for each click. Those helpers still apply their own Accessibility hit test and can refuse a system panel or a point outside the desktop. The signature must satisfy the installed app's requirement. The build uses `CODE_SIGN_IDENTITY` when set and otherwise uses the existing local signing keychain or ad hoc signing. The default bundle ID is `local.ui-harness.mac-tools`.

```sh
ui-harness live --timeline fish.jsonl \
  --speak "Make a simple one-page fish-themed website in TextEdit, save it as fish.html on the Desktop and open it in Chrome." \
  --speak-at 15 "Make the background ocean blue and add three fish with names."
```

Use `--text "…"` for typed input. Repeat `--speak-at` to inject more synthesized utterances at offsets from the session start. Overlapping utterances stream in order. The main display is streamed as JPEG at up to one frame per second. Use `--fps` for a lower rate. Before sharing, live checks on-screen window owners and tries once to hide unapproved apps with normal windows. It polls for up to two seconds after the hide attempt, then refuses to share if those windows remain visible. Finder, Dock, Window Server, Control Center, Notification Center, Do Not Disturb, SystemUIServer, Spotlight, TextEdit, and the configured Mac Tools helper and its panels can appear in the stream. Chrome is allowed only for the PID supplied in `UIH_LIVE_BROWSER_PID`. Live checks around each capture and masks overlays from unapproved apps. It logs and skips the computed mask if it would cover 90% or more of the display. An open Notification Center panel blocks sharing. Its menu-bar extra, Control Center, and the Focus indicator do not trigger that check. Visible windows from 1Password, Passwords, and Keychain Access block sharing at any layer. When windows block sharing, live lists their owner names. An empty or invalid window list also blocks sharing. The session ends on the model's `done` call, Ctrl-C, or SIGTERM. With updated Mac Tools, two presses of Escape within one second or the floating panel's Stop button also end the session. The panel stays above other windows at the top centre without taking keyboard focus. It shows Listening, Acting, Paused, and Done. Moving or clicking the mouse pauses new actions until 1.5 seconds after the last physical pointer event. Mac Tools tags its own events so they leave the idle timer alone.

```sh
ui-harness live --mic --voice
```

`--mic` streams speech from the default microphone as 16 kHz mono PCM16. You can start with the microphone alone or also send an initial text request. Scheduled `--speak-at` utterances share the input stream with the microphone and wait for an ongoing microphone utterance to finish. Microphone audio captured during a synthesized utterance is skipped. `--voice` plays 24 kHz mono model audio through the default output. With both flags enabled, speaking interrupts playback and macOS voice processing reduces speaker echo.

With current Mac Tools, the model can open a Save panel with Command-S and call `save_file(name, folder)`. Mac Tools sets the destination through Go to Folder, sets the filename through Accessibility, presses **Save**, and accepts a confirmation that explicitly keeps the requested extension. A local operator can use the same action with `ui-harness live --save-file fish.html --save-folder ~/Desktop`.

The model can call `draw_highlight(x, y, w, h, label)` with pixel coordinates from the latest frame. The box is click-through and disappears after two seconds.

The timeline records request endings, the first model call, tool latencies, and the final summary. It goes to stdout unless `--timeline` specifies a file. Failed tool calls include the Mac Tools error and converted coordinates when available. Relay logs record the same failure details alongside timings, byte counts, and tool arguments. The relay writes private JSONL files in `~/relay-logs` by default. Use `ui-harness relay --events /path/to/relay-events.jsonl` to write to a specific new file.

Run `ui-harness live --privacy-check` in the logged-in macOS desktop session to run the privacy preflight by itself. It can hide apps as part of the check. It prints a JSON report to stdout with the initial window inventory, the final inventory if observed after hiding, and a verdict with its reason. The report includes owners, layers, bounds, allow-list decisions, hide targets, and mask candidates. The command exits with status 1 on `WOULD REFUSE`. It uses any configured Chrome PID from a browser already running and needs no relay or model credentials. It captures no frames and starts no browser.

Run `ui-harness live --preflight-only` to print the same preflight report and exit with status 0 for either verdict. The JSON includes `would_abort`, `would_mask`, and a `flagged` list of owners, layers, and bounds.

Set `UIH_NO_PRIVACY_MASK=1` or `NO_PRIVACY_MASK=1` to stream the main display unmasked. Startup and capture audits log flagged owners, layers, and bounds in report-only mode. The preflight verdict reports `would_abort: false` and `would_mask: false` with either variable set to 1.

## Fish demo on the Mac

Run from a checkout as the account that owns the logged-in desktop session, with Python 3, FFmpeg, and Google Chrome in `/Applications`. Build the demo helper with `desktop/macos/build.sh` and set `BH_COMPUTER_USE_COMMAND` to the absolute path of the rebuilt `UI Harness Mac Tools.app`. The demo signs this helper and prints its designated requirement. To sign from SSH without starting the demo, run `desktop/macos/sign-live-demo.sh "$BH_COMPUTER_USE_COMMAND"`. The script keeps the dedicated keychain and its password in `.uih-signing` beside the app. Preserve that directory across rebuilds so the certificate and designated requirement stay the same. Grant the signed helper Accessibility and Screen Recording on its first run.

The demo quits TextEdit at setup and cleanup. It asks the app to quit normally, then uses AppKit to force it to quit if it is still running after three seconds. This discards unsaved changes. Setup stops if TextEdit is still running five seconds after the force-quit attempt.

The demo uses `launchctl asuser` to write and verify `com.apple.TextEdit` preferences in the Aqua session. It disables `RichText`, `RichTextWithGraphics`, and `AddExtensionToNewPlainTextFiles`, and sets `NSNavLastRootDirectory` and `NSNavLastCurrentDirectoryForOpen` to `~/Desktop`. Setup stops if any write cannot be verified or if `RichText` fails to read back as `0` after restarting `cfprefsd`. The launcher then deletes the previous `~/Desktop/fish.html` and starts TextEdit fresh. On exit the demo restores the prior preference values or deletes keys it added.

```sh
tools/live-demo-terra.sh --timeout 300 ~/fish-demo
tools/live-check.sh ~/fish-demo
```

The Terra wrapper starts a keyless relay on `skydive.exe.xyz` and forwards its loopback port over SSH for the duration of the demo. If dispatch supplies a tunnel through Cyprus, set `UIH_RELAY_URL` and `UIH_RELAY_TOKEN` before running the wrapper.

Run `PRIVACY_CHECK=1 tools/live-demo.sh` to print the privacy report before any demo setup.

Run `NO_PRIVACY_MASK=1 tools/live-demo.sh ~/fish-demo` to skip hiding apps during setup and use unmasked frames for both the relay and the recording.

By default the demo starts a local relay with a fresh loopback token and records its events in `relay-events.jsonl` in the output directory. To use an existing relay, set `UIH_RELAY_URL` and `UIH_RELAY_TOKEN`, plus `UIH_PROXY_TOKEN_FILE` for a relay behind the exe.dev proxy. FFmpeg packs the same JPEGs sent to the relay into `screen.mov` at one frame per second. The movie plays at a fixed cadence and uses the Mac Tools capture, so FFmpeg and the terminal need no Screen Recording access. The output directory also contains `timeline.jsonl`, `observations.jsonl`, and diagnostics for the recorder and any local relay. The second request starts 12 seconds into the live session. The `--timeout` default is 300 seconds and limits the live command, including its startup.

The demo starts Chrome with a private profile in the output directory, a free loopback CDP port, and `--disable-notifications`. macOS system banners can still appear. Live mode exposes `open_in_browser` when `UIH_LIVE_BROWSER` contains the Chrome command as a JSON array of arguments, including the absolute executable path and the same `--user-data-dir` used at startup. Set `UIH_LIVE_BROWSER_PID` to the matching browser process PID when running live manually with dedicated Chrome. The demo sets both variables and saves the final page URL from Chrome's CDP `/json` endpoint to `chrome-tab.json` before stopping the Chrome PID it started.

After the live command ends, the demo reads back `~/Desktop/fish.html` with Aqua-context `cat` and writes a successful read to `fish-readback.html` for the checker. If the target is missing, it uses the same save action on a frontmost Save panel and checks the target again. It retries once after an attempt and logs any failure in `recording.log`. The demo then opens Desktop and Documents in Finder through Aqua and appends both views to `screen.mov` using Mac Tools. `aqua-fish.log` records the first 300 bytes of each readable save candidate and labels access denials separately from missing files. `desktop-fish.log` records the SSH-context Desktop check when the expected file is missing or its status is unknown.

The checker writes `check.json` and exits nonzero on failure. It looks for a blue background declaration and at least three distinct names in HTML list items or headings, then checks the saved URL from the dedicated Chrome instance. It reports milliseconds from the first request end to the first tool call, first observation of Chrome's `fish.html` tab, and the first `fish.html` save after the follow-up request ends. That save is the proxy for the change becoming visible. The report also includes the time from follow-up end to that save and the total live command duration. Metrics without a corresponding event are marked unavailable.

For a Linux smoke test, start the relay locally and run the following from the Go module with `UIH_RELAY_TOKEN` set. This sends the same text request and synthetic desktop to either model and measures the time to the first tool call. To test Gemini with synthesized speech, omit `UIH_SMOKE_TEXT` and install `espeak-ng` and `ffmpeg`.

```sh
UIH_SMOKE=1 UIH_SMOKE_TEXT=1 UIH_RELAY_URL=http://127.0.0.1:8000 \
  go test -race ./internal/live -run '^TestRelaySmoke$' -count=1 -v
```
