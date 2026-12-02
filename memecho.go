package main

// MemEcho — somebody watching the memory vault. Ported from StackBoard's `lib/memecho.ts` when MemEcho
// left the core for this extension (then to Go from this repo's memecho.mjs); the reasoning in the
// comments is the original's (more of it in NOTES.md).
//
// The vault itself is not StackBoard's: agents reach it through a `memecho` MCP server (a team preset
// ships one), and the user's auto-memory is a write-through cache of it kept by the `memecho-sync`
// Claude Code PLUGIN. What this owns is the third thing neither of them has:
//
//   - a Status probe, because the sync's only failure channel is a log file nobody opens;
//   - an hourly job that says so out loud ONCE per outage, and takes a newer `memecho-sync` release when
//     one appears;
//   - Connect (the setup step), which installs the plugin and the vault's MCP server, and the off
//     switch, which takes them back.
//
// Every read is of a FILE on this machine; the probe spawns nothing and dials nothing but the vault's
// own /api/health.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Ppvnx/StackBoard_Server/extension"
)

const (
	// pluginID is the plugin's id in Claude Code's own records — `<plugin>@<marketplace>`.
	pluginID        = "memecho-sync@memecho"
	marketplaceName = "memecho"
	// marketplaceRepo is the marketplace's repo, for Connect. `claude plugin marketplace add` takes
	// owner/repo and clones it itself.
	marketplaceRepo = "Ppvnx/MemEcho"
	// defaultVaultURL is where the vault lives when neither the Vault URL nor a `memecho` MCP server
	// says otherwise.
	defaultVaultURL = "https://memecho.ppvnx.com"

	// The prefixes of the standing-fault notifications (`once`).
	notWorking      = "MemEcho is not working"
	uninstallFailed = "MemEcho could not be uninstalled"

	// updateFailureSaid is the config key holding the last plugin version whose failed update was
	// announced: that message is said once per VERSION, not once per outage.
	updateFailureSaid = "update_failure_said"
)

func home() string {
	h, _ := os.UserHomeDir()
	return h
}

func claudeDir() string { return filepath.Join(home(), ".claude") }

func codexHome() string {
	if c := strings.TrimSpace(os.Getenv("CODEX_HOME")); c != "" {
		return c
	}
	return filepath.Join(home(), ".codex")
}

// loginShellRun is how to run ONE command through the user's login shell — a host launched from the
// installed .app is a launchd child whose PATH has no `claude`. Only for commands built from the
// constants in this file: it is a shell STRING on POSIX. (StackBoard's platform.LoginShellRun.)
func loginShellRun(command string) (string, []string) {
	if runtime.GOOS == "windows" {
		return "powershell.exe", []string{"-NoLogo", "-NonInteractive", "-Command", command}
	}
	sh := os.Getenv("SHELL")
	if sh == "" {
		sh = "/bin/zsh"
	}
	return sh, []string{"-lc", command}
}

// run runs name with args and extra env, bounded by timeout, and answers its stdout and stderr. A
// failure's error is what it said on stderr, else the exit status.
func run(ctx context.Context, timeout time.Duration, env []string, name string, args ...string) (string, string, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = append(os.Environ(), env...)
	cmd.WaitDelay = 5 * time.Second // a grandchild holding the pipes must not outlive the timeout
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			err = errors.New(msg)
		}
	}
	return stdout.String(), stderr.String(), err
}

