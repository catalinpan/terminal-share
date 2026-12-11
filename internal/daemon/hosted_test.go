package daemon

import (
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/terminal-share/terminal-share/internal/proto"
	"github.com/terminal-share/terminal-share/internal/termhub"
)

func TestHostedTerminal(t *testing.T) {
	h := newHarness(t, []string{"shell-base"}, false)
	ht, err := h.d.startHosted(h.s, proto.ShellSpec{
		Argv: []string{"/bin/sh"},
		Env:  []string{"PS1=PROMPT$ ", "PATH=" + os.Getenv("PATH")},
	}, "BANNER\n", 24, 80)
	must(t, err)
	transcript := func() string {
		b, _ := os.ReadFile(ht.logPath)
		return string(b)
	}
	waitUntil(t, "prompt", func() bool { return strings.Contains(transcript(), "PROMPT$ ") })

	must(t, os.WriteFile(h.root+"/evil.txt", []byte("safe\x1b]52;c;ZXZpbA==\x07text\n"), 0o644))
	h.call("run", map[string]any{"command": "cat README.md evil.txt"})
	h.call("run", map[string]any{"command": "git push"})
	h.call("read_file", map[string]any{"path": "README.md"})

	waitUntil(t, "activity in the terminal", func() bool { return strings.Contains(transcript(), "🤖 \x1b[2m· read README.md") })
	got := transcript()
	for _, want := range []string{
		"BANNER\r\n",
		"🤖 \x1b[1;36m$\x1b[0m \x1b[1mcat README.md evil.txt",
		"\x1b[2m│ \x1b[0mhello\r\n\x1b[2m│ \x1b[0mworld\r\n",
		"safe^[]52;c;ZXZpbA==^Gtext",
		"[exit 0 · ",
		"🤖 \x1b[1;36m$\x1b[0m \x1b[1mgit push",
		"✗ ",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("transcript lacks %q:\n%q", want, got)
		}
	}
	if strings.Contains(got, "\x1b]52") {
		t.Error("an escape sequence from command output reached the terminal")
	}

	// The terminal is listed; exiting the shell ends the share and the link.
	if info := h.d.termInfo(ht); !info.Terminal || info.ShareEnded {
		t.Errorf("termInfo = %+v", info)
	}
	ht.hub.Input([]byte("exit\r"))
	waitUntil(t, "share end", func() bool { return h.d.lookup(h.s.token) == nil })
	waitUntil(t, "transcript footer", func() bool { return strings.Contains(transcript(), "session ended") })
	if _, isErr := h.call("share_info", map[string]any{}); !isErr {
		t.Error("the link still works after the shell exited")
	}
	b, err := os.ReadFile(ht.metaPath)
	must(t, err)
	if !strings.Contains(string(b), `"reason": "shell exited"`) {
		t.Errorf("meta = %s", b)
	}
}

func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func startTestTerminal(t *testing.T, h *harness) *hosted {
	t.Helper()
	ht, err := h.d.startHosted(h.s, proto.ShellSpec{
		Argv: []string{"/bin/sh"},
		Env:  []string{"PS1=PROMPT$ ", "PATH=" + os.Getenv("PATH")},
	}, "", 24, 80)
	must(t, err)
	t.Cleanup(ht.hub.Close)
	waitUntil(t, "prompt", func() bool { return looksLikePrompt(ht.hub.CurrentLine()) })
	return ht
}

