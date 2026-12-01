/**
 * The two fiddly decisions behind the MemEcho extension's watch job — how
 * recent a sync-log failure has to be to be happening NOW, and whether a plugin
 * release is newer than the one installed. (When a failing vault is worth
 * saying out loud is `createNotification`'s `once` — lib/notify_once.mjs.)
 *
 * A pure `.mjs` leaf (the `oneshot_health.mjs` / `codeowners.mjs` precedent):
 * both are off-by-one magnets and both must be testable with no host, no
 * database and no network.
 */

/** How recently the sync log must have been touched for the failure to be
 *  happening NOW rather than last Tuesday. Two sweeps of the hourly job. */
export const MEMECHO_SYNC_FRESH_SEC = 7200;

/**
 * Is `latest` a newer plugin release than `installed`?
 *
 * Numeric-segment compare, shorter side zero-padded, so 0.10.0 beats 0.9.1 —
 * which a string compare gets backwards, and which is exactly the step MemEcho
 * is standing on (0.9.1 today, seven releases cached). A segment that is not a
 * plain number compares as 0, and an unreadable version on either side is
 * "nothing to say" rather than a false prompt.
 */
export function isNewerVersion(latest, installed) {
  if (typeof latest !== "string" || typeof installed !== "string") return false;
  if (!latest.trim() || !installed.trim()) return false;
  const parts = (v) => v.trim().split(".").map((s) => (/^\d+$/.test(s) ? Number(s) : 0));
  const a = parts(latest);
  const b = parts(installed);
  for (let i = 0; i < Math.max(a.length, b.length); i++) {
    const d = (a[i] ?? 0) - (b[i] ?? 0);
    if (d !== 0) return d > 0;
  }
  return false;
}

/**
 * The Vault URL field as typed: the URL with no trailing slash, `null` when it
 * is blank (follow the MCP server / the default), or `undefined` when it is not
 * an http(s) URL at all — which the extension route refuses, because the value
 * is also written into a file the memecho-sync hooks SOURCE as shell.
 */
export function parseVaultUrl(raw) {
  if (typeof raw !== "string" || !raw.trim()) return null;
  try {
    const u = new URL(raw.trim());
    if (u.protocol !== "https:" && u.protocol !== "http:") return undefined;
    return u.href.replace(/\/+$/, "");
  } catch {
    return undefined;
  }
}

/**
 * memecho-sync's conf (`~/.claude/memecho-sync.conf`, plain KEY=value lines
 * its launcher sources with `set -a`) with `MEMECHO_URL` set to `url`, or
 * removed when `url` is null so the plugin falls back to its own default.
 * Every other line is kept. Single-quoted, so nothing in the value can run.
 */
export function withSyncUrl(conf, url) {
  const kept = conf.split("\n").filter((l) => !/^\s*(export\s+)?MEMECHO_URL=/.test(l));
  while (kept.length && kept[kept.length - 1] === "") kept.pop();
  if (url) kept.push(`MEMECHO_URL='${url.replace(/'/g, `'\\''`)}'`);
  return kept.length ? `${kept.join("\n")}\n` : "";
}

/**
 * What switching MemEcho OFF runs — the `claude …` arguments that take back
 * what its setup put on this machine, each only when it is there (a verb with
 * nothing to do still rewrites ~/.claude/settings.json; see
 * `installMemechoPlugin`). Plugin first, with `--keep-data`, so a re-enable is
 * lossless; the marketplace only when StackBoard registered it, because a
 * marketplace can carry plugins the user installed from it by hand. Constants
 * only: these reach a login-shell command string.
 */
export function memechoUninstallPlan({ plugin, marketplace, mcp }) {
  return [
    plugin && "plugin uninstall --keep-data memecho-sync@memecho",
    marketplace && "plugin marketplace remove memecho",
    mcp && "mcp remove -s user memecho",
  ].filter(Boolean);
}
