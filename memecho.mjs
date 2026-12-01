/**
 * MemEcho — somebody watching the memory vault. Ported from StackBoard's
 * `lib/memecho.ts` when MemEcho left the core for this extension; the
 * reasoning in the comments is the original's (more of it in NOTES.md).
 *
 * The vault itself is not StackBoard's: agents reach it through a `memecho`
 * MCP server (a team preset ships one), and the user's auto-memory is a
 * write-through cache of it kept by the `memecho-sync` Claude Code PLUGIN.
 * What this owns is the third thing neither of them has:
 *
 *  - a Status probe, because the sync's only failure channel is a log file
 *    nobody opens;
 *  - an hourly job that says so out loud ONCE per outage, and takes a newer
 *    `memecho-sync` release when one appears;
 *  - Connect (the setup step), which installs the plugin and the vault's MCP
 *    server, and the off switch, which takes them back.
 *
 * Every read is of a FILE on this machine; the probe spawns nothing and dials
 * nothing but the vault's own `/api/health`.
 */
import { execFile, spawn } from "node:child_process";
import { existsSync, readFileSync, statSync, writeFileSync } from "node:fs";
import { homedir } from "node:os";
import { join } from "node:path";
import { promisify } from "node:util";
import {
  isNewerVersion,
  MEMECHO_SYNC_FRESH_SEC,
  memechoUninstallPlan,
  parseVaultUrl,
  withSyncUrl,
} from "./memecho_health.mjs";

const exec = promisify(execFile);

/** The plugin's id in Claude Code's own records — `<plugin>@<marketplace>`. */
const PLUGIN_ID = "memecho-sync@memecho";
const MARKETPLACE = "memecho";
/** The marketplace's repo, for Connect. `claude plugin marketplace add` takes
 *  `owner/repo` and clones it itself. */
const MARKETPLACE_REPO = "Ppvnx/MemEcho";
/** Where the vault lives when neither the Vault URL nor a `memecho` MCP server
 *  says otherwise. */
const DEFAULT_VAULT_URL = "https://memecho.ppvnx.com";

/** The prefix of the standing-fault notification (`once`). */
const NOT_WORKING = "MemEcho is not working";
const UNINSTALL_FAILED = "MemEcho could not be uninstalled";

const claudeDir = () => join(homedir(), ".claude");
const codexHome = () => process.env.CODEX_HOME?.trim() || join(homedir(), ".codex");

/** How to run ONE command through the user's login shell — a host launched
 *  from the installed `.app` is a launchd child whose PATH has no `claude`.
 *  Only for commands built from the constants in this file: it is a shell
 *  STRING on POSIX. (StackBoard's lib/platform/binaries.mjs `loginShellRun`.) */
function loginShellRun(command) {
  if (process.platform === "win32") {
    return { command: "powershell.exe", args: ["-NoLogo", "-NonInteractive", "-Command", command] };
  }
  return { command: process.env.SHELL || "/bin/zsh", args: ["-lc", command] };
}