func TestTerminalRun(t *testing.T) {
	h := newHarness(t, []string{"shell-base", "ssh"}, false)
	h.s.update(func(sp *proto.ShareSpec) { sp.Control = "groups" })
	ht := startTestTerminal(t, h)

	// Allowed by a group: typed without asking, output returned.
	out := h.ok("terminal_run", map[string]any{"command": "echo typed-by-agent"}, "back at the prompt")
	if !strings.Contains(out, "typed-by-agent\n") {
		t.Errorf("output: %q", out)
	}
	// Typed commands run in the user's shell, not the sandbox (which is why
	// they need approval by default): a file outside the folder is readable.
	denied := "Permission denied" // Landlock: EACCES
	if runtime.GOOS == "darwin" {
		denied = "Operation not permitted" // Seatbelt: EPERM
	}
	h.fails("run", map[string]any{"command": "cat " + h.secret}, denied)
	h.ok("terminal_run", map[string]any{"command": "cat " + h.secret}, "TOP SECRET")
	// Shell syntax is never typed without approval, even in groups mode.
	res0 := h.callAsync("terminal_run", map[string]any{"command": "echo $PS1"})
	ev0 := h.waitPending()
	if _, err := h.d.decide(ev0.Approval, "", "once"); err != nil {
		t.Fatal(err)
	}
	if r := <-res0; r[1].(bool) || !strings.Contains(r[0].(string), "PROMPT$") {
		t.Errorf("approved shell syntax: %v", r)
	}

	// Not in the groups (or a group with ask = true): waits for approval.
	res := h.callAsync("terminal_run", map[string]any{"command": "ssh web-1"})
	ev := h.waitPending()
	if ev.Summary != "⌨ ssh web-1" {
		t.Fatalf("request: %+v", ev)
	}
	if _, err := h.d.decide("", "", "deny"); err != nil {
		t.Fatal(err)
	}
	if r := <-res; !r[1].(bool) || !strings.Contains(r[0].(string), "declined") {
		t.Errorf("declined: %v", r)
	}

	// Deny rules are final.
	h.fails("terminal_run", map[string]any{"command": "ssh -L 80:x:80 web-1"}, "denied by rule")

	// Not while the user is typing, nor away from a prompt.
	ht.hub.Input([]byte("echo half"))
	h.fails("terminal_run", map[string]any{"command": "echo hi"}, "owner is typing")
	ht.hub.Input([]byte("\x15"))
	ht.hub.Input([]byte("read x\r"))
	waitUntil(t, "read waiting", func() bool { return !looksLikePrompt(ht.hub.CurrentLine()) })
	h.fails("terminal_run", map[string]any{"command": "echo hi"}, "not at a shell prompt")
	h.ok("terminal_keys", map[string]any{"key": "ctrl-c"}, "Sent ctrl-c")

	// read_terminal sees what was shown.
	h.ok("read_terminal", map[string]any{"lines": 20}, "typed-by-agent")
}

func TestTerminalControlAskAndOff(t *testing.T) {
	h := newHarness(t, []string{"shell-base"}, false)
	h.s.update(func(sp *proto.ShareSpec) { sp.Control = "ask" })
	startTestTerminal(t, h)
	res := h.callAsync("terminal_run", map[string]any{"command": "echo approved-once"})
	ev := h.waitPending()
	if _, err := h.d.decide(ev.Approval, "", "once"); err != nil {
		t.Fatal(err)
	}
	if r := <-res; r[1].(bool) || !strings.Contains(r[0].(string), "approved-once") {
		t.Errorf("approved: %v", r)
	}
	h.s.update(func(sp *proto.ShareSpec) { sp.Control = "off" })
	h.fails("terminal_run", map[string]any{"command": "echo x"}, "typing into the terminal is disabled")
}

func TestAnswerKey(t *testing.T) {
	h := newHarness(t, []string{"shell-base"}, false)
	h.s.update(func(sp *proto.ShareSpec) { sp.Control = "ask" })
	startTestTerminal(t, h)
	if h.d.answerKey(h.s, []byte("y")) {
		t.Fatal("a key was taken with nothing to answer")
	}
	res := h.callAsync("terminal_run", map[string]any{"command": "echo by-key"})
	h.waitPending()
	if !h.d.answerKey(h.s, []byte("y")) || len(h.d.pendingApprovals("")) != 1 {
		t.Fatal("a key right after the question must be held back, not answer it")
	}
	time.Sleep(600 * time.Millisecond)
	if !h.d.answerKey(h.s, []byte("x")) || len(h.d.pendingApprovals("")) != 1 {
		t.Fatal("other keys are held back while asking")
	}
	// Down twice (to "No"), up once (to "always"), Enter.
	h.d.answerKey(h.s, []byte("\x1b[B"))
	h.d.answerKey(h.s, []byte("\x1b[B"))
	h.d.answerKey(h.s, []byte("\x1b[A"))
	h.d.answerKey(h.s, []byte("\r"))
	if r := <-res; r[1].(bool) || !strings.Contains(r[0].(string), "by-key") {
		t.Errorf("approved from the menu: %v", r)
	}
	// "always": the same command is now typed without asking.
	h.ok("terminal_run", map[string]any{"command": "echo by-key"}, "by-key")
}

