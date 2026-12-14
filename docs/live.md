# Live desktop sessions

On the relay VM, set `UIH_RELAY_TOKEN` to a shared secret and start the relay. It listens on port 8000, with HTTPS handled by the exe.dev proxy.

```sh
ui-harness relay
```

The relay serves `GET /healthz` and accepts one authenticated WebSocket at `/v1/live`. It uses `gemini-3.1-flash-live-preview` by default. Use `--model gemini-4-live --scheduling WHEN_IDLE` to try Gemini 4 with non-blocking tool results. Set `UIH_MODEL_BASE` to override the default integration at `wss://gemini-voice.int.exe.xyz`. The integration handles model credentials.

To run the relay directly on the Mac, store the Gemini API key in a regular file with mode `0600` and export `UIH_MODEL_KEY_FILE` with its path. This mode uses `wss://generativelanguage.googleapis.com` by default. If you set `UIH_MODEL_BASE` explicitly in direct mode, use that URL. The relay sends the key in the `x-goog-api-key` handshake header.

On the Mac, build and sign the current Mac Tools app with `desktop/macos/build.sh`. Grant it Accessibility and Screen Recording in the logged-in desktop session. Set `BH_COMPUTER_USE_COMMAND` to the absolute path of `UI Harness Mac Tools.app`. Set `UIH_RELAY_TOKEN` to the same shared secret and `UIH_RELAY_URL` to the relay's HTTPS URL.

```sh
ui-harness live --timeline fish.jsonl \
  --speak "Make a simple one-page fish-themed website in TextEdit, save it as fish.html on the Desktop and open it in Chrome." \
  --speak-at 15 "Make the background ocean blue and add three fish with names."
```

Use `--text "…"` for typed input. Repeat `--speak-at` to inject more synthesized utterances at offsets from the session start. Overlapping utterances stream in order. The main display is streamed as JPEG at up to one frame per second. Use `--fps` for a lower rate. The session exits on the model's `done` call, Ctrl-C, or SIGTERM.

The timeline records request endings, the first model call, tool latencies, and the final summary. It goes to stdout unless `--timeline` specifies a file. Relay logs are private JSONL files in `~/relay-logs` with timings, byte counts, and tool arguments. They omit the media and bearer token. Phase 1 uses synthesized audio input and has no audio playback or on-screen stop controls.

## Fish demo on the Mac

Run from a checkout in the logged-in desktop session with Python 3 and the signed Mac Tools app configured as above. Give the terminal Screen Recording access and allow it to control TextEdit and Chrome when macOS asks. Set `UIH_MODEL_KEY_FILE` for a direct connection or configure the integration as above. The demo quits TextEdit and Chrome and deletes the existing `~/Desktop/fish.html` before starting.

```sh
tools/live-demo.sh --timeout 180 ~/fish-demo
tools/live-check.sh ~/fish-demo
```

The demo uses a fresh loopback relay token and records the main display to `screen.mov`. It uses FFmpeg with AVFoundation when installed and `screencapture` otherwise. The output directory also contains `timeline.jsonl`, `observations.jsonl`, and recorder and relay diagnostics. The second request starts 12 seconds into the live session. The `--timeout` default is 180 seconds and limits the live command, including its startup.

The checker writes `check.json` and exits nonzero on failure. It looks for a blue background declaration and at least three distinct names in HTML list items or headings, then queries Chrome's active tab. It reports milliseconds from the first request end to the first tool call, first observation of Chrome's `fish.html` tab, and the first `fish.html` save after the follow-up request ends. That save is the proxy for the change becoming visible. The report also includes the time from follow-up end to that save and the total live command duration. Metrics without a corresponding event are marked unavailable.

For a Linux smoke test, start the relay locally and run the following from the Go module with `espeak-ng` and `ffmpeg` installed and `UIH_RELAY_TOKEN` set.

```sh
UIH_SMOKE=1 UIH_RELAY_URL=http://127.0.0.1:8000 go test ./internal/live -run '^TestRelaySmoke$' -v
```
