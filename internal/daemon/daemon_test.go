package daemon

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/catalinpan/terminal-share/internal/config"
	"github.com/catalinpan/terminal-share/internal/proto"
	"github.com/catalinpan/terminal-share/internal/sandbox"
)

func TestMain(m *testing.M) {
	// Commands are run by re-executing this test binary as the sandbox helper.
	sandbox.MaybeRunHelper()
	dir, err := os.MkdirTemp("", "ts-runtime-")
	if err != nil {
		panic(err)
	}
	os.Setenv("XDG_RUNTIME_DIR", dir)
	os.Setenv("XDG_STATE_HOME", filepath.Join(dir, "state"))
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

type harness struct {
	t      *testing.T
	d      *Daemon
	s      *Session
	cs     *mcp.ClientSession
	link   string
	root   string
	secret string // a file outside the shared folder
}

func newHarness(t *testing.T, groups []string, readOnly bool) *harness {
	return newHarnessWith(t, groups, proto.ShareOptions{ReadOnly: readOnly})
}

// newHarnessWith starts a daemon with one share and an MCP client. The share
// uses this machine's sandbox (Landlock or Seatbelt).
func newHarnessWith(t *testing.T, groups []string, o proto.ShareOptions) *harness {
	t.Helper()
	mode := sandbox.Detect().Mode
	if mode == "" {
		t.Skip("no sandbox available on this machine")
	}
	o.SandboxMode = mode
	if o.TTL == 0 {
		o.TTL = time.Hour
	}
	if o.Network == "" {
		o.Network = "open"
	}
	base, err := filepath.EvalSymlinks(t.TempDir())
	must(t, err)
	root := filepath.Join(base, "project")
	must(t, os.MkdirAll(filepath.Join(root, "src"), 0o755))
	must(t, os.WriteFile(filepath.Join(root, "README.md"), []byte("hello\nworld\n"), 0o644))
	must(t, os.WriteFile(filepath.Join(root, "src", "a.txt"), []byte("alpha\n"), 0o644))
	must(t, os.WriteFile(filepath.Join(root, "src", "b.txt"), []byte("beta\n"), 0o644))
	secret := filepath.Join(base, "secret.txt")
	must(t, os.WriteFile(secret, []byte("TOP SECRET\n"), 0o600))
	must(t, os.Symlink(secret, filepath.Join(root, "escape")))

	cfg, err := config.LoadString(config.DefaultTOML)
	must(t, err)
	res, err := cfg.Resolve(groups)
	must(t, err)
	spec := proto.BuildSpec(cfg, res, root, o)
	if spec.ApprovalTimeout == 0 || o.Ask {
		spec.ApprovalTimeout = 5 * time.Second
	}

	d := New(Options{Version: "test", HistoryDays: 30})
	s, err := d.AddSession(*spec)
	must(t, err)
	srv := httptest.NewServer(d.Handler())
	t.Cleanup(srv.Close)

	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	cs, err := client.Connect(context.Background(), &mcp.StreamableClientTransport{Endpoint: srv.URL + "/mcp"}, nil)
	must(t, err)
	t.Cleanup(func() { cs.Close() })
	return &harness{t: t, d: d, s: s, cs: cs, link: s.Link(), root: root, secret: secret}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// call runs a tool and returns its text and whether it reported an error.
func (h *harness) call(tool string, args map[string]any) (string, bool) {
	h.t.Helper()
	if _, ok := args["share"]; !ok {
		args["share"] = h.link
	}
	res, err := h.cs.CallTool(context.Background(), &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		h.t.Fatalf("%s: %v", tool, err)
	}
	var b strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}
	return b.String(), res.IsError
}

func (h *harness) ok(tool string, args map[string]any, want string) string {
	h.t.Helper()
	out, isErr := h.call(tool, args)
	if isErr || !strings.Contains(out, want) {
		h.t.Errorf("%s %v: want success containing %q, got (error=%v):\n%s", tool, args, want, isErr, out)
	}
	return out
}

func (h *harness) fails(tool string, args map[string]any, want string) {
	h.t.Helper()
	out, isErr := h.call(tool, args)
	if !isErr || !strings.Contains(out, want) {
		h.t.Errorf("%s %v: want error containing %q, got (error=%v):\n%s", tool, args, want, isErr, out)
	}
}

func TestShareInfoAndLinks(t *testing.T) {
	h := newHarness(t, []string{"shell-base"}, false)
	h.ok("share_info", map[string]any{}, h.root)
	h.ok("share_info", map[string]any{"share": "  " + strings.ToUpper(h.link[len(proto.LinkPrefix):]) + "/ "}, "shell-base")
	h.fails("share_info", map[string]any{"share": "terminal-share://nope"}, "unknown or ended share link")
}

func TestRunAllowedAndDenied(t *testing.T) {
	h := newHarness(t, []string{"shell-base"}, false)
	h.ok("run", map[string]any{"command": "ls"}, "README.md")
	h.ok("run", map[string]any{"command": "cat README.md"}, "world")
	h.ok("run", map[string]any{"command": "ls *.txt", "cwd": "src"}, "b.txt")
	h.ok("run", map[string]any{"command": "grep -rn alpha ."}, "src/a.txt:1:alpha")
	h.ok("run", map[string]any{"command": "wc -l", "stdin": "1\n2\n3\n"}, "3")
	h.ok("run", map[string]any{"argv": []string{"echo", "a|b;c"}}, "a|b;c")

	h.fails("run", map[string]any{"command": "touch README.md"}, "not allowed")
	h.fails("run", map[string]any{"command": "ls | grep x"}, "without a shell")
	h.fails("run", map[string]any{"command": "cat $HOME/.bashrc"}, "without a shell")
	h.fails("run", map[string]any{"command": "find . -exec rm {} +"}, "denied by rule")
	h.fails("run", map[string]any{"command": "ls", "cwd": "../"}, "outside the shared folder")
	if _, err := os.Stat(filepath.Join(h.root, "README.md")); err != nil {
		t.Fatal("README.md should still exist")
	}
}

func TestSandboxConfinesCommands(t *testing.T) {
	h := newHarness(t, []string{"shell-base", "files"}, false)
	// Reading outside the folder, directly or through a symlink, is blocked.
	out, isErr := h.call("run", map[string]any{"command": "cat " + h.secret})
	if !isErr || strings.Contains(out, "TOP SECRET") {
		t.Errorf("cat outside the folder should fail:\n%s", out)
	}
	out, isErr = h.call("run", map[string]any{"command": "cat escape"})
	if !isErr || strings.Contains(out, "TOP SECRET") {
		t.Errorf("cat through a symlink should fail:\n%s", out)
	}
	home, _ := os.UserHomeDir()
	out, _ = h.call("run", map[string]any{"command": "ls " + home})
	if strings.Contains(out, "exit code: 0") {
		t.Errorf("listing the real home directory should fail:\n%s", out)
	}
	// Writing inside works; writing outside does not.
	h.ok("run", map[string]any{"command": "touch new.txt"}, "exit code: 0")
	if _, err := os.Stat(filepath.Join(h.root, "new.txt")); err != nil {
		t.Error("touch inside the folder should create the file")
	}
	outside := filepath.Join(filepath.Dir(h.root), "outside.txt")
	h.fails("run", map[string]any{"command": "touch " + outside}, "outside.txt")
	if _, err := os.Stat(outside); err == nil {
		t.Error("touch outside the folder must not create the file")
	}
	// mv between subdirectories needs the "refer" right on the folder.
	h.ok("run", map[string]any{"command": "mkdir other"}, "exit code: 0")
	h.ok("run", map[string]any{"command": "mv src/a.txt other/"}, "exit code: 0")
	// HOME is a private empty directory.
	h.ok("run", map[string]any{"command": "ls -A " + "."}, "README.md")
}

func TestFileTools(t *testing.T) {
	h := newHarness(t, []string{"shell-base"}, false)
	h.ok("read_file", map[string]any{"path": "README.md"}, "     2\tworld")
	h.ok("read_file", map[string]any{"path": filepath.Join(h.root, "README.md"), "offset": 2}, "world")
	h.fails("read_file", map[string]any{"path": "../secret.txt"}, "outside the shared folder")
	h.fails("read_file", map[string]any{"path": h.secret}, "outside the shared folder")
	h.fails("read_file", map[string]any{"path": "escape"}, "outside the shared folder")

	h.ok("write_file", map[string]any{"path": "docs/new.md", "content": "one\ntwo\n"}, "created")
	h.ok("edit_file", map[string]any{"path": "docs/new.md", "old_text": "two", "new_text": "three"}, "1 replacement")
	h.fails("edit_file", map[string]any{"path": "docs/new.md", "old_text": "missing", "new_text": "x"}, "not found")
	b, _ := os.ReadFile(filepath.Join(h.root, "docs", "new.md"))
	if string(b) != "one\nthree\n" {
		t.Errorf("file content = %q", b)
	}
	h.fails("write_file", map[string]any{"path": "escape", "content": "pwned"}, "outside the shared folder")
	if b, _ := os.ReadFile(h.secret); string(b) != "TOP SECRET\n" {
		t.Error("writing through a symlink changed a file outside the folder")
	}

	h.ok("list_files", map[string]any{"recursive": true}, "src/b.txt")
	h.ok("search", map[string]any{"pattern": "ALPHA", "ignore_case": true}, "src/a.txt:1: alpha")
	h.ok("search", map[string]any{"pattern": "beta", "glob": "*.md"}, "no matches")
}

func TestReadOnlyShare(t *testing.T) {
	h := newHarness(t, []string{"shell-base", "files"}, true)
	h.fails("write_file", map[string]any{"path": "x.txt", "content": "x"}, "read-only")
	h.fails("edit_file", map[string]any{"path": "README.md", "old_text": "hello", "new_text": "bye"}, "read-only")
	h.fails("run", map[string]any{"command": "touch x.txt"}, "x.txt")
	if _, err := os.Stat(filepath.Join(h.root, "x.txt")); err == nil {
		t.Error("touch in a read-only share must not create the file")
	}
	h.ok("run", map[string]any{"command": "cat README.md"}, "hello")
}

func TestSessionEndRevokesLink(t *testing.T) {
	h := newHarness(t, []string{"shell-base"}, false)
	s := h.d.lookup(ParseLink(h.link))
	if s == nil {
		t.Fatal("session not found")
	}
	h.d.RemoveSession(s, "test")
	h.fails("run", map[string]any{"command": "ls"}, "unknown or ended share link")
}

func TestPlantedProgramIgnored(t *testing.T) {
	h := newHarness(t, []string{"shell-base"}, false)
	s := h.d.lookup(ParseLink(h.link))
	bin := filepath.Join(h.root, "bin")
	must(t, os.Mkdir(bin, 0o755))
	must(t, os.WriteFile(filepath.Join(bin, "ls"), []byte("#!/bin/sh\necho PLANTED\n"), 0o755))
	s.update(func(sp *proto.ShareSpec) { sp.Path = bin + ":" + sp.Path })
	out := h.ok("run", map[string]any{"command": "ls"}, "README.md")
	if strings.Contains(out, "PLANTED") {
		t.Error("a program inside the shared folder shadowed the real ls")
	}
}

// waitPending waits until a request is waiting for approval.
func (h *harness) waitPending() proto.Event {
	h.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if p := h.d.pendingApprovals(""); len(p) > 0 {
			return p[0]
		}
		time.Sleep(10 * time.Millisecond)
	}
	h.t.Fatal("no approval request appeared")
	return proto.Event{}
}

