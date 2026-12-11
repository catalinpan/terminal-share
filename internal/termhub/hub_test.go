package termhub

import (
	"bytes"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

// String returns what was written, without the meta-key mode sequence that
// macOS's /bin/sh (bash 3.2) prints before every prompt with TERM=xterm.
func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.ReplaceAll(s.b.String(), "\x1b[?1034h", "")
}

func startSh(t *testing.T, tr *syncBuf) *Hub {
	t.Helper()
	h, err := Start(Options{
		Argv: []string{"/bin/sh"}, Dir: t.TempDir(),
		Env:  []string{"PS1=PROMPT$ ", "PATH=" + os.Getenv("PATH"), "TERM=xterm"},
		Rows: 24, Cols: 80, Transcript: tr, Preamble: []byte("banner line\n"),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.Close)
	return h
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestShellInjectAndReplay(t *testing.T) {
	tr := &syncBuf{}
	h := startSh(t, tr)
	c, replay := h.Attach(24, 80)
	if !strings.Contains(string(replay), "banner line\r\n") {
		t.Errorf("replay should start with the banner: %q", replay)
	}
	var seen syncBuf
	go func() {
		for b := range c.Output() {
			seen.Write(b)
		}
	}()
	waitFor(t, "prompt", func() bool { return strings.Contains(tr.String(), "PROMPT$ ") })

	// The user has typed half a command when the Agent's output arrives.
	h.Input([]byte("echo half"))
	waitFor(t, "echo", func() bool { return strings.HasSuffix(tr.String(), "PROMPT$ echo half") })
	h.Inject([]byte("agent $ ls\nREADME.md\n"))
	want := "\r\x1b[Jagent $ ls\r\nREADME.md\r\nPROMPT$ echo half"
	waitFor(t, "injected lines with the line redrawn", func() bool { return strings.HasSuffix(tr.String(), want) })

	h.Input([]byte("-done\r"))
	waitFor(t, "command output", func() bool { return strings.Contains(tr.String(), "half-done\r\n") })
	waitFor(t, "client output", func() bool { return strings.Contains(seen.String(), "half-done") })

	h.Detach(c)
	_, replay = h.Attach(30, 100)
	if !strings.Contains(string(replay), "agent $ ls") || !strings.HasPrefix(string(replay), "\x1b[H\x1b[2J") {
		t.Errorf("reattach replay = %q", replay)
	}

	h.Input([]byte("exit\r"))
	select {
	case <-h.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("shell did not exit")
	}
}

func TestAltScreenHoldsInjection(t *testing.T) {
	tr := &syncBuf{}
	h := startSh(t, tr)
	waitFor(t, "prompt", func() bool { return strings.Contains(tr.String(), "PROMPT$ ") })
	h.Input([]byte("printf '\\033[?1049hFULLSCREEN'; read x; printf '\\033[?1049l'\r"))
	waitFor(t, "full-screen program", func() bool { return strings.Contains(tr.String(), "FULLSCREEN") })
	h.Inject([]byte("held back\n"))
	time.Sleep(100 * time.Millisecond)
	if strings.Contains(tr.String(), "held back") {
		t.Fatal("injected while the alternate screen was active")
	}
	h.Input([]byte("\r"))
	waitFor(t, "release after the program exits", func() bool { return strings.Contains(tr.String(), "held back") })
}

func TestSanitize(t *testing.T) {
	in := "ok\x1b]52;c;ZXZpbA==\x07\x1b[31mred\x9b\r\n\tx\xff"
	got := string(Sanitize([]byte(in)))
	want := "ok^[]52;c;ZXZpbA==^G^[[31mred\uFFFD\r\n\tx\uFFFD"
	if got != want {
		t.Errorf("Sanitize = %q, want %q", got, want)
	}
	if got := string(Sanitize([]byte("\u009b"))); got != `\u009b` {
		t.Errorf("C1 control: %q", got)
	}
}

func TestLineWriters(t *testing.T) {
	tr := &syncBuf{}
	h := startSh(t, tr)
	waitFor(t, "prompt", func() bool { return strings.Contains(tr.String(), "PROMPT$ ") })
	out, errw := h.NewLineWriters(20, "")
	out.Write([]byte("part"))
	time.Sleep(50 * time.Millisecond)
	if strings.Contains(tr.String(), "part") {
		t.Fatal("an unfinished line was shown")
	}
	out.Write([]byte("ial\nsecond\n"))
	errw.Write([]byte("oops\n"))
	out.Write([]byte("this is over the limit\n"))
	out.Close()
	errw.Close()
	s := tr.String()
	for _, want := range []string{"partial\r\nsecond\r\n", "\x1b[31moops\x1b[0m\r\n", "output truncated"} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in %q", want, s)
		}
	}
}

func TestCursorRow(t *testing.T) {
	for _, tc := range []struct {
		in   string
		cols int
		want int
	}{
		{"PROMPT$ ", 80, 0},
		{strings.Repeat("x", 80), 80, 0},
		{strings.Repeat("x", 81), 80, 1},
		{strings.Repeat("x", 170), 80, 2},
		{"abc\rdef", 80, 0},
		{"\x1b[1mbold\x1b[0m", 3, 1},
	} {
		if got := cursorRow([]byte(tc.in), tc.cols); got != tc.want {
			t.Errorf("cursorRow(%q, %d) = %d, want %d", tc.in, tc.cols, got, tc.want)
		}
	}
}

func TestTrackLineDropsScreenClears(t *testing.T) {
	h := &Hub{}
	h.trackLine([]byte("old\nx\x1b[H\x1b[2JPROMPT$ "))
	if string(h.cur) != "PROMPT$ " {
		t.Errorf("cur = %q", h.cur)
	}
}

func TestCursorRowText(t *testing.T) {
	long := strings.Repeat("p", 81)
	for _, tc := range []struct {
		in   string
		cols int
		want string
	}{
		{"user@host:~$ ", 80, "user@host:~$ "},
		{"\x1b[?2004h" + long + "\rppppp$ ", 80, "ppppp$ "}, // bash wrapping a long prompt
		{"abc\x1b[1Dx", 80, "abx"},
		{"prompt$ typed\r\x1b[Kprompt$ ", 80, "prompt$ "},
		{"%   \x1b[30C⇄ shared\x1b[39D", 80, "%" + strings.Repeat(" ", 33) + "⇄ shared"},
	} {
		if got := cursorRowText([]byte(tc.in), tc.cols); got != tc.want {
			t.Errorf("cursorRowText(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
