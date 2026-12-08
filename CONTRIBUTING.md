# Contributing to UI Harness

Pull requests and improvements are welcome. Bug fixes, documentation changes,
helper improvements, and focused domain skills are all useful.

## Development

From a checkout, use `./ui-harness` to run the current working tree without a
global install. It rebuilds the Go binary from `go/` when Go is installed:

```bash
./ui-harness --doctor
./ui-harness mcp
```

Point your MCP client at the absolute path to the checkout launcher with `mcp`
as its argument, then call `browser_page_info`. See the [install guide](skills/ui-harness/references/install.md)
for browser setup. After changing Go code, run `./ui-harness --reload` so the
next call starts the updated daemon.

From the checkout root, run the unit tests with the race detector, then format
and lint (Linux):

```sh
sh go/tools/test.sh
sh tools/go-lint/lint.sh
```

Agent-facing documentation should use the installed `ui-harness` command.

## Domain skills

Domain skills teach the agent selectors, flows, and edge cases it would otherwise
have to rediscover. Set `BH_DOMAIN_SKILLS=1` to enable them from the agent
workspace.

- Let the harness write skills while it works. Agent-generated skills reflect
  what actually works in the browser; do not hand-author them.
- Copy the generated `domain-skills/<site>/` folder into this repository's
  [`agent-workspace/domain-skills/`](agent-workspace/domain-skills/) examples.
- Existing examples are Python, from before snippets became JavaScript; write new
  and updated examples in JavaScript.
- Keep contributions small and focused.
- Browse existing examples such as `github/`, `linkedin/`, and `amazon/` to see
  the expected shape.

If you are not sure where to start, open an issue and we will point you toward a
useful contribution.