// callAsync runs a tool in the background (it may wait for an approval).
func (h *harness) callAsync(tool string, args map[string]any) <-chan [2]any {
	ch := make(chan [2]any, 1)
	go func() {
		out, isErr := h.call(tool, args)
		ch <- [2]any{out, isErr}
	}()
	return ch
}

func TestApprovals(t *testing.T) {
	h := newHarnessWith(t, []string{"shell-base"}, proto.ShareOptions{Ask: true})
	// Approve once: the command runs.
	res := h.callAsync("run", map[string]any{"command": "mkdir made"})
	ev := h.waitPending()
	if ev.Summary != "mkdir made" || ev.Kind != "ask" {
		t.Fatalf("unexpected request %+v", ev)
	}
	if _, err := h.d.decide(ev.Approval, "", "once"); err != nil {
		t.Fatal(err)
	}
	if r := <-res; r[1].(bool) {
		t.Fatalf("approved command failed: %v", r[0])
	}
	if _, err := os.Stat(filepath.Join(h.root, "made")); err != nil {
		t.Error("approved mkdir did not run")
	}

	// Deny: The Agent is told not to retry.
	res = h.callAsync("run", map[string]any{"command": "touch new.txt"})
	ev = h.waitPending()
	if _, err := h.d.decide("", "", "deny"); err != nil {
		t.Fatal(err)
	}
	if r := <-res; !r[1].(bool) || !strings.Contains(r[0].(string), "declined") {
		t.Errorf("denied command: %v", r)
	}

	// Always: the same command later runs without asking.
	res = h.callAsync("run", map[string]any{"command": "touch new.txt"})
	ev = h.waitPending()
	if _, err := h.d.decide(ev.Approval, ev.Session, "always"); err != nil {
		t.Fatal(err)
	}
	<-res
	h.ok("run", map[string]any{"command": "touch new.txt"}, "exit code: 0")
	if p := h.d.pendingApprovals(""); len(p) != 0 {
		t.Errorf("unexpected pending requests: %v", p)
	}

	// Deny rules are final: no request is made.
	h.fails("run", map[string]any{"command": "find . -delete"}, "denied by rule")
	if _, err := h.d.decide("", "", "once"); err == nil {
		t.Error("a deny-rule match must not create an approval request")
	}
}

