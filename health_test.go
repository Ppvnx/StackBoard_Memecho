package main

// The watch job's version compare and the Vault URL → memecho-sync conf, with no host.
//
// The kind that ships broken and stays broken quietly: a compare that sorts as a string stops
// prompting exactly at 0.10.0.

import (
	"reflect"
	"testing"
)

func TestIsNewerVersion(t *testing.T) {
	for _, c := range []struct {
		latest, installed string
		want              bool
	}{
		// The step MemEcho stood on: a string compare puts 0.10.0 BELOW 0.9.1 and the update prompt
		// goes silent for good.
		{"0.10.0", "0.9.1", true},
		{"0.9.1", "0.10.0", false},
		{"1.0.0", "0.99.99", true},
		// The same version, in either spelling of it.
		{"0.9.1", "0.9.1", false},
		{"1.0", "1.0.0", false},
		{"1.0.0", "1.0", false},
		// A longer version, taken seriously.
		{"1.0.1", "1.0", true},
		// A version it cannot read is "nothing to say": the alternative is a notification prompting an
		// update that does not exist.
		{"", "0.9.1", false},
		{"0.9.1", "", false},
		{"   ", "0.9.1", false},
		{"0.9.1", "   ", false},
	} {
		if got := isNewerVersion(c.latest, c.installed); got != c.want {
			t.Errorf("isNewerVersion(%q, %q) = %v", c.latest, c.installed, got)
		}
	}
}

func TestVaultURL(t *testing.T) {
	// A typed URL, blank as "", anything else refused.
	for _, c := range []struct {
		raw  any
		want string
		ok   bool
	}{
		{" https://memecho.ppvnx.com/ ", "https://memecho.ppvnx.com", true},
		{"", "", true},
		{nil, "", true},
		{"memecho.ppvnx.com", "", false},
		{"file:///etc/passwd", "", false},
		{"javascript:alert(1)", "", false},
	} {
		if got, ok := parseVaultURL(c.raw); got != c.want || ok != c.ok {
			t.Errorf("parseVaultURL(%q) = %q %v", c.raw, got, ok)
		}
	}

	// MEMECHO_URL is set and every other line kept.
	conf := "MEMECHO_TOKEN=abc\nMEMECHO_URL=https://old\nMEMECHO_PYTHON=python3\n"
	if got := withSyncURL(conf, "https://memecho.ppvnx.com"); got != "MEMECHO_TOKEN=abc\nMEMECHO_PYTHON=python3\nMEMECHO_URL='https://memecho.ppvnx.com'\n" {
		t.Errorf("set = %q", got)
	}
	if got := withSyncURL("", "https://x"); got != "MEMECHO_URL='https://x'\n" {
		t.Errorf("fresh = %q", got)
	}
	// The line goes when the field is cleared.
	if got := withSyncURL("export MEMECHO_URL=https://old\nMEMECHO_TOKEN=abc\n", ""); got != "MEMECHO_TOKEN=abc\n" {
		t.Errorf("cleared = %q", got)
	}
	if got := withSyncURL("MEMECHO_URL='https://old'\n", ""); got != "" {
		t.Errorf("cleared to nothing = %q", got)
	}
	// Quoted — the launcher SOURCES this file as shell.
	if got := withSyncURL("", "https://x/a'b"); got != "MEMECHO_URL='https://x/a'\\''b'\n" {
		t.Errorf("quoted = %q", got)
	}
}

func TestUninstallPlan(t *testing.T) {
	// Each piece the setup put there, plugin first and its data kept.
	if got := uninstallPlan(true, true, true); !reflect.DeepEqual(got, []string{
		"plugin uninstall --keep-data memecho-sync@memecho", "plugin marketplace remove memecho", "mcp remove -s user memecho"}) {
		t.Errorf("all = %q", got)
	}
	// A marketplace the user registered by hand can carry their own plugins.
	if got := uninstallPlan(true, false, true); !reflect.DeepEqual(got, []string{
		"plugin uninstall --keep-data memecho-sync@memecho", "mcp remove -s user memecho"}) {
		t.Errorf("not ours = %q", got)
	}
	// Every verb rewrites ~/.claude/settings.json even with nothing to do.
	if got := uninstallPlan(false, false, false); len(got) != 0 {
		t.Errorf("nothing = %q", got)
	}
}
