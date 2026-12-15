# Live desktop sessions

Set `UIH_RELAY_TOKEN` to a shared secret and start the relay. It listens on port 8000 by default.

```sh
ui-harness relay
```

The relay serves `GET /healthz` and accepts one authenticated WebSocket at `/v1/live`. It uses `gemini-3.1-flash-live-preview` by default. Use `--model gemini-4-live --scheduling WHEN_IDLE` to try Gemini 4 with non-blocking tool results. Set `UIH_MODEL_BASE` to override the default integration at `wss://gemini-voice.int.exe.xyz`. The integration handles model credentials.

To run the relay directly on the Mac with a Gemini Live ephemeral token, mint the token on another machine via `POST /v1beta/auth_tokens` without locking the setup. Store the returned token on the Mac in a regular file with mode `0600`, with one token per file. Export `UIH_MODEL_TOKEN_FILE` with the file path. The relay sends the token as the `access_token` query parameter on the constrained Gemini Live WebSocket and sends its usual setup message. If the token expires or runs out of uses, replace the file and restart the relay.

For direct authentication with a Gemini API key, store the key in a regular file with mode `0600` and export `UIH_MODEL_KEY_FILE` with its path. The relay sends the key in the `x-goog-api-key` handshake header. Set only one of `UIH_MODEL_TOKEN_FILE` and `UIH_MODEL_KEY_FILE`. Both direct modes use `wss://generativelanguage.googleapis.com`. If you set `UIH_MODEL_BASE` explicitly in direct mode, use that URL.

## GPT-6.1 Terra relay

Start the relay with `UIH_MODEL=gpt-6.1-terra` or `--model gpt-6.1-terra`. On the exe.dev VM, leave the model credential files and `UIH_MODEL_BASE` unset to use the integration at `https://openai-voice.int.exe.xyz`. For a direct connection from the Mac, set `UIH_MODEL_KEY_FILE` to a regular file with mode `0600` containing the OpenAI API key. The relay then uses `https://api.openai.com`.

Terra uses the Responses API with low reasoning effort by default. Change it with `--reasoning-effort`. The relay sends the latest desktop image with each user turn and tool continuation. It queues follow-up requests until the current turn finishes. Use `--text` or scripted `--speak` and `--speak-at` requests. The latter send their source text as a transcript. Model replies appear on stderr. Use Gemini Live for microphone input and spoken model replies.

## Relay on a remote VM

On the exe.dev VM, store the shared relay token in a private file at `~/.uih-relay-token` and listen on a port in the range 3000–9999. Leave `UIH_MODEL_TOKEN_FILE` and `UIH_MODEL_KEY_FILE` unset so the integration supplies the model credentials.

```sh
export UIH_RELAY_TOKEN="$(cat ~/.uih-relay-token)"
export UIH_MODEL_BASE=wss://gemini-voice.int.exe.xyz
ui-harness relay --listen :8000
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

For live controls, microphone input, voice playback, and highlights, build and sign the current Mac Tools app with `desktop/macos/build.sh` and set `BH_COMPUTER_USE_COMMAND` to the resulting app. Also grant it Input Monitoring and, for microphone input, Microphone access. If macOS prompts for a new permission, grant it and restart live mode. To reuse an installed app's macOS privacy grants, build with its bundle ID and designated requirement. For example, on the Mini use the actual path to its installed app.

```sh
MAC_TOOLS_BUNDLE_ID=local.codex.mac-tools \
MAC_TOOLS_REQUIREMENTS_FROM="/Applications/Mac Tools.app" \
  desktop/macos/build.sh
```

The signature must satisfy the installed app's requirement. The build uses `CODE_SIGN_IDENTITY` when set and otherwise uses the existing local signing keychain or ad hoc signing. The default bundle ID is `local.ui-harness.mac-tools`.

```sh
ui-harness live --timeline fish.jsonl \
  --speak "Make a simple one-page fish-themed website in TextEdit, save it as fish.html on the Desktop and open it in Chrome." \
  --speak-at 15 "Make the background ocean blue and add three fish with names."
