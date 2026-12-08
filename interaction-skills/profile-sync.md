# Profile sync

A cloud profile stores cookies for an isolated Browser Use browser. Cookies carry authentication. Ask the user whether to start clean, reuse an existing cloud profile, or arrange a local sync. Use a dedicated work profile when possible.

## Use an existing cloud profile through MCP

Pick the profile in [Browser Use Cloud settings](https://cloud.browser-use.com/settings?tab=profiles). Call `browser_start_remote` with either a unique profile name or its UUID:

```json
{"name":"work","profile_name":"my-work"}
```

Alternatively, supply the exact profile UUID:

```json
{"name":"work","options":{"profileId":"<uuid>"}}
```

Names can be duplicated. Use the UUID if the name is ambiguous. Target `browser: "work"` on subsequent MCP calls. Ask whether to stop the browser when finished. A clean `browser_stop_remote` ends billing and preserves in-session cookie changes. A timeout can lose those changes.

## Sync a local profile through MCP

The local tools require the separate `profile-use` utility on the UI Harness host. Call `browser_list_cloud_profiles` and `browser_list_local_profiles` to discover candidates and page through the results. Confirm which local profile, cloud destination, and domains the user wants. Domain counts are useful for inspection. Cookie values carry authentication and should stay out of tool output and chat.

Call `browser_sync_local_profile` with `profile_name`. Use `browser` to select a source browser, `include_domains` and `exclude_domains` to scope the transfer, and `cloud_profile_id` to refresh an existing destination. The result contains the `profile_id` to pass to `browser_start_remote`. Reuse the same destination ID for later refreshes.

The profile sync transfers cookies. Local storage, IndexedDB, and extensions stay local. Use the Cloud settings page to manage existing profiles. `browser_cleanup_cloud_browsers` previews stale account browsers by default. Use `dry_run: false` only for the requested cleanup. Fetch subsequent report pages with `batch_id`; paging does not stop any more browsers.

If the cloud session reports `ERR_TUNNEL_CONNECTION_FAILED`, check the destination and configured proxy. The cloud startup `options.proxyCountryCode` selects the exit country, and `null` disables the default proxy.
