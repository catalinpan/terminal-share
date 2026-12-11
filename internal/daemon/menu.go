package daemon

import (
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/terminal-share/terminal-share/internal/termhub"
)

// A menu asks the user about one request in the shared terminal, in the
// style of the Agent's own questions: ↑/↓ (or the mouse wheel) move, Enter
// or a click confirms, 1-3 / y / a / n answer directly, Esc or Ctrl-C
// declines. While it is open, the keys go to the menu, not to the shell.

var (
	menuOptions   = []string{"Yes", "Yes, and don't ask again for this command", "No"}
	menuDecisions = []string{"once", "always", "deny"}
)

const (
	menuFirstOption = 2 // line of option 1 within the block
	menuLines       = 6
	keyGuard        = 500 * time.Millisecond // keys this soon after showing are ignored
)

type menu struct {
	h      *termhub.Hub
	who    string // 🤖 or 👤
	title  string
	cmd    string
	decide func(decision string)

	mu    sync.Mutex
	sel   int
	block *termhub.Block
	top   int // screen row (1-based) of the block's first line; 0 = unknown
	shown time.Time
	done  bool
}

func newMenu(h *termhub.Hub, who, summary string, decide func(string)) *menu {
	m := &menu{h: h, decide: decide, who: who}
	if typed, ok := strings.CutPrefix(summary, "⌨ "); ok {
		m.title, m.cmd = "Request: type in this terminal", typed
	} else {
		m.title, m.cmd = "Request: run in the shared folder (sandboxed)", summary
	}
	return m
}

// open shows the menu and turns on mouse reporting (SGR) for its lifetime.
func (m *menu) open() {
	m.h.SendClients([]byte("\x1b[?1000h\x1b[?1006h"))
	m.mu.Lock()
	defer m.mu.Unlock()
	m.shown = time.Now()
	m.drawLocked()
}

func (m *menu) drawLocked() {
	width := max(m.h.Cols()-6, 20)
	cmd := clean(m.cmd)
	if r := []rune(cmd); len(r) > width {
		cmd = string(r[:width-1]) + "…"
	}
	var b strings.Builder
	b.WriteString(m.who + " " + sgrBold + m.title + sgrReset + "\n")
	b.WriteString("  " + sgrBold + cmd + sgrReset + "\n")
	for i, o := range menuOptions {
		if i == m.sel {
			b.WriteString("  " + sgrPrompt + "❯ " + strconv.Itoa(i+1) + ". " + o + sgrReset + "\n")
		} else {
			b.WriteString("    " + strconv.Itoa(i+1) + ". " + o + "\n")
		}
	}
	b.WriteString("  " + sgrDim + "↑/↓ or click to choose · Enter to confirm · Esc to decline" + sgrReset + "\n")
	// The terminal reports where the block ended up after every draw, so
	// clicks map to the right option even if it moved.
	m.block = m.h.ShowBlock(m.block, []byte(b.String()), true)
}

// finish replaces the menu with a one-line result and turns the mouse off.
func (m *menu) finish(result string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.done {
		return
	}
	m.done = true
	m.h.SendClients([]byte("\x1b[?1006l\x1b[?1000l"))
	if result != "" {
		m.h.ShowBlock(m.block, []byte(result+"\n"), false)
	}
}

// input handles keys (and mouse reports) typed while the menu is open.
func (m *menu) input(p []byte) { m.handle(p, true) }

// inputNoDraw is input without redrawing (tests).
func (m *menu) inputNoDraw(p []byte) { m.handle(p, false) }

func (m *menu) handle(p []byte, draw bool) {
	m.mu.Lock()
	if m.done || m.block == nil {
		m.mu.Unlock()
		return
	}
	early := time.Since(m.shown) < keyGuard
	choose := -1
	moved := false
	for i := 0; i < len(p); i++ {
		c := p[i]
		if c == 0x1b {
			seq, n := escapeSeq(p[i:])
			i += n - 1
			switch {
			case seq == "" || seq == "\x1b": // a lone Esc
				if !early {
					choose = 2
				}
			case seq == "\x1b[A" || seq == "\x1bOA":
				m.sel, moved = (m.sel+len(menuOptions)-1)%len(menuOptions), true
			case seq == "\x1b[B" || seq == "\x1bOB":
				m.sel, moved = (m.sel+1)%len(menuOptions), true
			case strings.HasPrefix(seq, "\x1b[<"): // SGR mouse: ESC [ < b ; x ; y M|m
				b, _, y, press := parseSGRMouse(seq)
				switch {
				case b == 64:
					m.sel, moved = (m.sel+len(menuOptions)-1)%len(menuOptions), true
				case b == 65:
					m.sel, moved = (m.sel+1)%len(menuOptions), true
				case b == 0 && press && m.top > 0:
					if opt := y - m.top - menuFirstOption; opt >= 0 && opt < len(menuOptions) {
						m.sel, choose = opt, opt
					}
				}
			case strings.HasSuffix(seq, "R"): // cursor position report, after the block
				if row, ok := parseCPR(seq); ok {
					m.top = row - menuLines
				}
			}
			continue
		}
		if early {
			continue
		}
		switch c {
		case '\r', '\n':
			choose = m.sel
		case '1', '2', '3':
			choose = int(c - '1')
		case 'y', 'Y':
			choose = 0
		case 'a', 'A':
			choose = 1
		case 'n', 'N', 0x03:
			choose = 2
		}
	}
	if choose >= 0 {
		m.sel = choose
		moved = true
	}
	if moved && choose < 0 && draw {
		m.drawLocked()
	}
	m.mu.Unlock()
	if choose >= 0 {
		m.decide(menuDecisions[choose])
	}
}

// escapeSeq returns the escape sequence at the start of p and its length.
func escapeSeq(p []byte) (string, int) {
	if len(p) < 2 {
		return string(p), len(p)
	}
	switch p[1] {
	case '[':
		for j := 2; j < len(p); j++ {
			if p[j] >= 0x40 && p[j] <= 0x7e && !(j == 2 && p[j] == '<') {
				return string(p[:j+1]), j + 1
			}
		}
		return string(p), len(p)
	case 'O':
		if len(p) >= 3 {
			return string(p[:3]), 3
		}
	}
	return "\x1b", 1
}

func parseSGRMouse(seq string) (b, x, y int, press bool) {
	body := strings.TrimPrefix(seq, "\x1b[<")
	press = strings.HasSuffix(body, "M")
	parts := strings.Split(strings.TrimRight(body, "Mm"), ";")
	if len(parts) != 3 {
		return -1, 0, 0, false
	}
	b, _ = strconv.Atoi(parts[0])
	x, _ = strconv.Atoi(parts[1])
	y, _ = strconv.Atoi(parts[2])
	return b, x, y, press
}

func parseCPR(seq string) (int, bool) {
	body := strings.TrimSuffix(strings.TrimPrefix(seq, "\x1b["), "R")
	row, _, ok := strings.Cut(body, ";")
	if !ok {
		return 0, false
	}
	n, err := strconv.Atoi(row)
	return n, err == nil
}
