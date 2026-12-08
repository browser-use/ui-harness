# Dialogs

Browser dialogs (`alert`, `confirm`, `prompt`, `beforeunload`) block page JavaScript. `browser_page_info` surfaces a pending dialog in its `dialog` field, including its type and message. Inspect the dialog before deciding whether to accept or cancel.

## Handle a pending dialog

Call `browser_cdp` with one of these inputs for the task tab:

```json
{"method":"Page.handleJavaScriptDialog","params":{"accept":true}}
```

To cancel instead:

```json
{"method":"Page.handleJavaScriptDialog","params":{"accept":false}}
```

Use the tab ID or name when the current tab is ambiguous. For a prompt, supply `promptText` only when the task calls for an answer. Check `browser_page_info` again after handling the dialog.

## Dialogs in test pages

For a page you control, `browser_js` can replace dialog functions temporarily to capture their messages during a test. For example, use this as the JavaScript expression and read `window.__dialogs__` afterward:

```js
window.__dialogs__ = [];
window.alert = message => window.__dialogs__.push(String(message));
```

A page navigation clears the stub. Stubs change page behavior and do not handle `beforeunload`. Avoid overriding confirmation dialogs in real user sessions.

## Unsaved work

A `beforeunload` dialog can signal unsaved changes. Decide whether leaving is authorized before sending an accept response. If the task requires the work to be preserved or the user's intent is unclear, cancel and verify the page state.
