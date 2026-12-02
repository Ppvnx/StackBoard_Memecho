# StackBoard — MemEcho extension

Somebody watching your [MemEcho](https://github.com/Ppvnx/MemEcho) memory vault, for
[StackBoard](https://github.com/Ppvnx/StackBoard_Server):

- **Connect** (the setup step) installs the `memecho-sync` Claude Code plugin — which makes
  `~/.claude/projects/*/memory/*.md` a write-through cache of the vault — and, for a vault that signs
  in with Google, registers the vault's MCP server in Claude Code and opens the sign-in.
- **`memecho:vault`** on the Status page: vault reachable, MCP sign-in finished, sync not erroring.
- **`ext:memecho:watch`**, hourly: says so once per outage, and takes new `memecho-sync` releases
  (turn *Install memecho-sync updates automatically* off to only be told).
- **MemEcho** in the Toolbox: the vault itself, drawn in place (WebKit on macOS, the system browser's
  sheet on a phone).
- pi sessions get the plugin's stdio bridge as their `memecho` MCP server (Codex and agy already get it
  from their own config).

Switching it off takes back what Connect installed — the plugin (its data kept), the vault's MCP server
and the marketplace when Connect registered it; switching it back on asks for Connect again.

## Install

**Extensions** (⌘K → Extensions) → paste `Ppvnx/StackBoard_Memecho` → Install, then **Connect**. Set the
**Vault URL** on its card if your vault is not the default (a team preset's `memecho` MCP server is
followed when the field is blank).

It is a Go extension (`"runtime": "go"`, built on StackBoard's
[extension SDK](https://github.com/Ppvnx/StackBoard_Server/tree/main/extension)): the host builds it on
install and on update, so the machine running the host needs the Go toolchain (https://go.dev/dl).

## Develop

```bash
go test ./...     # the pure decisions, and register driven over the SDK's protocol in a fake $HOME
```

Design notes, including why each check and each guard exists: `NOTES.md`.