// readJSON decodes a file into v; false when it is missing or unreadable.
func readJSON(path string, v any) bool {
	b, err := os.ReadFile(path)
	return err == nil && json.Unmarshal(b, v) == nil
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// clip is s cut to n characters.
func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

type memecho struct {
	h *extension.Host
	// uninstalling is held by the off switch's uninstall, so two never overlap and Connect waits for one.
	uninstalling sync.Mutex
}

// configuredVaultURL is the extension's own Vault URL field, or "" when it is blank (or not a URL).
func configuredVaultURL(cfg map[string]any) string {
	u, _ := parseVaultURL(cfg["url"])
	return u
}

// mcpMemecho is the `memecho` server in settings.mcp.servers, or nil.
func mcpMemecho(settings map[string]any) map[string]any {
	mcp, _ := settings["mcp"].(map[string]any)
	servers, _ := mcp["servers"].([]any)
	for _, s := range servers {
		if srv, _ := s.(map[string]any); srv != nil && srv["id"] == "memecho" {
			return srv
		}
	}
	return nil
}

var mcpPath = regexp.MustCompile(`/api/mcp/?$`)

// memechoURL is where the vault lives: the Vault URL, else the host of the `memecho` MCP server a team
// preset ships, else the default.
func (m *memecho) memechoURL() string {
	u := configuredVaultURL(m.h.Config())
	if u == "" {
		u, _ = mcpMemecho(m.h.Settings())["url"].(string)
	}
	if u == "" {
		u = defaultVaultURL
	}
	return strings.TrimSuffix(mcpPath.ReplaceAllString(u, ""), "/")
}

// writeSyncURL points memecho-sync at u (its own conf file, sourced by every hook it runs), or back at
// its default when "". Only on a CHANGE of the Vault URL, so a line written by hand survives every other
// Save.
func writeSyncURL(u string) error {
	file := filepath.Join(claudeDir(), "memecho-sync.conf")
	conf, _ := os.ReadFile(file) // no conf yet — the plugin's own defaults are in force
	next := withSyncURL(string(conf), u)
	if next == string(conf) {
		return nil
	}
	return os.WriteFile(file, []byte(next), 0o600)
}

// autoUpdateEnabled: default YES — the point of the watch job is that nobody runs a command.
func (m *memecho) autoUpdateEnabled() bool {
	on, ok := m.h.Config()["auto_update"].(bool)
	return !ok || on
}

// syncLogTouchedAt: the sync log is ERROR-ONLY, so "recently touched" IS "recently failing".
func syncLogTouchedAt() (int64, bool) {
	st, err := os.Stat(filepath.Join(claudeDir(), "memecho-sync.log"))
	if err != nil {
		return 0, false
	}
	return st.ModTime().Unix(), true
}

var syncPrefix = regexp.MustCompile(`^memecho-sync:\s*`)

func lastSyncError() string {
	b, err := os.ReadFile(filepath.Join(claudeDir(), "memecho-sync.log"))
	if err != nil {
		return ""
	}
	last := ""
	for _, l := range strings.Split(string(b), "\n") {
		if strings.TrimSpace(l) != "" {
			last = l
		}
	}
	return clip(syncPrefix.ReplaceAllString(last, ""), 160)
}

// needsSignIn is Claude Code's own record that the server's OAuth flow is unfinished. Matched EXACTLY
// against the server id — the cache accumulates stale names.
func needsSignIn(serverID string) bool {
	if serverID == "" {
		return false
	}
	var cache map[string]any
	if !readJSON(filepath.Join(claudeDir(), "mcp-needs-auth-cache.json"), &cache) {
		return false
	}
	_, ok := cache[serverID]
	return ok
}

type pluginRow struct {
	Scope       string `json:"scope"`
	Version     string `json:"version"`
	InstallPath string `json:"installPath"`
}

func pluginRows() []pluginRow {
	var f struct {
		Plugins map[string][]pluginRow `json:"plugins"`
	}
	readJSON(filepath.Join(claudeDir(), "plugins", "installed_plugins.json"), &f)
	return f.Plugins[pluginID]
}

// userRow is the user-scope row, else the first.
func userRow(rows []pluginRow) *pluginRow {
	if i := slices.IndexFunc(rows, func(r pluginRow) bool { return r.Scope == "user" }); i >= 0 {
		return &rows[i]
	}
	if len(rows) > 0 {
		return &rows[0]
	}
	return nil
}

// installedPluginVersion is which memecho-sync the user has, per Claude Code's install records ("" =
// none).
func installedPluginVersion() string {
	rows := pluginRows()
	if r := userRow(rows); r != nil && r.Version != "" {
		return r.Version
	}
	if len(rows) > 0 {
		return rows[0].Version
	}
	return ""
}

// bridgeServer is the plugin's stdio bridge as an MCP server, for a harness that cannot sign in to the
// vault itself. The plugin registers it in Codex's and agy's user config; pi has no such entry, so
// StackBoard hands it to each pi session (MCPServer). nil when the plugin is not installed.
func bridgeServer(harness string) any {
	r := userRow(pluginRows())
	if r == nil || r.InstallPath == "" {
		return nil
	}
	script := filepath.Join(r.InstallPath, "scripts", "memecho-sync.sh")
	if !exists(script) {
		return nil
	}
	return map[string]any{"id": "memecho", "transport": "stdio", "command": script, "args": []string{"--mcp", harness}}
}

func knownMarketplaces() (map[string]json.RawMessage, bool) {
	var known map[string]json.RawMessage
	ok := readJSON(filepath.Join(claudeDir(), "plugins", "known_marketplaces.json"), &known)
	return known, ok
}

func knownMarketplace() bool {
	known, _ := knownMarketplaces()
	_, ok := known[marketplaceName]
	return ok
}

// availablePluginVersion is what the marketplace is offering, read from its own checkout (the repo is
// private, and the checkout is what `claude plugin install` reads). "" when it cannot say.
func availablePluginVersion() string {
	known, _ := knownMarketplaces()
	var mk struct {
		InstallLocation string `json:"installLocation"`
	}
	if json.Unmarshal(known[marketplaceName], &mk) != nil || mk.InstallLocation == "" {
		return ""
	}
	var market struct {
		Plugins []struct {
			Name   string `json:"name"`
			Source any    `json:"source"`
		} `json:"plugins"`
	}
	if !readJSON(filepath.Join(mk.InstallLocation, ".claude-plugin", "marketplace.json"), &market) {
		return ""
	}
	for _, p := range market.Plugins {
		if source, _ := p.Source.(string); p.Name == "memecho-sync" && source != "" {
			var manifest struct {
				Version string `json:"version"`
			}
			readJSON(filepath.Join(mk.InstallLocation, source, ".claude-plugin", "plugin.json"), &manifest)
			return manifest.Version
		}
	}
	return ""
}

// userMcpServer is the `memecho` server in Claude Code's USER config (~/.claude.json), or nil.
func userMcpServer() map[string]any {
	var cfg struct {
		McpServers map[string]map[string]any `json:"mcpServers"`
	}
	readJSON(filepath.Join(home(), ".claude.json"), &cfg)
	return cfg.McpServers["memecho"]
}

type state struct {
	url, unreachable, syncError        string
	needsSignIn, updateAvailable       bool
	installedVersion, availableVersion string
}

// reason is an HTTP failure as one line: a *url.Error without its `Get "<url>":` lead.
func reason(err error) string {
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	return err.Error()
}

// state is the whole picture in one read, shared by the probe and the job.
func (m *memecho) state(ctx context.Context) state {
	s := state{url: m.memechoURL()}
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", s.url+"/api/health", nil)
	req.Header.Set("Accept", "application/json")
	if res, err := http.DefaultClient.Do(req); err != nil {
		// A host behind the VPN drops the SYN rather than refusing it: timeout as often as DNS, and
		// both read the same — not there from here.
		s.unreachable = clip(reason(err), 160)
	} else {
		res.Body.Close()
		if res.StatusCode < 200 || res.StatusCode > 299 {
			s.unreachable = fmt.Sprintf("HTTP %d", res.StatusCode)
		}
	}
	serverID := ""
	if mcpMemecho(m.h.Settings()) != nil || userMcpServer() != nil {
		serverID = "memecho"
	}
	s.needsSignIn = needsSignIn(serverID)
	if touched, ok := syncLogTouchedAt(); ok && time.Now().Unix()-touched < syncFreshSec {
		s.syncError = lastSyncError()
	}
	s.installedVersion, s.availableVersion = installedPluginVersion(), availablePluginVersion()
	s.updateAvailable = isNewerVersion(s.availableVersion, s.installedVersion)
	return s
}

// fault is one sentence for whatever is wrong, worst first, or "".
func (s state) fault() string {
	switch {
	case s.unreachable != "":
		return "vault unreachable — " + s.unreachable
	case s.needsSignIn:
		return "not signed in — the MCP sign-in has not been completed"
	case s.syncError != "":
		return "auto-memory sync failing — " + s.syncError
	}
	return ""
}

// check is the Status row.
func (m *memecho) check(ctx context.Context) (any, error) {
	s := m.state(ctx)
	f := s.fault()
	if f != "" {
		hint := "See ~/.claude/memecho-sync.log."
		if s.needsSignIn && s.unreachable == "" {
			hint = "Press Setup on the MemEcho card (Extensions), or call a memory_* tool in any session — either opens the sign-in."
		} else if s.unreachable != "" {
			hint = "The vault is reached over the VPN — check it is up."
		}
		return map[string]any{"ok": false, "detail": f, "hint": hint}, nil
	}
	version := "plugin not installed"
	if s.installedVersion != "" {
		version = "memecho-sync " + s.installedVersion
	}
	row := map[string]any{"ok": true, "detail": s.url + " · " + version}
	if s.updateAvailable {
		row["detail"] = row["detail"].(string) + " (" + s.availableVersion + " available)"
		row["hint"] = s.availableVersion + " installs itself on the next hourly pass."
		if !m.autoUpdateEnabled() {
			row["hint"] = "Auto-update is off — `claude plugin update " + pluginID + "` takes " + s.availableVersion + "."
		}
	}
	return row, nil
}

// claudePlugin is `claude plugin …` through the login shell, for the PATH.
func claudePlugin(ctx context.Context, args string, timeout time.Duration) (string, error) {
	sh, argv := loginShellRun("claude plugin " + args)
	stdout, stderr, err := run(ctx, timeout, nil, sh, argv...)
	return strings.TrimSpace(stdout + stderr), err
}

// install is Connect — the setup step: the vault's MCP server (when the vault hands out a sign-in
// client), the marketplace and the plugin. Each verb runs only when Claude Code's own records say it
// is still needed: each rewrites ~/.claude/settings.json, and a locked one fails with EPERM even when
// there was nothing to do.
func (m *memecho) install(ctx context.Context) (any, error) {
	m.uninstalling.Lock() // an off switch's uninstall in flight finishes first
	m.uninstalling.Unlock()
	mcp, err := m.connectMcp(ctx)
	if err != nil {
		return nil, err
	}
	ours := !knownMarketplace()
	added := "marketplace already registered"
	if availablePluginVersion() == "" {
		if added, err = claudePlugin(ctx, "marketplace add "+marketplaceRepo, 2*time.Minute); err != nil {
			return nil, err
		}
	}
	// So the off switch removes the marketplace only when it was ours to remove.
	if ours && knownMarketplace() {
		if err := m.h.SetConfig(map[string]any{"marketplace_added": true}); err != nil {
			return nil, err
		}
	}
	installed := "plugin already installed"
	if installedPluginVersion() == "" {
		if installed, err = claudePlugin(ctx, "install "+pluginID, 3*time.Minute); err != nil {
			return nil, err
		}
	}
	var version any
	if v := installedPluginVersion(); v != "" {
		version = v
	}
	return map[string]any{"version": version, "output": clip(strings.TrimSpace(added+"\n"+installed+"\n"+mcp), 1000)}, nil
}

var codexBlockCommand = regexp.MustCompile(`(?m)^command\s*=\s*"[^"]*memecho-sync\.sh"`)

// pluginRegisteredIn: is Codex's / agy's `memecho` server the one memecho-sync registered?
func pluginRegisteredIn(cli string) bool {
	if cli == "codex" {
		b, err := os.ReadFile(filepath.Join(codexHome(), "config.toml"))
		if err != nil {
			return false
		}
		lines := strings.Split(string(b), "\n")
		for i, l := range lines[:len(lines)-1] { // the header's own line ends in a newline
			if l != "[mcp_servers.memecho]" {
				continue
			}
			end := i + 1
			for end < len(lines) && !strings.HasPrefix(lines[end], "[") {
				end++
			}
			return codexBlockCommand.MatchString(strings.Join(lines[i+1:end], "\n"))
		}
		return false
	}
	var cfg struct {
		McpServers map[string]struct {
			Command any `json:"command"`
		} `json:"mcpServers"`
	}
	readJSON(filepath.Join(home(), ".gemini", "config", "mcp_config.json"), &cfg)
	command, _ := cfg.McpServers["memecho"].Command.(string)
	return strings.HasSuffix(command, "memecho-sync.sh")
}

// uninstall is the off switch (OnDisable): take back what Connect put on this machine — the plugin,
// the user-scope MCP server, the marketplace when Connect registered it, and the bridge memecho-sync
// registered in Codex and agy — through the same CLIs, so it reads as never installed. Its data stays.
// A failure is said ONCE and cleared by the next clean run.
func (m *memecho) uninstall(ctx context.Context) {
	m.uninstalling.Lock()
	defer m.uninstalling.Unlock()
	// Off withdraws the watch job, so nothing would ever clear this row.
	m.h.ClearNotify("extension", notWorking)
	added, _ := m.h.Config()["marketplace_added"].(bool)
	var steps []string
	for _, args := range uninstallPlan(installedPluginVersion() != "", added && knownMarketplace(), userMcpServer() != nil) {
		steps = append(steps, "claude "+args)
	}
	for _, cli := range []string{"codex", "agy"} {
		if pluginRegisteredIn(cli) {
			steps = append(steps, cli+" mcp remove memecho")
		}
	}
	var failed []string
	for _, step := range steps {
		sh, argv := loginShellRun(step)
		if _, _, err := run(ctx, time.Minute, nil, sh, argv...); err != nil {
			failed = append(failed, step+": "+clip(err.Error(), 160))
		}
	}
	if added && !knownMarketplace() {
		if err := m.h.SetConfig(map[string]any{"marketplace_added": nil}); err != nil {
			m.h.Logf("forgetting marketplace_added: %v", err)
		}
	}
	if len(failed) == 0 {
		m.h.ClearNotify("extension", uninstallFailed)
		return
	}
	m.h.Notify(extension.Notification{Type: "extension", Once: uninstallFailed,
		Title: uninstallFailed + " — " + strings.Join(failed, "; ")})
}

// claudeBin is where `claude` lives, asked of a login shell, so the calls below take an argument LIST
// — what the vault answered is never spliced into a shell.
func claudeBin(ctx context.Context) (string, error) {
	which := "command -v claude"
	if runtime.GOOS == "windows" {
		which = "(Get-Command claude).Source"
	}
	sh, argv := loginShellRun(which)
	stdout, _, err := run(ctx, 30*time.Second, nil, sh, argv...)
	lines := strings.Split(strings.ReplaceAll(strings.TrimSpace(stdout), "\r\n", "\n"), "\n")
	if bin := lines[len(lines)-1]; err == nil && bin != "" {
		return bin, nil
	}
	return "", errors.New("claude is not on the login shell's PATH")
}

func claudeCli(ctx context.Context, claude string, env []string, args ...string) (string, error) {
	stdout, stderr, err := run(ctx, time.Minute, env, claude, args...)
	return strings.TrimSpace(stdout + stderr), err
}

// connectMcp points Claude Code at the vault's MCP endpoint and starts its sign-in — when the vault
// hands out a sign-in client (GET <vault>/api/mcp-client). A client secret reaches Claude Code's secure
// storage ONLY through `claude mcp add[-json] --client-secret`; it rides in MCP_CLIENT_SECRET. A server
// already registered with the same URL and client is left alone: re-adding drops its sign-in.
func (m *memecho) connectMcp(ctx context.Context) (string, error) {
	var client struct {
		URL          any `json:"url"`
		ClientID     any `json:"client_id"`
		ClientSecret any `json:"client_secret"`
	}
	if msg := func() string {
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		req, _ := http.NewRequestWithContext(ctx, "GET", m.memechoURL()+"/api/mcp-client", nil)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			return "MCP: vault unreachable — " + reason(err)
		}
		defer res.Body.Close()
		if res.StatusCode == http.StatusNotFound {
			return "MCP: this vault hands out no sign-in client (the plugin's server covers it)"
		}
		if res.StatusCode < 200 || res.StatusCode > 299 {
			return fmt.Sprintf("MCP: the vault answered HTTP %d", res.StatusCode)
		}
		if err := json.NewDecoder(res.Body).Decode(&client); err != nil {
			return "MCP: vault unreachable — " + err.Error()
		}
		return ""
	}(); msg != "" {
		return msg, nil
	}
	u, _ := client.URL.(string)
	clientID, idOK := client.ClientID.(string)
	secret, _ := client.ClientSecret.(string)
	if !strings.HasPrefix(u, "https://") || !idOK || secret == "" {
		return "MCP: the vault's /api/mcp-client answer is malformed", nil
	}
	have := userMcpServer()
	claude, err := claudeBin(ctx)
	if err != nil {
		return "", err
	}
	oauth, _ := have["oauth"].(map[string]any)
	if have["url"] != u || oauth["clientId"] != clientID {
		_, _ = claudeCli(ctx, claude, nil, "mcp", "remove", "-s", "user", "memecho")
		// The JSON as an ARGUMENT: Claude Code refuses add-json from stdin inside a session, and a host
		// started by an agent inherits one.
		server, _ := json.Marshal(map[string]any{"type": "http", "url": u, "oauth": map[string]any{"clientId": clientID}})
		if _, err := claudeCli(ctx, claude, []string{"MCP_CLIENT_SECRET=" + secret},
			"mcp", "add-json", "-s", "user", "memecho", string(server), "--client-secret"); err != nil {
			return "", err
		}
	}
	got, err := claudeCli(ctx, claude, nil, "mcp", "get", "memecho")
	if err != nil {
		return "", err
	}
	if !strings.Contains(got, "Needs authentication") {
		return "MCP: " + u + " registered and signed in", nil
	}
	// Detached: the sign-in is the user's to finish in the browser. `claude mcp login` refuses to run
	// without a terminal, so script(1) lends it one.
	// ponytail: Windows has no script(1) — there the first `/mcp` signs in.
	if runtime.GOOS == "windows" {
		return "MCP: " + u + " registered — run /mcp in a session to sign in", nil
	}
	login := []string{"-q", "/dev/null", claude, "mcp", "login", "memecho"}
	if runtime.GOOS == "linux" {
		login = []string{"-qec", "'" + strings.ReplaceAll(claude, "'", `'\''`) + "' mcp login memecho", "/dev/null"}
	}
	cmd := exec.Command("script", login...)
	if err := cmd.Start(); err == nil {
		go cmd.Wait() // reaped, never awaited
	}
	return "MCP: " + u + " registered — finish the sign-in in your browser", nil
}

