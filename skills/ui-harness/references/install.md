# UI Harness MCP setup

Set up `ui-harness mcp` once, then use the tools from your MCP client.

## Install the command

If a prebuilt binary is available for your platform on the [releases page](https://github.com/browser-use/ui-harness/releases), download it, rename it to `ui-harness` (`ui-harness.exe` on Windows), and put it on `PATH`. On macOS and Linux, make it executable with `chmod +x`.

To build from source, clone this repository and run the following from the checkout root. If you previously opted out of telemetry, set `BH_TELEMETRY=0` before the first run or run `ui-harness telemetry disable` immediately after installing.

```bash
mkdir -p "$HOME/.local/bin"
go -C go build -o "$HOME/.local/bin/ui-harness" ./cmd/ui-harness
command -v ui-harness
```

Keep `$HOME/.local/bin` on `PATH`. On Windows, choose an executable output path ending in `.exe` and use that path in your MCP configuration. If an older installation shadows the build, register the absolute path to the new binary.

For ui-harness development, clone the repo and run `./ui-harness` from the checkout; it rebuilds the Go binary from the working tree when Go is installed.

## Register the MCP server

For Codex:

```sh
codex mcp add ui_harness -- ui-harness mcp
```

For Claude Code:

```sh
claude mcp add ui_harness -- ui-harness mcp
```

For Cursor or any other MCP client, add this to its MCP JSON configuration (for Cursor, `.cursor/mcp.json` in the project or `~/.cursor/mcp.json`):

```json
{
  "mcpServers": {
    "ui_harness": {
      "command": "ui-harness",
      "args": ["mcp"]
    }
  }
}
```
 The `ui_harness_guide` tool returns the full agent guide. If you also want the Codex skill installed locally, run from the checkout root:

```bash
skill_dir="${CODEX_HOME:-$HOME/.codex}/skills/ui-harness"
mkdir -p "$skill_dir"
cp skills/ui-harness/SKILL.md "$skill_dir/SKILL.md"
```

If an old user-installed `browser` or `browser-use` skill is being picked instead, remove that stale skill directory manually. Never edit bundled/vendor plugin caches.

## Connect to a browser

**Use your existing Chrome profile:** Open `chrome://inspect/#remote-debugging` in Chrome and tick “Allow remote debugging for this browser instance.” This initial setting is manual. Start a fresh MCP client session and call `browser_page_info`. If Chrome displays a connection prompt, click **Allow** and wait for the original call to finish.

![Enable remote debugging in Chrome](../../../docs/setup-remote-debugging.png)

![Approve the remote debugging connection in Chrome](../../../docs/allow-remote-debugging.png)

On macOS, while the original call is pending, you can run `ui-harness mac-approve` in a separate shell instead of clicking the prompt. The helper needs Accessibility permission for the app launching it. If the daemon has a name, use the same `BU_NAME` for the helper.

**Use an isolated profile:** Launch Chrome with `--remote-debugging-port=9222` and `--user-data-dir` set to a non-default directory. Set `BU_CDP_URL=http://127.0.0.1:9222` in the MCP server's environment, then start a fresh session and call `browser_page_info`. Keep the debugging endpoint local.

## Optional cloud browsers

Local Chrome does not need a Browser Use Cloud account. To use a cloud browser, run `ui-harness auth login` (`ui-harness auth login --device-code` on a headless machine). Call `browser_start_remote` with a name, pass that name as `browser` on subsequent browser calls, and use `browser_stop_remote` with the same name when finished.

## Recording preferences

Automatic local recording is off by default. Check the current choice with `ui-harness recordings` and preserve it on upgrades. Use `ui-harness recordings enable` only with user consent: recordings can contain sensitive page content in screenshots and action traces. Use `ui-harness recordings disable` to turn automatic recording off again.

## Troubleshooting

```sh
ui-harness --doctor
```

- If the client cannot start the MCP server, check its `PATH` or configure the absolute path to the binary.
- If Chrome is not running, open it or use an isolated or cloud browser.
- If the daemon cannot attach, check the remote debugging toggle, pending Chrome approval, or the configured CDP endpoint. On Linux, see [Snap Chromium troubleshooting](../../../docs/snap-linux-headless.md) if doctor detects a Snap browser.

For machine-readable health of an already provisioned daemon, use `ui-harness doctor --json --require-existing-daemon`. Set `BU_NAME` for a named daemon. This check does not start a browser and exits nonzero unless the selected daemon has a live browser connection.


## Native macOS apps

Start Codex on the same Mac as the signed helper, in the logged-in desktop session.

1. From a checkout on macOS, run `./build.sh` in `desktop/macos`. This builds `UI Harness Mac Tools.app` and verifies its signature. Set `CODE_SIGN_IDENTITY` when using an existing signing identity, or use the existing local signing setup when it is configured. Keep the same bundle identifier and signing identity on rebuilds to preserve macOS permission recognition.
2. Add the app to the existing UI Harness server environment in Codex `config.toml`:

   ```toml
   [mcp_servers.ui_harness.env]
   BH_COMPUTER_USE_COMMAND = "/absolute/path/to/desktop/macos/UI Harness Mac Tools.app"
   ```

   Add the key to an existing environment table if there is one.

   Optionally add `BH_AGENT_CURSOR = "1"` to the same table to show the agent's pointer on screen while it clicks, drags and scrolls. The helper draws it in a click-through layer above all windows; screenshots leave it out.
3. Start a fresh Codex session and check that `computer_get_app_state` and `computer_permissions` appear under UI Harness. If the desktop tools are missing, check that the path points at the built app. The server reports helper setup errors on stderr.
4. Grant the signed `UI Harness Mac Tools.app` access under System Settings → Privacy & Security → Accessibility and Screen & System Audio Recording. Use `computer_permissions` to check the grants, request a prompt if needed, and start a new MCP session after macOS prompts for a restart. Chrome remote-debugging permission is a separate setting.
5. Open or identify the target app, call `computer_get_app_state`, and observe again after acting. Use the latest indexed accessibility element or app-relative screenshot coordinates. Use `disableDiff` for a full tree when the incremental view lacks context. A screenshot permission error can leave the accessibility result available when its permission is granted.

The server forwards the desktop tools' descriptions and input schemas from the helper. Use MCP tool discovery for argument names, required fields, and supported actions.

## Keeping current

To upgrade, replace the installed binary or rebuild from the desired checkout. Check the installed version with `ui-harness --version`. Telemetry is anonymous: versions, OS, tool and command counts, durations and error types, never page content, URLs, titles, prompts, typed text or secrets. Opt out with `ui-harness telemetry disable` or by setting `UI_HARNESS_TELEMETRY=0` (`BH_TELEMETRY`, `BROWSER_HARNESS_TELEMETRY` and `ANONYMIZED_TELEMETRY` work too); `ui-harness telemetry status` shows the state.

State lives under `${XDG_CONFIG_HOME:-~/.config}/ui-harness` by default: auth, agent workspace, runtime sockets, logs, screenshots, and temp files. Override with `BH_HOME`.