```

Use `--text "…"` for typed input. Repeat `--speak-at` to inject more synthesized utterances at offsets from the session start. Overlapping utterances stream in order. The main display is streamed as JPEG at up to one frame per second. Use `--fps` for a lower rate. The session ends on the model's `done` call, Ctrl-C, or SIGTERM. With updated Mac Tools, two presses of Escape within one second or the floating panel's Stop button also end the session. The panel stays above other windows at the top centre without taking keyboard focus. It shows Listening, Acting, Paused, and Done. Moving or clicking the mouse pauses new actions until 1.5 seconds after the last physical pointer event. Mac Tools tags its own events so they leave the idle timer alone.

```sh
ui-harness live --mic --voice
```

`--mic` streams speech from the default microphone as 16 kHz mono PCM16. You can start with the microphone alone or also send an initial text request. Scheduled `--speak-at` utterances share the input stream with the microphone and wait for an ongoing microphone utterance to finish. Microphone audio captured during a synthesized utterance is skipped. `--voice` plays 24 kHz mono model audio through the default output. With both flags enabled, speaking interrupts playback and macOS voice processing reduces speaker echo.

The model can call `draw_highlight(x, y, w, h, label)` with pixel coordinates from the latest frame. The box is click-through and disappears after two seconds.

The timeline records request endings, the first model call, tool latencies, and the final summary. It goes to stdout unless `--timeline` specifies a file. Relay logs are private JSONL files in `~/relay-logs` with timings, byte counts, and tool arguments. They omit the media and bearer token.

## Fish demo on the Mac

Run from a checkout in the logged-in desktop session with Python 3 and Google Chrome in `/Applications`. The demo uses `BH_COMPUTER_USE_COMMAND` as supplied, with the optional Mac Tools build run separately. Give the terminal Screen Recording access and allow it to control TextEdit and System Events when macOS asks. Set `UIH_MODEL_TOKEN_FILE` or `UIH_MODEL_KEY_FILE` for a direct connection, or configure the integration as above. Before recording, the demo checks for unsaved TextEdit documents other than `~/Desktop/fish.html` and stops if it finds any. It then quits TextEdit, deletes `~/Desktop/fish.html`, and hides other apps except Finder.

```sh
tools/live-demo.sh --timeout 180 ~/fish-demo
tools/live-check.sh ~/fish-demo
```

By default the demo starts a local relay with a fresh loopback token. To use an existing relay, set `UIH_RELAY_URL` and `UIH_RELAY_TOKEN`, plus `UIH_PROXY_TOKEN_FILE` for a relay behind the exe.dev proxy. The demo records the main display to `screen.mov` using FFmpeg with AVFoundation when installed and `screencapture` otherwise. The output directory also contains `timeline.jsonl`, `observations.jsonl`, and diagnostics for the recorder and any local relay. The second request starts 12 seconds into the live session. The `--timeout` default is 180 seconds and limits the live command, including its startup.

The demo starts Chrome with a private profile in the output directory and a free loopback CDP port. Live mode exposes `open_in_browser` when `UIH_LIVE_BROWSER` contains the Chrome command as a JSON array of arguments, including the absolute executable path and the same `--user-data-dir` used at startup. The demo saves the final page URL from Chrome's CDP `/json` endpoint to `chrome-tab.json` before stopping the Chrome PID it started.

The checker writes `check.json` and exits nonzero on failure. It looks for a blue background declaration and at least three distinct names in HTML list items or headings, then checks the saved URL from the dedicated Chrome instance. It reports milliseconds from the first request end to the first tool call, first observation of Chrome's `fish.html` tab, and the first `fish.html` save after the follow-up request ends. That save is the proxy for the change becoming visible. The report also includes the time from follow-up end to that save and the total live command duration. Metrics without a corresponding event are marked unavailable.

For a Linux smoke test, start the relay locally and run the following from the Go module with `UIH_RELAY_TOKEN` set. This sends the same text request and synthetic desktop to either model and measures the time to the first tool call. To test Gemini with synthesized speech, omit `UIH_SMOKE_TEXT` and install `espeak-ng` and `ffmpeg`.

```sh
UIH_SMOKE=1 UIH_SMOKE_TEXT=1 UIH_RELAY_URL=http://127.0.0.1:8000 \
  go test -race ./internal/live -run '^TestRelaySmoke$' -count=1 -v
```