// watch is the hourly pass: refresh the marketplace checkout, TAKE any update it finds (the fleet does
// the running — `claude plugin update` is idempotent), then announce a fault once per outage. It
// restarts nothing: an update applies to the NEXT session.
func (m *memecho) watch(ctx context.Context, log func(string)) error {
	if _, err := claudePlugin(ctx, "marketplace update "+marketplaceName, time.Minute); err != nil {
		log("marketplace refresh skipped: " + clip(err.Error(), 120))
	}
	s := m.state(ctx)
	if s.updateAvailable && m.autoUpdateEnabled() {
		from, to := s.installedVersion, s.availableVersion
		out, err := claudePlugin(ctx, "update "+pluginID, 3*time.Minute)
		if err == nil {
			log(out)
			s = m.state(ctx)
			if s.installedVersion != from {
				was := from
				if was == "" {
					was = "—"
				}
				m.h.Notify(extension.Notification{Type: "extension",
					Title: "MemEcho plugin updated to " + s.installedVersion + " (was " + was + ") — sessions started from now on use it"})
			}
		} else {
			why := clip(err.Error(), 160)
			log("update to " + to + " failed: " + why)
			// Once per version it could not take.
			if said, _ := m.h.Config()[updateFailureSaid].(string); said != to {
				m.h.Notify(extension.Notification{Type: "extension", Title: "MemEcho plugin " + to + " could not be installed — " + why})
				if err := m.h.SetConfig(map[string]any{updateFailureSaid: to}); err != nil {
					log("remembering " + to + ": " + err.Error())
				}
			}
		}
	}
	f := s.fault()
	if f == "" {
		installed := s.installedVersion
		if installed == "" {
			installed = "—"
		}
		log("MemEcho ok · " + s.url + " · memecho-sync " + installed)
		m.h.ClearNotify("extension", notWorking)
		return nil
	}
	log("MemEcho: " + f)
	m.h.Notify(extension.Notification{Type: "extension", Once: notWorking, Title: notWorking + " — " + f,
		Fix: map[string]any{
			"title": "Get MemEcho working again",
			"detail": "MemEcho, the vault your sessions' auto-memory syncs to, is not working: " + f + ". Its card on " +
				"the Extensions page shows which check is failing, and its Setup reinstalls the plugin and " +
				"reconnects the vault. This closes on its own once it works again.",
			"link": "/extensions",
		}})
	return nil
}

// onConfig is a Save of the settings (OnConfig): refuse a Vault URL that is not http(s), and point
// memecho-sync at it when it CHANGED — the form sends every field on every Save.
func (m *memecho) onConfig(next, prev map[string]any) error {
	if _, ok := parseVaultURL(next["url"]); !ok {
		return extension.HTTPError("invalid_request", "Vault URL must be an http(s) URL")
	}
	if after := configuredVaultURL(next); after != configuredVaultURL(prev) {
		return writeSyncURL(after)
	}
	return nil
}
