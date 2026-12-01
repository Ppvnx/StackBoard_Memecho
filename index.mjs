/**
 * StackBoard's MemEcho extension — the memory vault's probe, watch job,
 * Connect step, off-switch uninstall and Toolbox page. See memecho.mjs.
 */
import { createMemecho } from "./memecho.mjs";

export function register(host) {
  const memecho = createMemecho(host);

  host.check({ id: "vault", label: "MemEcho", run: () => memecho.check() });

  // Hourly: that is also the announce window — a faster pass would only
  // re-read the same files and be told to stay quiet.
  host.job({ id: "watch", name: "MemEcho watch", schedule: "17 * * * *", run: (log) => memecho.watch(log) });

  // The setup step's button. POST only: an install must never be one
  // navigation (a link, a prefetch, a stray GET) away.
  host.route("POST", "install", () => memecho.install());

  host.onConfig((next, prev) => memecho.onConfig(next, prev));
  host.onDisable(() => memecho.uninstall());

  // Codex and agy get the plugin's bridge from their own user config; pi has
  // none, so it rides each pi session. A server the session already resolves
  // as `memecho` (a preset's OAuth one) wins.
  host.mcpServer(({ harness }) => (harness === "pi" ? memecho.bridgeServer("pi") : null));

  // The vault IS the page: drawn in place on macOS, the browser's sheet on a
  // phone. Its health is the Status row's job, not a second copy here.
  host.page("vault", () => [{ type: "web", url: `${memecho.memechoUrl()}/` }]);
}
