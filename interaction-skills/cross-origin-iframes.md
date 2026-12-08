# Cross-Origin Iframes

Use a viewport screenshot and a compositor-level coordinate click when the control is visible. Coordinates are CSS pixels. This works across frame and shadow boundaries without reading the embedded DOM.

For targeted inspection of an out-of-process iframe, call `browser_iframe_target` with the parent tab ID or name and a distinctive `url_substr`. Pass its returned `target_id` and the same parent tab to `browser_js`. If no target is returned, the frame may run in the same process. Inspect the parent DOM for same-origin content or use a visible coordinate action for a cross-origin frame. Recheck after iframe navigation, because the target can change.
