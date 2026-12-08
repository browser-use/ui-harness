UI Harness connects agents to browser tabs and native macOS apps through MCP.

# Code priorities
- Clarity
- Precision
- Low verbosity
- Versatility

# Overview
Core code lives in `go/`, built into one `ui-harness` binary (CLI, daemon and MCP server):
- `internal/admin/` — daemon lifecycle, diagnostics, cloud browsers, profile management
- `internal/daemon/` — the long-lived middleman process between the browser and the agent
- `internal/helpers/` — CDP wrapper and core browser primitives
- `internal/jsrun/` — evaluates the internal JavaScript used by browser MCP handlers
- `internal/cli/` — the `ui-harness` CLI
- `internal/mcpserver/` — the `ui-harness mcp` server

[`go/internal/assets/SKILL.md`](go/internal/assets/SKILL.md) is embedded in the binary and served by the `ui_harness_guide` tool.
[`skills/ui-harness/references/install.md`](skills/ui-harness/references/install.md) covers installation, browser attachment, and troubleshooting.

An agent operating the harness only edits inside `agent-workspace/`:
- `domain-skills/` — skills the agent writes and reads

Package, CLI and skill name (`name` + trigger) = `ui-harness` (do not rename).

# Commands

From a **git checkout** (no global install required for local testing):

```bash
# doctor — install/daemon/browser state
./ui-harness --doctor

# MCP server — call browser_page_info from an MCP client
./ui-harness mcp

# unit tests (no live browser), always with the race detector
sh go/tools/test.sh

# format and lint, same setup as the Go backend (Linux)
sh tools/go-lint/lint.sh

# after Go edits: the launcher rebuilds; reload the daemon so the next call runs the new code
./ui-harness --reload
```

Notes:
- `./ui-harness` = local tree launcher. Agents/docs outside this repo use the installed `ui-harness` command.
- First-time install / blocked Chrome: follow `skills/ui-harness/references/install.md` (`chrome://inspect/#remote-debugging`).

# Security
- Do not commit secrets, Browser Use Cloud tokens, or session cookies.
- Prefer the smallest change that fixes the bug; do not expand CDP surface without need.

# Contributing
Consider what is really needed. Prefer the smallest diff that fixes the bug.
Domain skills under `agent-workspace/domain-skills/` are agent-generated when possible — hand-author only when necessary.
