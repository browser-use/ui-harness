# Connection & Tab Visibility

## The omnibox popup problem

A fresh Chrome instance can expose `chrome://inspect` and `chrome://omnibox-popup.top-chrome/`, an invisible 1px viewport. The daemon creates an `about:blank` tab when it finds no real page. If a target is still stale or internal, use `browser_ensure_real_tab`.

## First connection

1. Call `browser_page_info`. The default daemon connects on demand.
2. Use `ui-harness --doctor` if it fails. Follow the [install guide](../skills/ui-harness/references/install.md#connect-to-a-browser) if Chrome needs setup or approval.
3. List real tabs with `browser_list_tabs` and `{"include_chrome":false}`. Use the returned `total` to page if needed.
4. Select a known existing task tab with `browser_switch_tab`, or use its ID or name as `tab` on a specific call.
5. Use `browser_goto` for further navigation in that task tab, then wait for the page or element you need.

## Bringing Chrome to front

Use `browser_activate_tab` when the user wants to see a known tab. Normal screenshots and input work on the attached background tab. For a focus-gated page, try temporary focus emulation and verify the result. Leave the visible Chrome tab alone if that fails.
