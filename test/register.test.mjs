// register() against a fake host, in a fake $HOME: every seam is registered,
// the Vault URL hook refuses junk and points memecho-sync at a change, the
// page is the vault, and only pi gets the bridge.
import test from "node:test";
import assert from "node:assert/strict";
import { mkdirSync, mkdtempSync, readFileSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

const home = mkdtempSync(join(tmpdir(), "memecho-ext-"));
process.env.HOME = home;

const { register } = await import("../index.mjs");

function fakeHost() {
  const reg = { checks: new Map(), jobs: [], routes: new Map(), pages: new Map(), notes: [], cleared: [] };
  let config = {};
  const host = {
    id: "memecho",
    log: () => {},
    config: () => config,
    setConfig: (patch) => (config = { ...config, ...patch }),
    settings: () => ({ mcp: { servers: [] } }),
    check: (c) => reg.checks.set(c.id, c),
    job: (j) => reg.jobs.push(j),
    route: (m, p, fn) => reg.routes.set(`${m} ${p}`, fn),
    page: (id, fn) => reg.pages.set(id, fn),
    notify: (n) => reg.notes.push(n),
    clearNotify: (type, once) => reg.cleared.push([type, once]),
    onConfig: (fn) => (reg.onConfig = fn),
    onDisable: (fn) => (reg.onDisable = fn),
    mcpServer: (fn) => (reg.mcpServer = fn),
    httpError: (code, message) => Object.assign(new Error(message), { code }),
  };
  return { host, reg, setConfig: host.setConfig };
}

test("register wires the probe, job, Connect route, hooks, bridge and page", async () => {
  const { host, reg, setConfig } = fakeHost();
  register(host);

  assert.deepEqual([...reg.checks.keys()], ["vault"]);
  assert.deepEqual(reg.jobs.map((j) => [j.id, j.schedule]), [["watch", "17 * * * *"]]);
  assert.deepEqual([...reg.routes.keys()], ["POST install"], "Connect is POST-only");
  assert.equal(typeof reg.onDisable, "function");

  // The page is the vault, at the default until a Vault URL says otherwise.
  assert.deepEqual(await reg.pages.get("vault")({ query: {} }), [{ type: "web", url: "https://memecho.ppvnx.com/" }]);
  setConfig({ url: "https://vault.example.invalid" });
  assert.deepEqual(await reg.pages.get("vault")({ query: {} }), [{ type: "web", url: "https://vault.example.invalid/" }]);

  // A Vault URL that is not http(s) is refused — it lands in a file the
  // memecho-sync hooks SOURCE as shell.
  assert.throws(() => reg.onConfig({ url: "javascript:alert(1)" }, {}), /http\(s\)/);
  // A change points memecho-sync at it; an unchanged Save leaves the conf alone.
  mkdirSync(join(home, ".claude"), { recursive: true });
  reg.onConfig({ url: "https://vault.example.invalid/" }, {});
  const conf = join(home, ".claude", "memecho-sync.conf");
  assert.match(readFileSync(conf, "utf8"), /MEMECHO_URL='https:\/\/vault\.example\.invalid'/);
  writeFileSync(conf, "# by hand\n");
  reg.onConfig({ url: "https://vault.example.invalid" }, { url: "https://vault.example.invalid" });
  assert.equal(readFileSync(conf, "utf8"), "# by hand\n", "a Save that changed nothing keeps a hand edit");

  // Only pi gets the bridge, and only once the plugin is installed.
  assert.equal(reg.mcpServer({ harness: "pi" }), null, "no plugin, no bridge");
  const root = join(home, "plugin");
  mkdirSync(join(root, "scripts"), { recursive: true });
  writeFileSync(join(root, "scripts", "memecho-sync.sh"), "#!/bin/sh\n");
  mkdirSync(join(home, ".claude", "plugins"), { recursive: true });
  writeFileSync(
    join(home, ".claude", "plugins", "installed_plugins.json"),
    JSON.stringify({ plugins: { "memecho-sync@memecho": [{ scope: "user", version: "1.2.3", installPath: root }] } })
  );
  assert.deepEqual(reg.mcpServer({ harness: "pi" }), {
    id: "memecho",
    transport: "stdio",
    command: join(root, "scripts", "memecho-sync.sh"),
    args: ["--mcp", "pi"],
  });
  assert.equal(reg.mcpServer({ harness: "claude" }), null, "Claude carries it in the plugin itself");

  // The probe: an unreachable vault is the fault it names first.
  const row = await reg.checks.get("vault").run();
  assert.equal(row.ok, false);
  assert.match(row.detail, /vault unreachable/);
});
