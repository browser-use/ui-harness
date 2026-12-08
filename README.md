# ui-harness

ui-harness gives your agent hands on your Mac: your logged-in Chrome and every native app, down to unlocking Apple Passwords and confirming a passkey. It's the successor to [browser-harness](https://github.com/browser-use/browser-harness), rewritten in Go and served over MCP, so it works in any CLI or agent.

<!-- demo video -->

## Quick Start

Paste this into Claude Code or Codex on your Mac:

```text
Set up ui-harness: install it with `go install github.com/browser-use/ui-harness/go/cmd/ui-harness@latest`, add the MCP server `ui-harness mcp` to this agent, and copy skills/ui-harness/SKILL.md from https://github.com/browser-use/ui-harness into my skills folder. For Mac apps, build desktop/macos/build.sh from that repo, set BH_COMPUTER_USE_COMMAND in the MCP server's environment to the absolute path of its UI Harness Mac Tools.app, and ask me to grant "UI Harness Mac Tools" Accessibility and Screen Recording. Then ask me to tick "Allow remote debugging" at chrome://inspect/#remote-debugging, restart this session and check browser_page_info (I click Allow if Chrome asks) and computer_permissions.
```

Full steps: [install guide](skills/ui-harness/references/install.md).

## How it compares

| | ui-harness | browser-harness | Codex's built-in computer and browser use |
|---|---|---|---|
| Works in | Any MCP client: Claude Code, Codex CLI and app, Cursor | Claude Code, Codex, Cursor | The desktop app; Browser isn't available in the Codex CLI |
| Native Mac apps | Yes, through the accessibility tree and screenshots | No | Yes, macOS and Windows |
| Apple Passwords and passkeys | Unlocks Passwords through the Mac's own prompt; confirms passkey sheets | No | Asks you to stay present for credentials |
| Your logged-in Chrome | Yes, over CDP | Yes, over CDP | A separate in-app browser, or your own through the Chrome extension or computer use |
| Real keyboard input (HID) | Yes, so secure fields and global hot keys work | No | Not stated |
| Open source | Yes, MIT | Yes, MIT | Built into the app |

Use it with the Codex agent, in the CLI or the app, in place of or beside Codex's built-in tools.

## Work with agents

Browser use:

> Open our staging dashboard in my Chrome, open the newest card that has a video, play it, scrub to the middle, go fullscreen and back, and tell me which player controls work and whether the console shows any errors.

Computer use:

> Open Apple Passwords on my hosted Mac Mini, unlock it with the Mac's login password from Infisical (piped in, never shown), then search for "browser-use" and tell me which saved logins match. Don't open any of them.

Both together:

> Open my X drafts in Chrome, start a new post, and type this text into it like a person would, one key at a time, with the emoji from the emoji picker. Save it as a draft and don't post it: "Introducing: UI Harness…"

Passwords never have to pass through the model: a small client on your Mac can supply them as a concealed paste ([agent guide](go/internal/assets/SKILL.md)).

---

[Agent guide](go/internal/assets/SKILL.md) · [Install guide](skills/ui-harness/references/install.md) · [Releases](https://github.com/browser-use/ui-harness/releases) · [MIT License](LICENSE)