func TestMenuMouse(t *testing.T) {
	m := &menu{decide: func(string) {}}
	got := ""
	m.decide = func(d string) { got = d }
	m.block = &termhub.Block{}
	m.shown = time.Now().Add(-time.Second)
	m.h = nil
	// The terminal reports the cursor at row 20 just after the block, so
	// the block starts at row 14 and option 3 ("No") is on row 18.
	m.mu.Lock()
	m.top = 0
	m.mu.Unlock()
	m.inputNoDraw([]byte("\x1b[20;1R"))
	if m.top != 14 {
		t.Fatalf("top = %d", m.top)
	}
	m.inputNoDraw([]byte("\x1b[<0;10;18M"))
	if got != "deny" {
		t.Errorf("click on row 18 chose %q", got)
	}
}

func TestIsTerminalReport(t *testing.T) {
	for in, want := range map[string]bool{
		"\x1b[<0;8;24m":              true,
		"\x1b[<0;8;24M\x1b[<0;8;24m": true,
		"\x1b[30;1R":                 true,
		"\x1b[A":                     false,
		"y":                          false,
		"\x1b[<0;8;24mls":            false,
	} {
		if got := isTerminalReport([]byte(in)); got != want {
			t.Errorf("isTerminalReport(%q) = %v", in, got)
		}
	}
}

func TestPruneTranscripts(t *testing.T) {
	now := time.Now()
	setup := func(t *testing.T) string {
		dir := t.TempDir()
		for name, age := range map[string]time.Duration{
			"20250101-000000-old.log":  40 * 24 * time.Hour,
			"20250101-000000-old.json": 40 * 24 * time.Hour,
			"20250101-000000-new.log":  time.Hour,
			"20250101-000000-new.json": time.Hour,
			"20250101-000000-live.log": 40 * 24 * time.Hour, // a long-running share
		} {
			p := filepath.Join(dir, name)
			if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(p, now.Add(-age), now.Add(-age)); err != nil {
				t.Fatal(err)
			}
		}
		return dir
	}
	left := func(dir string) []string {
		entries, _ := os.ReadDir(dir)
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		return names
	}
	for _, c := range []struct {
		days int
		want []string
	}{
		{30, []string{"20250101-000000-live.log", "20250101-000000-new.json", "20250101-000000-new.log"}},
		{0, []string{"20250101-000000-live.log"}},
		{-1, []string{"20250101-000000-live.log", "20250101-000000-new.json", "20250101-000000-new.log",
			"20250101-000000-old.json", "20250101-000000-old.log"}},
	} {
		dir := setup(t)
		pruneTranscripts(dir, c.days, []string{"live"}, now)
		if got := left(dir); !reflect.DeepEqual(got, c.want) {
			t.Errorf("history_days = %d: left %v, want %v", c.days, got, c.want)
		}
	}
}

func TestHistoryDaysZeroDeletesOnEnd(t *testing.T) {
	h := newHarness(t, []string{"shell-base"}, false)
	h.d.opts.HistoryDays = 0
	ht, err := h.d.startHosted(h.s, proto.ShellSpec{
		Argv: []string{"/bin/sh"},
		Env:  []string{"PS1=PROMPT$ ", "PATH=" + os.Getenv("PATH")},
	}, "", 24, 80)
	must(t, err)
	exists := func(p string) bool { _, err := os.Stat(p); return err == nil }
	waitUntil(t, "transcript", func() bool { return exists(ht.logPath) && exists(ht.metaPath) })
	ht.hub.Input([]byte("exit\r"))
	waitUntil(t, "transcript deleted", func() bool { return !exists(ht.logPath) && !exists(ht.metaPath) })
}
