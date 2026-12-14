# Live desktop sessions

On the relay VM, set `UIH_RELAY_TOKEN` to a shared secret and start the relay. It listens on port 8000, with HTTPS handled by the exe.dev proxy.

```sh
ui-harness relay
```

The relay serves `GET /healthz` and accepts one authenticated WebSocket at `/v1/live`. It uses `gemini-3.1-flash-live-preview` by default. Use `--model gemini-4-live --scheduling WHEN_IDLE` to try Gemini 4 with non-blocking tool results. Set `UIH_MODEL_BASE` to override the default integration at `wss://gemini-voice.int.exe.xyz`. The integration handles model credentials.

On the Mac, build and sign the current Mac Tools app with `desktop/macos/build.sh`. Grant it Accessibility and Screen Recording in the logged-in desktop session. Set `BH_COMPUTER_USE_COMMAND` to the absolute path of `UI Harness Mac Tools.app`. Set `UIH_RELAY_TOKEN` to the same shared secret and `UIH_RELAY_URL` to the relay's HTTPS URL.

```sh
ui-harness live --timeline fish.jsonl \
  --speak "Make a simple one-page fish-themed website in TextEdit, save it as fish.html on the Desktop and open it in Chrome." \
  --speak-at 15 "Make the background ocean blue and add three fish with names."
```

Use `--text "…"` for typed input. Repeat `--speak-at` to inject more synthesized utterances at offsets from the session start. Overlapping utterances stream in order. The main display is streamed as JPEG at up to one frame per second. Use `--fps` for a lower rate. The session exits on the model's `done` call, Ctrl-C, or SIGTERM.

The timeline records request endings, the first model call, tool latencies, and the final summary. It goes to stdout unless `--timeline` specifies a file. Relay logs are private JSONL files in `~/relay-logs` with timings, byte counts, and tool arguments. They omit the media and bearer token. Phase 1 uses synthesized audio input and has no audio playback or on-screen stop controls.

For a Linux smoke test, start the relay locally and run the following from the Go module with `espeak-ng` and `ffmpeg` installed and `UIH_RELAY_TOKEN` set.

```sh
UIH_SMOKE=1 UIH_RELAY_URL=http://127.0.0.1:8000 go test ./internal/live -run '^TestRelaySmoke$' -v
```
