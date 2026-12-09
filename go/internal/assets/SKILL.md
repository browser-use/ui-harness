---
name: ui-harness
description: Control browsers via CDP and native macOS app windows through the UI Harness MCP server.
---

# UI Harness

## Choose the right surface

Use a plain fetch for public documents, APIs, or pages that need no interaction. Use browser tools when you need the user's browser session, JavaScript rendering, or interactive navigation and input. Use the optional desktop tools for native macOS windows.

## Connect and recover

Register the server with `codex mcp add ui_harness -- ui-harness mcp`. Start a fresh session and call `browser_page_info`. If the connection fails, run `ui-harness --doctor`. Let the default daemon recover first. A slow call, a closed tab, or a new task rarely needs a new daemon. Run `ui-harness --reload` only when the daemon is dead or cannot recover. If stopping an attached cloud browser fails during reload, the daemon stays running.

The default daemon can handle many tabs and sites. Chrome memory and page complexity are the practical limits. Another named local daemon attaches to the same Chrome and profile through another connection, which can trigger an additional Chrome Allow prompt. Use a separate browser when you need separate cookies, logins, and windows. The MCP server's `BU_NAME` selects its default daemon. A per-call `browser` selects an already healthy named daemon. An isolated, single-daemon runtime accepts only its configured name. For an external browser configure an HTTP DevTools endpoint via `BU_CDP_URL` or a WebSocket via `BU_CDP_WS`. Orchestrators with pre-provisioned daemons can set `BH_REQUIRE_EXISTING_DAEMON=1` to prevent auto-start or fallback.

For local Chrome, the harness can launch Chrome if it is closed. If remote debugging is off, open `chrome://inspect/#remote-debugging` and enable it. When Chrome asks to allow the connection, keep the original call or pending daemon alive. On macOS run `ui-harness mac-approve` in a separate shell. If the daemon has a name, pass the same one, for example `BU_NAME=work ui-harness mac-approve`. If the helper reports `accessibility-required`, ask the user to grant Accessibility to the app launching the helper, then retry the helper once. If the user clicks Allow first, follow the original call. On Linux or Windows, ask the user to click Allow if prompted. Poll the pending call and avoid starting a duplicate connection. If the pending connection ended, check its state with `ui-harness --doctor` before retrying. This flow is for local Chrome. Cloud and external CDP endpoints have their own connections.

## Work in tabs

Find an existing task tab with `browser_list_tabs` or open one with `browser_new_tab` and a distinct name. Reuse it for later steps. Each `ui-harness mcp` server process is one worker, and clients sharing a server process share it. A worker acts on the daemon's attached tab until it opens or selects its own, which then becomes its current tab. `BH_AGENT_ID` names the worker instead, and servers with the same value share a current tab and its tabs. `BH_AGENT_ID=none` uses the daemon's attached tab. To be explicit, pass a `tab` ID or name on page calls. `BH_TAB_MARKER=0` keeps Chrome page titles unchanged.

Ordinary tab work stays in the background on local Chrome. The harness itself may bring tabs forward on external or cloud browsers to render scrolling and screenshots. Do not call `Page.bringToFront` or `browser_activate_tab` unless the user wants to see the tab. For a focus-gated local page, try `Emulation.setFocusEmulationEnabled` through `browser_cdp`, verify the operation, and turn emulation off when finished. If that fails, report the limitation and leave the visible tab alone. Scroll already retries with focus emulation. Use `browser_ensure_real_tab` if the current target is stale or internal. Omnibox popups are not work tabs. CDP target order can differ from the visible tab strip.

Close task tabs when done unless they contain unsaved work, the user needs to see them, or a known follow-up needs them. Leave other tabs alone.

## Observe, act, verify

After navigation, wait for readiness or for the specific element. Prefer targeted accessibility or DOM inspection for text and controls. For a coordinate click, obtain the accessibility node's `backendDOMNodeId` via `browser_cdp`, then use `DOM.getBoxModel` with that ID. Average the quadrilateral's four x coordinates and four y coordinates for the click point. Scroll if it falls outside the viewport. Use `browser_click` and verify the resulting state with a focused DOM query or `browser_page_info`. A full `Accessibility.getFullAXTree` response can be large. Inspect narrowly when possible and filter the returned nodes in the client. Compositor clicks can reach visible controls inside iframes and shadow roots.

Use screenshots for layout and imagery. Take viewport captures to inspect content and scroll between them. Reserve a full-page capture for a requested whole-page image. Viewport captures have a 10-second capture timeout and full-page captures have 60 seconds. Clicks use CSS pixels. Account for device pixel ratio and any image downscaling when measuring from a screenshot.

Use `browser_js` for targeted DOM inspection and extraction. Use `browser_cdp` for protocol operations, with a tab on the tool call and CDP arguments inside `params`. With an explicit CDP session, put `session_id` inside `params`. For long text, use a focused insert or fill and verify the exact value. For a login wall, follow the website sign-in steps under Native macOS tools.

## Cloud browsers

