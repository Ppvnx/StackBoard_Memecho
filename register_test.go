package main

// register through the SDK's real protocol: the built extension, driven the way the host drives it, in
// a fake $HOME — every seam is registered, the Vault URL hook refuses junk and points memecho-sync at a
// change, the page is the vault, and only pi gets the bridge.

import (
	"bufio"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

type proc struct {
	t   *testing.T
	in  *json.Encoder
	out *bufio.Scanner
	id  int
}

func (p *proc) send(m map[string]any) {
	p.t.Helper()
	m["jsonrpc"] = "2.0"
	if err := p.in.Encode(m); err != nil {
		p.t.Fatal(err)
	}
}

// call sends one request and answers its reply and the notifications sent before it.
func (p *proc) call(method string, params any) (reply map[string]any, notes []map[string]any) {
	p.t.Helper()
	p.id++
	p.send(map[string]any{"id": p.id, "method": method, "params": params})
	for p.out.Scan() {
		var m map[string]any
		if err := json.Unmarshal(p.out.Bytes(), &m); err != nil {
			p.t.Fatalf("unreadable %q", p.out.Text())
		}
		if m["method"] == nil && m["id"] == float64(p.id) {
			return m, notes
		}
		notes = append(notes, m)
	}
	p.t.Fatalf("%s: the extension exited", method)
	return nil, nil
}

func (p *proc) result(method string, params any) string {
	p.t.Helper()
	r, _ := p.call(method, params)
	if r["error"] != nil {
		p.t.Fatalf("%s: %v", method, r["error"])
	}
	b, _ := json.Marshal(r["result"])
	return string(b)
}

func TestRegister(t *testing.T) {
	tmp := t.TempDir()
	bin := filepath.Join(tmp, "memecho")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("go build: %v %s", err, out)
	}
	home := filepath.Join(tmp, "home")
	cmd := exec.Command(bin)
	cmd.Env = append(os.Environ(), "HOME="+home)
	stdin, _ := cmd.StdinPipe()
	stdout, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	p := &proc{t: t, in: json.NewEncoder(stdin), out: bufio.NewScanner(stdout)}

	reply, notes := p.call("init", map[string]any{"id": "memecho", "dir": ".", "main": ".", "apiBase": "http://127.0.0.1:1",
		"dbPath": filepath.Join(tmp, "db.sqlite"), "settings": map[string]any{"mcp": map[string]any{"servers": []any{}}}})
	if reply["error"] != nil {
		t.Fatalf("init: %v", reply["error"])
	}
	var regs []string
	for _, n := range notes {
		if n["method"] != "reg" {
			continue
		}
		r := n["params"].(map[string]any)
		reg := r["kind"].(string)
		for _, k := range []string{"id", "key", "schedule"} {
			if v, ok := r[k].(string); ok {
				reg += " " + v
			}
		}
		regs = append(regs, reg)
	}
	// Connect is POST-only.
	if got := strings.Join(regs, ", "); got != "check vault, job watch 17 * * * *, route POST install, onConfig, onDisable, mcpServer, page vault" {
		t.Errorf("registered: %s", got)
	}

	// The page is the vault, at the default until a Vault URL says otherwise.
	page := func() string {
		return p.result("call.page", map[string]any{"pageId": "vault", "query": map[string]any{}})
	}
	if got := page(); got != `[{"type":"web","url":"https://memecho.ppvnx.com/"}]` {
		t.Errorf("page = %s", got)
	}
	p.send(map[string]any{"method": "settings", "params": map[string]any{"mcp": map[string]any{"servers": []any{}},
		"extensions": map[string]any{"config": map[string]any{"memecho": map[string]any{"url": "https://vault.example.invalid"}}}}})
	if got := page(); got != `[{"type":"web","url":"https://vault.example.invalid/"}]` {
		t.Errorf("page = %s", got)
	}

	// A Vault URL that is not http(s) is refused — it lands in a file the memecho-sync hooks SOURCE as
	// shell.
	onConfig := func(next, prev map[string]any) map[string]any {
		r, _ := p.call("call.configWillChange", map[string]any{"next": next, "prev": prev})
		e, _ := r["error"].(map[string]any)
		return e
	}
	if e := onConfig(map[string]any{"url": "javascript:alert(1)"}, map[string]any{}); e == nil ||
		!strings.Contains(e["message"].(string), "http(s)") || e["data"].(map[string]any)["type"] != "invalid_request" {
		t.Errorf("junk accepted: %v", e)
	}
	// A change points memecho-sync at it; an unchanged Save leaves the conf alone.
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	if e := onConfig(map[string]any{"url": "https://vault.example.invalid/"}, map[string]any{}); e != nil {
		t.Fatal(e)
	}
	conf := filepath.Join(home, ".claude", "memecho-sync.conf")
	if b, _ := os.ReadFile(conf); !regexp.MustCompile(`MEMECHO_URL='https://vault\.example\.invalid'`).Match(b) {
		t.Errorf("conf = %q", b)
	}
	if err := os.WriteFile(conf, []byte("# by hand\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	same := map[string]any{"url": "https://vault.example.invalid"}
	if e := onConfig(same, same); e != nil {
		t.Fatal(e)
	}
	if b, _ := os.ReadFile(conf); string(b) != "# by hand\n" {
		t.Errorf("a Save that changed nothing rewrote a hand edit: %q", b)
	}

	// Only pi gets the bridge, and only once the plugin is installed.
	bridge := func(harness string) string { return p.result("call.mcpServer", map[string]any{"harness": harness}) }
	if got := bridge("pi"); got != "null" {
		t.Errorf("no plugin, no bridge: %s", got)
	}
	root := filepath.Join(home, "plugin")
	script := filepath.Join(root, "scripts", "memecho-sync.sh")
	_ = os.MkdirAll(filepath.Dir(script), 0o755)
	_ = os.WriteFile(script, []byte("#!/bin/sh\n"), 0o755)
	_ = os.MkdirAll(filepath.Join(home, ".claude", "plugins"), 0o755)
	rows, _ := json.Marshal(map[string]any{"plugins": map[string]any{pluginID: []any{
		map[string]any{"scope": "user", "version": "1.2.3", "installPath": root}}}})
	_ = os.WriteFile(filepath.Join(home, ".claude", "plugins", "installed_plugins.json"), rows, 0o644)
	want, _ := json.Marshal(map[string]any{"args": []string{"--mcp", "pi"}, "command": script, "id": "memecho", "transport": "stdio"})
	if got := bridge("pi"); got != string(want) {
		t.Errorf("bridge = %s", got)
	}
	if got := bridge("claude"); got != "null" {
		t.Errorf("Claude carries it in the plugin itself: %s", got)
	}

	// The probe: an unreachable vault is the fault it names first.
	var row struct {
		OK     bool   `json:"ok"`
		Detail string `json:"detail"`
	}
	_ = json.Unmarshal([]byte(p.result("call.check", map[string]any{"id": "vault"})), &row)
	if row.OK || !strings.Contains(row.Detail, "vault unreachable") {
		t.Errorf("check = %+v", row)
	}

	if got := p.result("unload", nil); got != `{"ok":true}` {
		t.Errorf("unload = %s", got)
	}
	if err := cmd.Wait(); err != nil {
		t.Errorf("exit: %v", err)
	}
}
