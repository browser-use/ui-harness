# Screenshots

`browser_screenshot` returns the image when it fits the inline limit and also saves a PNG. The original image is in device pixels. A 2296×1143 CSS viewport on a 2× display may produce a 4592×2286 PNG.

Browser click coordinates are CSS pixels. Convert a screenshot point using `window.devicePixelRatio` and any additional downscale factor. Alternatively, use a DOM bounding box or measure coordinates relative to the viewport dimensions reported by `browser_page_info`.

Use `max_dim` for clients with smaller image limits:

```json
{"path":"/tmp/shot.png","max_dim":1800}
```

That setting only downscales an image that exceeds the limit. Take viewport captures and scroll to inspect below the fold. Use `full: true` when the user asks for a whole-page image.
