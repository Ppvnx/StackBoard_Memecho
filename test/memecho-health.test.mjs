/**
 * The MemEcho watch job's version compare, with no host (lib/memecho_health.mjs).
 *
 * The kind that ships broken and stays broken quietly: a compare that sorts as
 * a string stops prompting exactly at 0.10.0. (How often a broken vault says
 * so is `createNotification`'s `once` now — test/notify-once.test.mjs.)
 */
import assert from "node:assert/strict";
import { describe, it } from "node:test";
import { isNewerVersion, memechoUninstallPlan, parseVaultUrl, withSyncUrl } from "../memecho_health.mjs";

describe("isNewerVersion", () => {
  it("compares segments numerically, not as text", () => {
    // The step MemEcho is standing on: a string compare puts 0.10.0 BELOW
    // 0.9.1 and the update prompt goes silent for good.
    assert.equal(isNewerVersion("0.10.0", "0.9.1"), true);
    assert.equal(isNewerVersion("0.9.1", "0.10.0"), false);
    assert.equal(isNewerVersion("1.0.0", "0.99.99"), true);
  });

  it("is false for the same version, in either spelling of it", () => {
    assert.equal(isNewerVersion("0.9.1", "0.9.1"), false);
    assert.equal(isNewerVersion("1.0", "1.0.0"), false);
    assert.equal(isNewerVersion("1.0.0", "1.0"), false);
  });

  it("takes a longer version seriously", () => {
    assert.equal(isNewerVersion("1.0.1", "1.0"), true);
  });

  // A version this cannot read is "nothing to say": the alternative is a
  // notification prompting an update that does not exist.
  it("never prompts on a version it cannot read", () => {
    for (const bad of [null, undefined, "", "   ", 9, {}]) {
      assert.equal(isNewerVersion(bad, "0.9.1"), false);
      assert.equal(isNewerVersion("0.9.1", bad), false);
    }
  });
});

describe("the Vault URL → memecho-sync's conf", () => {
  it("parses a typed URL, blank as null, anything else as undefined", () => {
    assert.equal(parseVaultUrl(" https://memecho.ppvnx.com/ "), "https://memecho.ppvnx.com");
    assert.equal(parseVaultUrl(""), null);
    assert.equal(parseVaultUrl(undefined), null);
    assert.equal(parseVaultUrl("memecho.ppvnx.com"), undefined);
    assert.equal(parseVaultUrl("file:///etc/passwd"), undefined);
  });

  it("sets MEMECHO_URL and keeps every other line", () => {
    const conf = "MEMECHO_TOKEN=abc\nMEMECHO_URL=https://old\nMEMECHO_PYTHON=python3\n";
    assert.equal(
      withSyncUrl(conf, "https://memecho.ppvnx.com"),
      "MEMECHO_TOKEN=abc\nMEMECHO_PYTHON=python3\nMEMECHO_URL='https://memecho.ppvnx.com'\n",
    );
    assert.equal(withSyncUrl("", "https://x"), "MEMECHO_URL='https://x'\n");
  });

  it("removes the line when the field is cleared", () => {
    assert.equal(withSyncUrl("export MEMECHO_URL=https://old\nMEMECHO_TOKEN=abc\n", null), "MEMECHO_TOKEN=abc\n");
    assert.equal(withSyncUrl("MEMECHO_URL='https://old'\n", null), "");
  });

  it("quotes the value — the launcher SOURCES this file as shell", () => {
    assert.equal(withSyncUrl("", "https://x/a'b"), "MEMECHO_URL='https://x/a'\\''b'\n");
  });
});

describe("switching MemEcho off — what it uninstalls", () => {
  it("takes back each piece the setup put there, plugin first and its data kept", () => {
    assert.deepEqual(memechoUninstallPlan({ plugin: true, marketplace: true, mcp: true }), [
      "plugin uninstall --keep-data memecho-sync@memecho",
      "plugin marketplace remove memecho",
      "mcp remove -s user memecho",
    ]);
  });

  // A marketplace the user registered by hand can carry their own plugins.
  it("leaves a marketplace StackBoard did not register", () => {
    assert.deepEqual(memechoUninstallPlan({ plugin: true, marketplace: false, mcp: true }), [
      "plugin uninstall --keep-data memecho-sync@memecho",
      "mcp remove -s user memecho",
    ]);
  });

  // Every verb rewrites ~/.claude/settings.json even with nothing to do.
  it("runs nothing when nothing is installed", () => {
    assert.deepEqual(memechoUninstallPlan({ plugin: false, marketplace: false, mcp: false }), []);
  });
});
