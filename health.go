package main

// The fiddly decisions behind the watch job — how recent a sync-log failure has to be to be happening
// NOW, whether a plugin release is newer than the one installed, what a Vault URL may be, and what the
// off switch runs. (When a failing vault is worth saying out loud is the host's notify `once`.)
//
// Pure functions: every one is an off-by-one magnet and must be testable with no host, no files and no
// network.

import (
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// syncFreshSec is how recently the sync log must have been touched for the failure to be happening NOW
// rather than last Tuesday. Two sweeps of the hourly job.
const syncFreshSec = 7200

// isNewerVersion: is latest a newer plugin release than installed?
//
// Numeric-segment compare, shorter side zero-padded, so 0.10.0 beats 0.9.1 — which a string compare
// gets backwards, and which is exactly the step MemEcho stood on (0.9.1, seven releases cached). A
// segment that is not a plain number compares as 0, and an unreadable ("") version on either side is
// "nothing to say" rather than a false prompt.
func isNewerVersion(latest, installed string) bool {
	if strings.TrimSpace(latest) == "" || strings.TrimSpace(installed) == "" {
		return false
	}
	parts := func(v string) []float64 {
		var out []float64
		for _, s := range strings.Split(strings.TrimSpace(v), ".") {
			n := 0.0
			if s != "" && strings.Trim(s, "0123456789") == "" {
				n, _ = strconv.ParseFloat(s, 64)
			}
			out = append(out, n)
		}
		return out
	}
	a, b := parts(latest), parts(installed)
	for i := 0; i < max(len(a), len(b)); i++ {
		var x, y float64
		if i < len(a) {
			x = a[i]
		}
		if i < len(b) {
			y = b[i]
		}
		if x != y {
			return x > y
		}
	}
	return false
}

// parseVaultURL is the Vault URL field as typed: the URL with no trailing slash, "" when it is blank
// (follow the MCP server / the default), or ok=false when it is not an http(s) URL at all — which
// onConfig refuses, because the value is also written into a file the memecho-sync hooks SOURCE as
// shell.
func parseVaultURL(raw any) (u string, ok bool) {
	s, _ := raw.(string)
	if s = strings.TrimSpace(s); s == "" {
		return "", true
	}
	p, err := url.Parse(s)
	if err != nil || (p.Scheme != "https" && p.Scheme != "http") || p.Host == "" {
		return "", false
	}
	p.Host = strings.ToLower(p.Host)
	return strings.TrimRight(p.String(), "/"), true
}

var syncURLLine = regexp.MustCompile(`^\s*(export\s+)?MEMECHO_URL=`)

// withSyncURL is memecho-sync's conf (~/.claude/memecho-sync.conf, plain KEY=value lines its launcher
// sources with `set -a`) with MEMECHO_URL set to u, or removed when u is "" so the plugin falls back to
// its own default. Every other line is kept. Single-quoted, so nothing in the value can run.
func withSyncURL(conf, u string) string {
	var kept []string
	for _, l := range strings.Split(conf, "\n") {
		if !syncURLLine.MatchString(l) {
			kept = append(kept, l)
		}
	}
	for len(kept) > 0 && kept[len(kept)-1] == "" {
		kept = kept[:len(kept)-1]
	}
	if u != "" {
		kept = append(kept, "MEMECHO_URL='"+strings.ReplaceAll(u, "'", `'\''`)+"'")
	}
	if len(kept) == 0 {
		return ""
	}
	return strings.Join(kept, "\n") + "\n"
}

// uninstallPlan is what switching MemEcho OFF runs — the `claude …` arguments that take back what its
// setup put on this machine, each only when it is there (a verb with nothing to do still rewrites
// ~/.claude/settings.json). Plugin first, with --keep-data, so a re-enable is lossless; the marketplace
// only when Connect registered it, because a marketplace can carry plugins the user installed from it
// by hand. Constants only: these reach a login-shell command string.
func uninstallPlan(plugin, marketplace, mcp bool) []string {
	var plan []string
	if plugin {
		plan = append(plan, "plugin uninstall --keep-data "+pluginID)
	}
	if marketplace {
		plan = append(plan, "plugin marketplace remove "+marketplaceName)
	}
	if mcp {
		plan = append(plan, "mcp remove -s user memecho")
	}
	return plan
}