Cloud browsers provide fresh, isolated Chrome sessions for headless or separate work. Local tabs share accounts and cookies. Check `ui-harness auth status`, then use `ui-harness auth login` if needed. The `auth login --api-key-stdin` option remains available for importing a key. Avoid placing keys in command arguments or logs.

Call `browser_start_remote` with a distinct name, then pass that name as `browser` when creating and working in a task tab. Use `options: {"allowResizing": true}` at startup if the task needs viewport or device emulation. Treat the live-view URL as private. Trusted orchestrators can set `BH_OPEN_LIVE_URL=0` to suppress automatic printing and opening. The URL still exists in the tool result, so avoid logging or sharing it.

When the task ends, stop any cloud browser you started with `browser_stop_remote` unless the user asked to keep it running. Cloud browsers bill until they stop or time out. A clean stop also matters for persisting cloud profile cookie changes. An existing cloud profile can be selected by `profile_name` or `options.profileId`. Ask which profile to use for authenticated work. The profile-sync guide explains how to inspect profiles and scope cookie transfers. For a shared account, verify ownership before stopping browsers.

## Recordings and video

Fresh installs have automatic recording off. Use `ui-harness recordings` to check consent and `recordings enable` or `recordings disable` to apply the user's choice. `BH_RECORD=1` and `BH_RECORD=0` override the preference in the server process. A request to record or make a demo applies to that task. For an explicit recording, start before acting, verify the work, and stop it on the same browser. Preserve the exact directory returned by the tool. Recognized typed input in password fields is masked, but recordings can contain sensitive screenshots and raw CDP or page JavaScript actions may be absent.

For a request about earlier work, use `ui-harness recordings --latest` and verify timestamps and pages before using the recording. Never reenact completed work as evidence. Use the video guide to review or export the verified recording with `ui-harness video`.


## Scripts and browser administration

Use `browser_run_script` to run several browser actions, loops, or conditional steps in one MCP call. Pass data in `args` and read it through the script's `args` object. The last JavaScript expression becomes `value`. `print` and `console.log` produce `stdout`.

For example, on a test page, the script `const tab = new_tab(args.url); wait_for_load({tab}); page_info({tab});` opens a tab and returns its state. Use `on(name)` to use helpers on an existing named daemon. `browser_js` is a separate tool for expressions that run inside a webpage.

Scripts run on the UI Harness host. They load `agent_helpers.js` from the configured workspace and can call `read_file(path)`, `write_file(path, text)`, and `env(name)` with the server process's access. The script result must be JSON-serializable. A failed script can leave actions that already ran applied.

Use `browser_drain_events` to read buffered events. Pass a tab to drain only its session. Use the returned `batch_id` and an offset to read more of the same result without draining again. `browser_dispatch_key` sends a synthetic key event to a matching element. Use `browser_recording_dir` to look up an active recording.

Use the daemon tools to inspect live connections, check or start a daemon, and stop it for restart. For cloud profiles, list local and cloud profiles, then use `browser_sync_local_profile` with the selected profile and any requested domain filters. For stale cloud browsers, `browser_cleanup_cloud_browsers` previews by default. Setting `dry_run: false` stops every matching browser in the account, so preview first and stop only browsers you own. Its report uses the same `batch_id` pagination as event drains.

## Native macOS tools

### One-time setup

Run the signed Computer Use helper in the logged-in macOS desktop session. Set `BH_COMPUTER_USE_COMMAND` on the MCP server to the absolute path of the helper's `UI Harness Mac Tools.app`. Reconnect the MCP client and check that `computer_*` tools are available. Grant Accessibility for app observation and input, and Screen Recording for window images. Report any missing permission by name. For local Chrome debugging approval, follow Connect and recover above.

### Tool limits

`computer_inspect_window` accepts `max_depth` 1 to 8 (default 5) and `max_elements` 1 to 200 (default 75). Larger values are rejected. `computer_get_app_state` accepts `max_depth` 1 to 20 (default 8).

### Complete a website sign-in in one session