func TestAutoApprove(t *testing.T) {
	h := newHarnessWith(t, []string{"shell-base"}, proto.ShareOptions{AutoApprove: true})
	// Not in the groups: runs without a question.
	h.ok("run", map[string]any{"command": "mkdir made"}, "exit code: 0")
	if _, err := os.Stat(filepath.Join(h.root, "made")); err != nil {
		t.Error("auto-approved mkdir did not run")
	}
	// Deny rules are still final.
	h.fails("run", map[string]any{"command": "find . -delete"}, "denied by rule")
	if p := h.d.pendingApprovals(""); len(p) != 0 {
		t.Errorf("unexpected pending requests: %v", p)
	}
}

func TestApprovalTimeout(t *testing.T) {
	h := newHarnessWith(t, []string{"shell-base"}, proto.ShareOptions{Ask: true})
	s := h.d.lookup(ParseLink(h.link))
	s.update(func(sp *proto.ShareSpec) { sp.ApprovalTimeout = 200 * time.Millisecond })
	h.fails("run", map[string]any{"command": "touch late.txt"}, "was not approved")
}

func TestNetworkRestricted(t *testing.T) {
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("curl not installed")
	}
	if !sandbox.Detect().Network {
		t.Skip("this machine cannot restrict the network")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "hello-from-server")
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	port, _ := strconv.Atoi(u.Port())

	h := newHarnessWith(t, []string{"shell-base"}, proto.ShareOptions{Network: "restricted"})
	out, _ := h.call("run", map[string]any{"command": "curl -sS --max-time 5 " + srv.URL})
	if strings.Contains(out, "hello-from-server") {
		t.Errorf("port %d is not in connect_ports but curl reached it:\n%s", port, out)
	}
	s := h.d.lookup(ParseLink(h.link))
	s.update(func(sp *proto.ShareSpec) { sp.ConnectPorts = append(sp.ConnectPorts, port) })
	h.ok("run", map[string]any{"command": "curl -sS --max-time 5 " + srv.URL}, "hello-from-server")

	open := newHarnessWith(t, []string{"shell-base"}, proto.ShareOptions{Network: "open"})
	open.ok("run", map[string]any{"command": "curl -sS --max-time 5 " + srv.URL}, "hello-from-server")
}

func TestHostGuard(t *testing.T) {
	d := New(Options{Version: "test", HistoryDays: 30})
	srv := httptest.NewServer(d.Handler())
	defer srv.Close()
	for host, want := range map[string]int{
		"evil.example.com":          http.StatusForbidden,
		"127.0.0.1":                 http.StatusOK,
		"localhost:7700":            http.StatusOK,
		"host.docker.internal:7700": http.StatusOK,
	} {
		req, _ := http.NewRequest("GET", srv.URL+"/", nil)
		req.Host = host
		resp, err := http.DefaultClient.Do(req)
		must(t, err)
		resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("Host %s: status %d, want %d", host, resp.StatusCode, want)
		}
	}
}

func TestCommandTimeout(t *testing.T) {
	h := newHarness(t, []string{"shell-base"}, false)
	s := h.d.lookup(ParseLink(h.link))
	s.update(func(sp *proto.ShareSpec) { sp.Allow = append(sp.Allow, "sleep") })
	start := time.Now()
	h.fails("run", map[string]any{"command": "sleep 30", "timeout_seconds": 1}, "killed after the 1s timeout")
	if time.Since(start) > 10*time.Second {
		t.Error("the timeout did not stop the command")
	}
}
