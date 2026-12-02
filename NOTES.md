# MemEcho extension — design notes

Moved here from StackBoard's `docs/claude-notes.md` when MemEcho left the core (2026-12-01), and
ported from JavaScript to Go (2026-12-02). Paths are the pre-move core layout: `lib/memecho.ts` is
this repo's `memecho.go`, `lib/memecho_health.mjs` is `health.go`, `loginShellRun` is
`memecho.go`'s, the "said before" read of the notification table is the `update_failure_said` config
key, the `memecho` probe is `memecho:vault`,
`builtin:memecho-watch` is `ext:memecho:watch`, `POST /api/v2/memecho/install` is
`/api/v2/extensions/memecho/routes/install`, the Vault URL special case in the extensions PATCH route is
`host.onConfig`, the off-switch special case in `setExtensionEnabled` is `host.onDisable`, the pi bridge
in `lib/pty.ts` is `host.mcpServer`, notification type `memecho` is `extension`, and the client's
`screens/memecho.dart` (macOS WKWebView / the in-app browser elsewhere) is the page's `web` block.

> **Index summary** *(inline in CLAUDE.md until 2026-11-21; moved here verbatim)*

`memecho.ts` + `memecho_health.mjs` (+ `.d.mts`) — **somebody watching the memory
vault** (the bundled `memecho` extension). The vault is CONFIGURATION — agents reach
it through the `memecho` MCP server a preset ships, and the auto-memory write-through
cache is the `memecho-sync` Claude Code plugin — and neither had anyone watching it:
the sync's only failure channel is `~/.claude/memecho-sync.log`, an ERROR-ONLY file
nobody opens, which spent days reporting `nodename nor servname provided` and
`HTTP 503` while the board looked fine. So: the `memecho` probe (vault `/api/health`,
the Okta sign-in, the sync log's mtime — it reads FILES and spawns nothing, because a
probe that shells out gets switched off), `builtin:memecho-watch` saying so at most
hourly, and that job TAKING a newer `memecho-sync` release rather than telling the user
to go and run `claude plugin update` — a fleet meant to do the running does not hand out
commands (`extensions.config.memecho.auto_update`, default on, is the opt-out, kept
separate from the extension switch so "watch it but don't touch it" is reachable). It
never restarts anything: a plugin update applies to the NEXT session, and killing a
working agent for a memory-sync patch is not this job's trade. **Every `claude plugin`
call goes through `loginShellRun`** (`lib/platform/binaries.mjs`) — a host started from a
terminal inherits the shell's PATH, the same host launched from the installed `.app` is a
launchd child with the system PATH where `claude` is ENOENT. Installing the plugin in
the first place is the extension's `setup` BUTTON (`POST /api/v2/memecho/install`), not
two commands in a terminal — POST-only, so no navigation can put a plugin on the
machine, and both verbs it runs are idempotent. **The needs-auth cache
is matched EXACTLY against the configured MCP server id**: its keys are server NAMES
and they accumulate, so a prefix match reads a six-week-old `memecho-local` entry as
"not signed in" forever. A broken vault is announced ONCE per outage
(`createNotification`'s `once`, `notify_once.mjs` — the shared rule). The page is a browser
hand-off — there is no WebView — drawn by the shared `ui/browser_handoff.dart`
`BrowserHandoffCard`, which the custom tab uses too.
