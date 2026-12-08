# Tabs

Use **CDP for control**, **UI automation for user-visible order**.

## Pure CDP (portable: macOS / Linux / Windows)

1. Call `browser_list_tabs`, using `{"include_chrome":false}` for regular pages. Page through the structured results when needed.
2. Open the task tab with `browser_new_tab` and `{"name":"task","url":"https://example.com"}`. Keep the returned ID or use its name.
3. To inspect a second tab without switching, pass that tab as `tab` on `browser_page_info`, `browser_js`, or `browser_screenshot`.
4. Use `browser_switch_tab` to set the current tab for later calls. Use `browser_activate_tab` for a visible switch only when the user asks.

What CDP is good at:
- attach to a tab
- open a tab
- activate a known target
- inspect URL/title/viewport
- capture the attached tab's screenshot even if another tab is visibly frontmost

What CDP is bad at:
- matching the **left-to-right tab strip order** the user sees
- telling whether the attached target is an omnibox popup / internal page without URL filtering

## Visible order (platform UI)

### macOS

```applescript
tell application "Google Chrome"
  set out to {}
  set i to 1
  repeat with t in every tab of front window
    set end of out to {tab_index:i, tab_title:(title of t), tab_url:(URL of t)}
    set i to i + 1
  end repeat
  return out
end tell
```

```applescript
tell application "Google Chrome"
  set active tab index of front window to 2
  activate
end tell
```

### Linux

No AppleScript. Same split still applies:
- use CDP for `browser_new_tab`, attach, inspect, activate known targets
- use window-manager / browser UI automation when the user means visible order

Typical tools:
- `xdotool`
- `wmctrl`
- desktop-environment scripting (`gdbus`, KWin, GNOME Shell extensions, etc.)

## Rules that held up in practice

- `browser_switch_tab` intentionally does **not** change Chrome's visible tab.
- Static screenshots and normal CDP input work on the attached background tab.
- `browser_activate_tab` is only for a user-requested visible switch. Rendering or
  input trouble is not permission to foreground Chrome; use background CDP and
  temporary focus emulation first.
- `Target.activateTarget` is the CDP-side "show this tab".
- `browser_list_tabs` includes `chrome://newtab/` by default; ask for `{include_chrome: false}` when you want only real pages.
- `chrome://omnibox-popup.top-chrome/` can appear as a fake page target; ignore it for user-facing tab lists.
- If a page has `w=0 h=0`, you may be attached to the wrong target or a non-window surface.
- For dynamic UIs, re-read element rects after opening dropdowns / modals before coordinate-clicking.