1. Keep one UI Harness MCP connection open through verification, in the requested profile, and keep its tab ID. Keep the task tab visible before a native prompt. Keep the credential and native input on the Mac.
2. Check whether the site already has a session for the requested account. Otherwise start its sign-in in that tab and verify the site and identity provider. A request to sign in covers the routine steps for the named account. Focus the field in the visible tab. The extension's list is a page inside the tab: find it with `browser_iframe_target({"tab":<matched tab ID>,"url_substr":"completion_list.html"})`, pick the `.selectable.credential` whose text has the site and username, and click its centre (frame position plus row position). If the list doesn't appear, open the paired [iCloud Passwords extension](https://chromewebstore.google.com/detail/icloud-passwords/pejdijmoenmkgeppbflobdenhhabjlaj) from the toolbar. For a passkey, check the site and account, then press Continue. Chrome may then ask for the Mac password: only where the request authorises it, check that the prompt is for the local user and the sign-in account, then submit it once as below with the verified Chrome PID in place of the app name and the prompt's visible submit control in place of `AXConfirm`.
3. For a native prompt use `computer_get_app_state` with depth up to 20 and the current accessibility index. For a separate sheet, list windows with `include_auxiliary: true`, match it to the task's Chrome PID and capture it with `computer_screenshot`. Click with that PID and window ID at **absolute screen coordinates**: the window's screen origin plus the measured point, allowing for image scaling; the window ID rejects points that miss it. An app-based click uses window-relative coordinates. Refresh after a change. If a sheet capture does not align with its bounds, use the parent window's capture and origin. For an image of the whole screen use `computer_screenshot_screen`, never a shell screenshot command: Screen Recording belongs to the macOS helper alone.
4. If the provider asks to continue to the original site, verify the account and destination before continuing. Wait for navigation or the expected signed-in control in the same tab. Open the site in a fresh tab in the same profile and verify that it opens authenticated. If a challenge expires, restart it once from the original site in that same profile. Ask only when the required credential or factor is unavailable, the account is ambiguous, or a separate permission or account change is requested.

```text
computer_list_windows({"include_auxiliary":true,"offset":0,"page_size":25})
computer_screenshot({"window_id":<matched window ID>})
computer_click({"pid":<matched Chrome PID>,"window_id":<matched window ID>,"x":<absolute screen x>,"y":<absolute screen y>})
```

### Submit a macOS password prompt

Fetch the Mac login password only for a verified macOS unlock prompt for the expected local user. This needs two things on the Mac that installing UI Harness does not set up: a credential source the operator configured (a secret manager CLI, for example) and a small host-local MCP client that starts the same `ui-harness mcp` command, with the same `BH_COMPUTER_USE_COMMAND`, as your MCP client configuration. If either is missing, ask the user to type the password. Acquire `screen_lease` first and start the client with `BH_SCREEN_LEASE` set to the returned lease, so it acts within your lease; release it when the sequence is done. The paste marks the account as changed for other workers: any of them, including your session if the client ran outside your lease, must check the account and call `browser_account_ack` before further browser calls. The client reads the secret into memory and sends it only to the sensitive paste, never to arguments, agent-visible tools, output, screenshots or logs; never fetch it in a shell tool.

For example, a client can capture the stdout of an Infisical CLI read:

```sh
infisical sm secrets get "$secret_name" --projectId "$project_id" --env "$environment" \
  --silent --plain --expand=false --include-imports=false --secret-overriding=false
```

Focus the app with `computer_launch_app`, then have the client run:

```text
computer_get_app_state({"app":"com.apple.Passwords","disableDiff":true,"max_depth":20})
computer_click({"app":"com.apple.Passwords","element_index":<password field>})
computer_paste({"app":"com.apple.Passwords","format":"text","sensitive":true,"text":<secret>})
computer_get_app_state({"app":"com.apple.Passwords","disableDiff":true,"max_depth":20})
computer_perform_secondary_action({"app":"com.apple.Passwords","element_index":<password field>,"action":"AXConfirm"})
```

Keep this order: check the prompt names this user, click the field, paste, refresh, then confirm. The field lists `AXConfirm` only after the paste. Allow a second after it, then verify the unlocked view with `computer_inspect_window` by PID, without a screenshot. To relock, bring Passwords forward with `computer_launch_app`, press super+l and check for "Passwords Is Locked"; if it is still unlocked, quit it with super+q and check that it is gone.

### Pair the iCloud Passwords extension

Open the extension from Chrome's toolbar. If it asks for its six-digit pairing code, capture the auxiliary window whose `bundle_id` is `com.apple.PasswordManagerBrowserExtensionHelper` and enter the digits in the extension prompt, one key per call. Keep the code and its capture out of chat and logs. If it expires, reopen the extension. Verify that passwords are synced.

```text
computer_get_app_state({"pid":<matched Chrome PID>,"disableDiff":true,"max_depth":20})
computer_click({"pid":<matched Chrome PID>,"element_index":<extension toolbar index>})
computer_list_windows({"include_auxiliary":true,"offset":0,"page_size":25})
computer_screenshot({"window_id":<Apple helper window ID>})
computer_get_app_state({"pid":<matched Chrome PID>,"disableDiff":true})
computer_press_key({"pid":<matched Chrome PID>,"key":"<one digit from the current Apple panel>"})
computer_get_app_state({"pid":<matched Chrome PID>,"disableDiff":true})
```

## Interaction guides

Browse `interaction-skills/` in the UI Harness Go checkout for connection, tabs, profile sync, cross-origin iframes, dialogs, scrolling, viewport and device emulation, screenshots, and video. Other topics, such as cookies, uploads, downloads or shadow DOM, have no guide yet: use `browser_js` and `browser_cdp` and verify the result in the page. Use the browser's actual state to adapt the procedure.

## Domain skills

Domain skills are opt-in with `BH_DOMAIN_SKILLS=1`. Read the matching files under the harness workspace's `domain-skills/<site>/` before trying a site-specific workflow. The workspace can be set with `BH_AGENT_WORKSPACE`. `browser_goto` may return up to ten filenames in `domain_skills`, using the first hostname label after stripping `www.`. Find the files directly when a new-tab call returns only the target ID. Keep the selectors, waits, URLs, and caveats in older examples and translate their actions to MCP calls. Write new examples as MCP tool calls with JSON arguments.
