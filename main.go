// StackBoard's MemEcho extension — the memory vault's probe, watch job, Connect step, off-switch
// uninstall and Toolbox page. See memecho.go.
package main

import (
	"context"

	"github.com/Ppvnx/StackBoard_Server/extension"
)

func main() { extension.Run(register) }

func register(h *extension.Host) error {
	m := &memecho{h: h}

	h.Check("vault", "MemEcho", m.check)

	// Hourly: that is also the announce window — a faster pass would only re-read the same files and be
	// told to stay quiet.
	h.Job("watch", "MemEcho watch", "17 * * * *", m.watch)

	// The setup step's button. POST only: an install must never be one navigation (a link, a prefetch,
	// a stray GET) away.
	h.Route("POST", "install", func(ctx context.Context, _ extension.Request) (any, error) { return m.install(ctx) })

	h.OnConfig(m.onConfig)
	h.OnDisable(m.uninstall)

	// Codex and agy get the plugin's bridge from their own user config; pi has none, so it rides each pi
	// session. A server the session already resolves as `memecho` (a preset's OAuth one) wins.
	h.MCPServer(func(harness string) (any, error) {
		if harness != "pi" {
			return nil, nil
		}
		return bridgeServer("pi"), nil
	})

	// The vault IS the page: drawn in place on macOS, the browser's sheet on a phone. Its health is the
	// Status row's job, not a second copy here.
	h.Page("vault", func(context.Context, map[string]any) (any, error) {
		return []map[string]any{{"type": "web", "url": m.memechoURL() + "/"}}, nil
	})
	return nil
}