export function createMemecho(host) {
  const config = () => host.config() ?? {};

  /** The extension's own Vault URL field, or null when it is blank. */
  const configuredVaultUrl = (cfg = config()) => parseVaultUrl(cfg.url) ?? null;

  /** Where the vault lives: the Vault URL, else the host of the `memecho` MCP
   *  server a team preset ships, else the default. */
  function memechoUrl() {
    const url =
      configuredVaultUrl() ??
      host.settings().mcp?.servers?.find((s) => s.id === "memecho")?.url ??
      DEFAULT_VAULT_URL;
    return url.replace(/\/api\/mcp\/?$/, "").replace(/\/$/, "");
  }

  /** Point memecho-sync at `url` (its own conf file, sourced by every hook it
   *  runs), or back at its default when null. Only on a CHANGE of the Vault
   *  URL, so a line written by hand survives every other Save. */
  function writeSyncUrl(url) {
    const file = join(claudeDir(), "memecho-sync.conf");
    let conf = "";
    try {
      conf = readFileSync(file, "utf8");
    } catch {
      // no conf yet — the plugin's own defaults are in force
    }
    const next = withSyncUrl(conf, url);
    if (next !== conf) writeFileSync(file, next);
  }

  /** Default YES: the point of the watch job is that nobody runs a command. */
  const autoUpdateEnabled = () => config().auto_update !== false;

  /** The sync log is ERROR-ONLY, so "recently touched" IS "recently failing". */
  function syncLogTouchedAt() {
    try {
      return Math.floor(statSync(join(claudeDir(), "memecho-sync.log")).mtimeMs / 1000);
    } catch {
      return null;
    }
  }

  function lastSyncError() {
    try {
      const lines = readFileSync(join(claudeDir(), "memecho-sync.log"), "utf8")
        .split("\n")
        .filter((l) => l.trim());
      const last = lines[lines.length - 1] ?? "";
      return last.replace(/^memecho-sync:\s*/, "").slice(0, 160) || null;
    } catch {
      return null;
    }
  }

  /** Claude Code's own record that the server's OAuth flow is unfinished.
   *  Matched EXACTLY against the server id — the cache accumulates stale names. */
  function needsSignIn(serverId) {
    if (!serverId) return false;
    try {
      const cache = JSON.parse(readFileSync(join(claudeDir(), "mcp-needs-auth-cache.json"), "utf8"));
      return Object.hasOwn(cache, serverId);
    } catch {
      return false;
    }
  }

  function pluginRows() {
    try {
      return JSON.parse(readFileSync(join(claudeDir(), "plugins", "installed_plugins.json"), "utf8")).plugins?.[PLUGIN_ID];
    } catch {
      return undefined;
    }
  }

  /** Which `memecho-sync` the user has, per Claude Code's install records. */
  function installedPluginVersion() {
    const rows = pluginRows();
    return rows?.find((r) => r.scope === "user")?.version ?? rows?.[0]?.version ?? null;
  }

  /** The plugin's stdio bridge as an MCP server, for a harness that cannot
   *  sign in to the vault itself. The plugin registers it in Codex's and agy's
   *  user config; pi has no such entry, so StackBoard hands it to each pi
   *  session (`host.mcpServer`). null when the plugin is not installed. */
  function bridgeServer(harness) {
    const rows = pluginRows();
    const root = (rows?.find((r) => r.scope === "user") ?? rows?.[0])?.installPath;
    const script = root && join(root, "scripts", "memecho-sync.sh");
    if (!script || !existsSync(script)) return null;
    return { id: "memecho", transport: "stdio", command: script, args: ["--mcp", harness] };
  }

  /** What the marketplace is offering, read from its own checkout (the repo
   *  is private, and the checkout is what `claude plugin install` reads). */
  function availablePluginVersion() {
    try {
      const known = JSON.parse(readFileSync(join(claudeDir(), "plugins", "known_marketplaces.json"), "utf8"));
      const root = known[MARKETPLACE]?.installLocation;
      if (!root) return null;
      const market = JSON.parse(readFileSync(join(root, ".claude-plugin", "marketplace.json"), "utf8"));
      const source = market.plugins?.find((p) => p.name === "memecho-sync")?.source;
      if (!source) return null;
      const manifest = join(root, source, ".claude-plugin", "plugin.json");
      if (!existsSync(manifest)) return null;
      return JSON.parse(readFileSync(manifest, "utf8")).version ?? null;
    } catch {
      return null;
    }
  }

  /** The `memecho` server in Claude Code's USER config (`~/.claude.json`). */
  function userMcpServer() {
    try {
      return JSON.parse(readFileSync(join(homedir(), ".claude.json"), "utf8"))?.mcpServers?.memecho ?? null;
    } catch {
      return null;
    }
  }

  /** The whole picture in one read, shared by the probe, the job and the page. */
  async function state() {
    const url = memechoUrl();
    let unreachable = null;
    try {
      const res = await fetch(`${url}/api/health`, {
        signal: AbortSignal.timeout(6_000),
        headers: { accept: "application/json" },
      });
      if (!res.ok) unreachable = `HTTP ${res.status}`;
    } catch (err) {
      // A host behind the VPN drops the SYN rather than refusing it: timeout
      // as often as DNS, and both read the same — not there from here.
      unreachable = err instanceof Error ? err.message.slice(0, 160) : String(err);
    }
    const serverId =
      host.settings().mcp?.servers?.find((m) => m.id === "memecho")?.id ?? (userMcpServer() ? "memecho" : null);
    const touched = syncLogTouchedAt();
    const fresh = touched !== null && Math.floor(Date.now() / 1000) - touched < MEMECHO_SYNC_FRESH_SEC;
    const installedVersion = installedPluginVersion();
    const availableVersion = availablePluginVersion();
    return {
      url,
      unreachable,
      needsSignIn: needsSignIn(serverId),
      syncError: fresh ? lastSyncError() : null,
      installedVersion,
      availableVersion,
      updateAvailable: isNewerVersion(availableVersion, installedVersion),
    };
  }

  /** One sentence for whatever is wrong, worst first, or null. */
  function fault(s) {
    if (s.unreachable) return `vault unreachable — ${s.unreachable}`;
    if (s.needsSignIn) return "not signed in — the MCP sign-in has not been completed";
    if (s.syncError) return `auto-memory sync failing — ${s.syncError}`;
    return null;
  }

  /** The Status row. */
  async function check() {
    const s = await state();
    const f = fault(s);
    const version = s.installedVersion ? `memecho-sync ${s.installedVersion}` : "plugin not installed";
    return {
      ok: f === null,
      detail: f ?? `${s.url} · ${version}${s.updateAvailable ? ` (${s.availableVersion} available)` : ""}`,
      hint: f
        ? s.needsSignIn && !s.unreachable
          ? "Press Setup on the MemEcho card (Extensions), or call a memory_* tool in any session — either opens the sign-in."
          : s.unreachable
            ? "The vault is reached over the VPN — check it is up."
            : "See ~/.claude/memecho-sync.log."
        : s.updateAvailable
          ? autoUpdateEnabled()
            ? `${s.availableVersion} installs itself on the next hourly pass.`
            : `Auto-update is off — \`claude plugin update ${PLUGIN_ID}\` takes ${s.availableVersion}.`
          : undefined,
    };
  }

  /** "Have we ever said this?" — for the message said once per plugin
   *  VERSION rather than once per outage. Reads the hub's own table. */
  function saidBefore(prefix) {
    const row = host.db
      .prepare(`SELECT COUNT(*) AS n FROM notification WHERE type IN ('extension', 'memecho') AND title LIKE ?`)
      .get(`${prefix}%`);
    return row.n > 0;
  }

  /** `claude plugin …` through the login shell, for the PATH. */
  async function claudePlugin(args, timeoutMs) {
    const run = loginShellRun(`claude plugin ${args}`);
    const { stdout, stderr } = await exec(run.command, run.args, { timeout: timeoutMs });
    return `${stdout}${stderr}`.trim();
  }

  function knownMarketplace() {
    try {
      return Object.hasOwn(
        JSON.parse(readFileSync(join(claudeDir(), "plugins", "known_marketplaces.json"), "utf8")),
        MARKETPLACE
      );
    } catch {
      return false;
    }
  }

  /** The off switch's uninstall in flight, chained so two never overlap. */
  let uninstalling = Promise.resolve();

  /**
   * Connect — the setup step: the vault's MCP server (when the vault hands out
   * a sign-in client), the marketplace and the plugin. Each verb runs only when
   * Claude Code's own records say it is still needed: each rewrites
   * `~/.claude/settings.json`, and a locked one fails with EPERM even when
   * there was nothing to do.
   */
  async function install() {
    await uninstalling;
    const mcp = await connectMcp();
    const ours = !knownMarketplace();
    const added = availablePluginVersion()
      ? "marketplace already registered"
      : await claudePlugin(`marketplace add ${MARKETPLACE_REPO}`, 120_000);
    // So the off switch removes the marketplace only when it was ours to remove.
    if (ours && knownMarketplace()) host.setConfig({ marketplace_added: true });
    const installed = installedPluginVersion() ? "plugin already installed" : await claudePlugin(`install ${PLUGIN_ID}`, 180_000);
    return { version: installedPluginVersion(), output: `${added}\n${installed}\n${mcp}`.trim().slice(0, 1000) };
  }

  /** Whether Codex's / agy's `memecho` server is the one memecho-sync registered. */
  function pluginRegisteredIn(cli) {
    try {
      if (cli === "codex") {
        const toml = readFileSync(join(codexHome(), "config.toml"), "utf8");
        const block = toml.match(/^\[mcp_servers\.memecho\]\n([\s\S]*?)(?=^\[|$(?![\s\S]))/m)?.[1] ?? "";
        return /^command\s*=\s*"[^"]*memecho-sync\.sh"/m.test(block);
      }
      const cfg = JSON.parse(readFileSync(join(homedir(), ".gemini", "config", "mcp_config.json"), "utf8"));
      return String(cfg?.mcpServers?.memecho?.command ?? "").endsWith("memecho-sync.sh");
    } catch {
      return false;
    }
  }

  /**
   * The off switch (`host.onDisable`): take back what Connect put on this
   * machine — the plugin, the user-scope MCP server, the marketplace when
   * Connect registered it, and the bridge memecho-sync registered in Codex and
   * agy — through the same CLIs, so it reads as never installed. Its data
   * stays. A failure is said ONCE and cleared by the next clean run.
   */
  function uninstall() {
    return (uninstalling = uninstalling.then(async () => {
      // Off withdraws the watch job, so nothing would ever clear this row.
      host.clearNotify("extension", NOT_WORKING);
      const plan = memechoUninstallPlan({
        plugin: installedPluginVersion() !== null,
        marketplace: config().marketplace_added === true && knownMarketplace(),
        mcp: userMcpServer() !== null,
      });
      const steps = [...plan.map((args) => `claude ${args}`)];
      for (const cli of ["codex", "agy"]) if (pluginRegisteredIn(cli)) steps.push(`${cli} mcp remove memecho`);
      const failed = [];
      for (const step of steps) {
        try {
          const run = loginShellRun(step);
          await exec(run.command, run.args, { timeout: 60_000 });
        } catch (err) {
          // stderr first: execFile's message leads with the whole shell command.
          const why = err?.stderr?.trim() || (err instanceof Error ? err.message : String(err));
          failed.push(`${step}: ${why.slice(0, 160)}`);
        }
      }
      if (config().marketplace_added && !knownMarketplace()) host.setConfig({ marketplace_added: null });
      if (!failed.length) {
        host.clearNotify("extension", UNINSTALL_FAILED);
        return;
      }
      host.notify({ type: "extension", once: UNINSTALL_FAILED, title: `${UNINSTALL_FAILED} — ${failed.join("; ")}` });
    }));
  }

  /** Where `claude` lives, asked of a login shell, so the calls below take an
   *  argument LIST — what the vault answered is never spliced into a shell. */
  async function claudeBin() {
    const run = loginShellRun(process.platform === "win32" ? "(Get-Command claude).Source" : "command -v claude");
    const { stdout } = await exec(run.command, run.args, { timeout: 30_000 });
    const bin = stdout.trim().split(/\r?\n/).pop();
    if (!bin) throw new Error("claude is not on the login shell's PATH");
    return bin;
  }

  async function claudeCli(claude, args, env = {}) {
    const { stdout, stderr } = await exec(claude, args, { timeout: 60_000, env: { ...process.env, ...env } });
    return `${stdout}${stderr}`.trim();
  }

  /**
   * Point Claude Code at the vault's MCP endpoint and start its sign-in — when
   * the vault hands out a sign-in client (`GET <vault>/api/mcp-client`). A
   * client secret reaches Claude Code's secure storage ONLY through
   * `claude mcp add[-json] --client-secret`; it rides in MCP_CLIENT_SECRET. A
   * server already registered with the same URL and client is left alone:
   * re-adding drops its sign-in.
   */
  async function connectMcp() {
    let client;
    try {
      const res = await fetch(`${memechoUrl()}/api/mcp-client`, { signal: AbortSignal.timeout(10_000) });
      if (res.status === 404) return "MCP: this vault hands out no sign-in client (the plugin's server covers it)";
      if (!res.ok) return `MCP: the vault answered HTTP ${res.status}`;
      client = await res.json();
    } catch (err) {
      return `MCP: vault unreachable — ${err instanceof Error ? err.message : String(err)}`;
    }
    const { url, client_id: clientId, client_secret: secret } = client ?? {};
    if (typeof url !== "string" || !url.startsWith("https://") || typeof clientId !== "string" || typeof secret !== "string" || !secret) {
      return "MCP: the vault's /api/mcp-client answer is malformed";
    }
    const have = userMcpServer();
    const claude = await claudeBin();
    if (have?.url !== url || have?.oauth?.clientId !== clientId) {
      await claudeCli(claude, ["mcp", "remove", "-s", "user", "memecho"]).catch(() => "");
      // The JSON as an ARGUMENT: Claude Code refuses add-json from stdin inside
      // a session, and a host started by an agent inherits one.
      const server = JSON.stringify({ type: "http", url, oauth: { clientId } });
      await claudeCli(claude, ["mcp", "add-json", "-s", "user", "memecho", server, "--client-secret"], {
        MCP_CLIENT_SECRET: secret,
      });
    }
    if (!(await claudeCli(claude, ["mcp", "get", "memecho"])).includes("Needs authentication")) {
      return `MCP: ${url} registered and signed in`;
    }
    // Detached: the sign-in is the user's to finish in the browser. `claude mcp
    // login` refuses to run without a terminal, so script(1) lends it one.
    // ponytail: Windows has no script(1) — there the first `/mcp` signs in.
    if (process.platform === "win32") return `MCP: ${url} registered — run /mcp in a session to sign in`;
    const login =
      process.platform === "linux"
        ? ["-qec", `'${claude.replace(/'/g, `'\\''`)}' mcp login memecho`, "/dev/null"]
        : ["-q", "/dev/null", claude, "mcp", "login", "memecho"];
    spawn("script", login, { detached: true, stdio: "ignore" }).unref();
    return `MCP: ${url} registered — finish the sign-in in your browser`;
  }

  /**
   * The hourly pass: refresh the marketplace checkout, TAKE any update it finds
   * (the fleet does the running — `claude plugin update` is idempotent), then
   * announce a fault once per outage. It restarts nothing: an update applies
   * to the NEXT session.
   */
  async function watch(log) {
    try {
      await claudePlugin(`marketplace update ${MARKETPLACE}`, 60_000);
    } catch (err) {
      log(`marketplace refresh skipped: ${err instanceof Error ? err.message.slice(0, 120) : err}`);
    }
    let s = await state();
    if (s.updateAvailable && autoUpdateEnabled()) {
      const from = s.installedVersion;
      const to = s.availableVersion;
      try {
        log(await claudePlugin(`update ${PLUGIN_ID}`, 180_000));
        s = await state();
        if (s.installedVersion !== from) {
          host.notify({
            type: "extension",
            title: `MemEcho plugin updated to ${s.installedVersion} (was ${from ?? "—"}) — sessions started from now on use it`,
          });
        }
      } catch (err) {
        const why = err instanceof Error ? err.message.slice(0, 160) : String(err);
        log(`update to ${to} failed: ${why}`);
        // Once per version it could not take.
        const title = `MemEcho plugin ${to} could not be installed`;
        if (!saidBefore(title)) host.notify({ type: "extension", title: `${title} — ${why}` });
      }
    }
    const f = fault(s);
    log(f ? `MemEcho: ${f}` : `MemEcho ok · ${s.url} · memecho-sync ${s.installedVersion ?? "—"}`);
    if (f) {
      host.notify({
        type: "extension",
        once: NOT_WORKING,
        title: `${NOT_WORKING} — ${f}`,
        fix: {
          title: "Get MemEcho working again",
          detail:
            `MemEcho, the vault your sessions' auto-memory syncs to, is not working: ${f}. Its card on ` +
            "the Extensions page shows which check is failing, and its Setup reinstalls the plugin and " +
            "reconnects the vault. This closes on its own once it works again.",
          link: "/extensions",
        },
      });
    } else {
      host.clearNotify("extension", NOT_WORKING);
    }
  }

  /** A Save of the settings (`host.onConfig`): refuse a Vault URL that is not
   *  http(s), and point memecho-sync at it when it CHANGED — the form sends
   *  every field on every Save. */
  function onConfig(next, prev) {
    if (parseVaultUrl(next.url) === undefined) throw host.httpError("invalid_request", "Vault URL must be an http(s) URL");
    const after = configuredVaultUrl(next);
    if (after !== configuredVaultUrl(prev)) writeSyncUrl(after);
  }

  return { memechoUrl, state, check, install, uninstall, watch, onConfig, bridgeServer };
}
