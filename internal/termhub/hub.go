// Package termhub runs a shell in a pseudo-terminal that outlives the
// terminal window it was started from, like screen: clients attach and
// detach, everything shown is kept in a transcript, and lines from elsewhere
// (The Agent's commands and their output) can be written into the session
// without garbling what the user is typing.
//
// Injected lines go above the line the cursor is on: the hub remembers the
// shell's output since the last newline (the prompt and whatever the user
// has typed), erases it, writes the injected lines, and writes it back. This
// works with any shell. While a full-screen program (vim, less, top) has the
// alternate screen, injected lines are held back until it exits.
package termhub

import (
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/creack/pty"
)

const (
	tailSize    = 256 << 10 // output kept for replay on attach
	maxCurLine  = 8 << 10   // longer current lines are not redrawn
	maxQueued   = 1 << 20   // held back while a full-screen program runs
	clientQueue = 1024      // output chunks buffered per client
)

type Options struct {
	Argv       []string
	Dir        string
	Env        []string
	Rows, Cols uint16
	Transcript io.Writer // everything shown, in order (may be nil)
	Preamble   []byte    // shown before the shell starts (the share banner)
}

type Hub struct {
	cmd        *exec.Cmd
	pty        *os.File
	transcript io.Writer

	mu          sync.Mutex
	clients     map[*Client]struct{}
	cur         []byte // shell output since the last newline
	curLost     bool   // cur overflowed: do not redraw it
	tail        []byte
	tailCut     bool // tail lost its beginning
	alt         bool // a full-screen program has the alternate screen
	esc         []byte
	queued      [][]byte
	queuedBytes int
	dropped     bool
	rows, cols  uint16
	closed      bool

	// What the shell itself printed (no injected lines), for the Agent to read.
	shellOut   []byte
	shellTotal int64 // bytes ever added to shellOut
	lastShell  time.Time
	// Whether the user has typed something since their last Enter.
	userLine  bool
	lastInput time.Time
	seq       int64 // counts everything shown, so a block knows if it is still last
	done      chan struct{}
	exit      error
}

// A Client is one attached terminal.
type Client struct {
	out  chan []byte
	once sync.Once
}

// Output delivers what the session shows. It is closed when the shell exits
// or the client falls too far behind.
func (c *Client) Output() <-chan []byte { return c.out }

func (c *Client) close() { c.once.Do(func() { close(c.out) }) }

// Start runs the shell. Preamble is shown (and kept in the transcript) first.
func Start(o Options) (*Hub, error) {
	if len(o.Argv) == 0 {
		return nil, errors.New("no shell")
	}
	if o.Rows == 0 || o.Cols == 0 {
		o.Rows, o.Cols = 24, 80
	}
	h := &Hub{
		transcript: o.Transcript, clients: map[*Client]struct{}{},
		rows: o.Rows, cols: o.Cols, done: make(chan struct{}),
	}
	if len(o.Preamble) > 0 {
		h.output(CRLF(o.Preamble))
	}
	cmd := exec.Command(o.Argv[0], o.Argv[1:]...)
	cmd.Dir, cmd.Env = o.Dir, o.Env
	f, err := pty.StartWithSize(cmd, &pty.Winsize{Rows: o.Rows, Cols: o.Cols})
	if err != nil {
		return nil, err
	}
	h.cmd, h.pty = cmd, f
	exited := make(chan struct{})
	go func() {
		h.exit = cmd.Wait()
		close(exited)
	}()
	go h.readLoop(exited)
	return h, nil
}

func (h *Hub) readLoop(exited chan struct{}) {
	go func() {
		// A background job can keep the terminal open after the shell
		// exits; the session ends with the shell.
		<-exited
		time.Sleep(200 * time.Millisecond)
		h.pty.Close()
	}()
	buf := make([]byte, 32<<10)
	for {
		n, err := h.pty.Read(buf)
		if n > 0 {
			h.fromShell(append([]byte(nil), buf[:n]...))
		}
		if err != nil {
			break
		}
	}
	<-exited
	h.mu.Lock()
	h.closed = true
	for c := range h.clients {
		c.close()
		delete(h.clients, c)
	}
	h.mu.Unlock()
	close(h.done)
}

// Done is closed when the shell has exited.
func (h *Hub) Done() <-chan struct{} { return h.done }

// ExitErr is the shell's exit status, once Done is closed.
func (h *Hub) ExitErr() error { return h.exit }

// Pid is the shell's process id.
func (h *Hub) Pid() int { return h.cmd.Process.Pid }

// Close hangs up the session, like closing a terminal window: SIGHUP to the
// shell's process group, SIGKILL if it is still there after a moment.
func (h *Hub) Close() {
	pid := h.cmd.Process.Pid
	_ = syscall.Kill(-pid, syscall.SIGHUP)
	select {
	case <-h.done:
	case <-time.After(2 * time.Second):
		_ = syscall.Kill(-pid, syscall.SIGKILL)
		<-h.done
	}
}

func (h *Hub) fromShell(p []byte) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.seq++
	wasAlt := h.alt
	h.trackAlt(p)
	if !h.alt && !wasAlt {
		h.trackLine(p)
	} else {
		h.cur, h.curLost = nil, false
	}
	h.output(p)
	h.shellOut = append(h.shellOut, p...)
	h.shellTotal += int64(len(p))
	h.lastShell = time.Now()
	if len(h.shellOut) > tailSize {
		h.shellOut = append([]byte(nil), h.shellOut[len(h.shellOut)-tailSize*3/4:]...)
	}
	if wasAlt && !h.alt && len(h.queued) > 0 {
		var b []byte
		for _, q := range h.queued {
			b = append(b, q...)
		}
		if h.dropped {
			b = append(b, CRLF([]byte("\x1b[2m[terminal-share] more remote output arrived during a full-screen program; full record: terminal-share history\x1b[0m\n"))...)
		}
		h.queued, h.queuedBytes, h.dropped = nil, 0, false
		h.injectLocked(b)
	}
}

// output records and sends bytes that are part of the session's display.
func (h *Hub) output(p []byte) {
	if h.transcript != nil {
		_, _ = h.transcript.Write(p)
	}
	h.tail = append(h.tail, p...)
	if len(h.tail) > tailSize {
		h.tail = append([]byte(nil), h.tail[len(h.tail)-tailSize*3/4:]...)
		h.tailCut = true
	}
	for c := range h.clients {
		select {
		case c.out <- p:
		default: // this client is stuck; drop it rather than stall the shell
			c.close()
			delete(h.clients, c)
		}
	}
}

var (
	altOn  = [][]byte{[]byte("\x1b[?1049h"), []byte("\x1b[?1047h"), []byte("\x1b[?47h")}
	altOff = [][]byte{[]byte("\x1b[?1049l"), []byte("\x1b[?1047l"), []byte("\x1b[?47l")}
)

// trackAlt follows the alternate screen, including sequences split across reads.
func (h *Hub) trackAlt(p []byte) {
	buf := append(h.esc, p...)
	on, off := lastIndex(buf, altOn), lastIndex(buf, altOff)
	if on > off {
		h.alt = true
	} else if off > on {
		h.alt = false
	}
	if len(buf) > 8 {
		buf = buf[len(buf)-8:]
	}
	h.esc = append([]byte(nil), buf...)
}

func lastIndex(b []byte, seqs [][]byte) int {
	best := -1
	for _, s := range seqs {
		if i := bytes.LastIndex(b, s); i > best {
			best = i
		}
	}
	return best
}

// trackLine keeps the shell's output since the last newline, minus anything
// before a sequence that moves the cursor absolutely or clears the screen
// (replaying those would redo them).
func (h *Hub) trackLine(p []byte) {
	if i := bytes.LastIndexByte(p, '\n'); i >= 0 {
		h.cur, h.curLost = append(h.cur[:0], p[i+1:]...), false
	} else {
		h.cur = append(h.cur, p...)
	}
	if i := lastScreenSeqEnd(h.cur); i > 0 {
		h.cur = append(h.cur[:0], h.cur[i:]...)
	}
	if len(h.cur) > maxCurLine {
		h.cur, h.curLost = h.cur[:0], true
	}
}

// lastScreenSeqEnd returns the end of the last CSI sequence in b that moves
// the cursor to an absolute position or clears the screen, or ESC c.
func lastScreenSeqEnd(b []byte) int {
	end := 0
	for i := 0; i < len(b); i++ {
		if b[i] != 0x1b || i+1 >= len(b) {
			continue
		}
		if b[i+1] == 'c' {
			end = i + 2
			continue
		}
		if b[i+1] != '[' {
			continue
		}
		j := i + 2
		for j < len(b) && (b[j] < 0x40 || b[j] > 0x7e) {
			j++
		}
		if j >= len(b) {
			break
		}
		switch b[j] {
		case 'H', 'f', 'J', 'r', 'd':
			end = j + 1
		}
		i = j
	}
	return end
}

// incomplete reports whether b ends inside an escape sequence, where
// injecting would corrupt it.
func incomplete(b []byte) bool {
	i := bytes.LastIndexByte(b, 0x1b)
	if i < 0 {
		return false
	}
	rest := b[i+1:]
	if len(rest) == 0 {
		return true
	}
	switch rest[0] {
	case '[':
		for _, c := range rest[1:] {
			if c >= 0x40 && c <= 0x7e {
				return false
			}
		}
		return true
	case ']': // OSC: ends with BEL or ESC \ (the ESC would be the last one found)
		return !bytes.ContainsRune(rest, 0x07)
	}
	return false
}

// Inject shows lines (ending in \n) above the line the user is on. While a
// full-screen program runs they are held back until it exits.
func (h *Hub) Inject(lines []byte) {
	lines = CRLF(lines)
	for range 20 {
		h.mu.Lock()
		if h.closed {
			h.mu.Unlock()
			return
		}
		if h.alt {
			if h.queuedBytes+len(lines) <= maxQueued {
				h.queued = append(h.queued, lines)
				h.queuedBytes += len(lines)
			} else {
				h.dropped = true
				if h.transcript != nil {
					_, _ = h.transcript.Write(lines)
				}
			}
			h.mu.Unlock()
			return
		}
		if !incomplete(h.cur) {
			h.injectLocked(lines)
			h.mu.Unlock()
			return
		}
		h.mu.Unlock()
		time.Sleep(10 * time.Millisecond) // the rest of the sequence is on its way
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.closed {
		h.injectLocked(lines)
	}
}

func (h *Hub) injectLocked(lines []byte) { h.drawLocked(lines, 0, false) }

// drawLocked erases the cursor line (and extra rows above it), writes lines,
// optionally asks the terminals where the cursor is (ESC [6n, not recorded),
// and writes the cursor line back.
func (h *Hub) drawLocked(lines []byte, extra int, probe bool) {
	h.seq++
	var b bytes.Buffer
	if h.curLost {
		b.WriteString("\r\n")
	} else if len(h.cur) > 0 || extra > 0 {
		b.WriteString("\r")
		if up := cursorRow(h.cur, int(h.cols)) + extra; up > 0 {
			b.WriteString("\x1b[" + itoa(up) + "A")
		}
		b.WriteString("\x1b[J")
	}
	b.Write(lines)
	h.output(b.Bytes())
	if probe {
		h.sendClients([]byte("\x1b[6n"))
	}
	if !h.curLost && len(h.cur) > 0 {
		h.output(append([]byte(nil), h.cur...)) // a copy: cur changes, clients read later
	}
}

// A Block is shown lines that can be redrawn in place as long as nothing
// has been shown after them (a menu whose selection moves).
type Block struct {
	seq  int64
	rows int
}

// ShowBlock shows lines (ending in \n) above the cursor line, replacing prev
// if it is still the last thing shown, and returns the new block. With
// probe, the terminals are asked for the cursor position just after the
// block (their answer arrives as input: ESC [ row ; col R). It returns nil
// while a full-screen program runs (the lines are held back as by Inject).
func (h *Hub) ShowBlock(prev *Block, lines []byte, probe bool) *Block {
	lines = CRLF(lines)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return nil
	}
	if h.alt {
		h.queued = append(h.queued, lines)
		h.queuedBytes += len(lines)
		return nil
	}
	extra := 0
	if prev != nil && prev.seq == h.seq && !h.curLost {
		extra = prev.rows
	}
	h.drawLocked(lines, extra, probe)
	return &Block{seq: h.seq, rows: bytes.Count(lines, []byte("\n"))}
}

// SendClients writes control sequences to the attached terminals only (not
// to the transcript or the replay buffer), e.g. to turn mouse reporting on.
func (h *Hub) SendClients(b []byte) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.sendClients(b)
}

func (h *Hub) sendClients(b []byte) {
	for c := range h.clients {
		select {
		case c.out <- b:
		default:
		}
	}
}

// Cols is the terminal width.
func (h *Hub) Cols() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return int(h.cols)
}

// cursorRow estimates how many rows below the start of the line the cursor
// is after b was written from column 0 (long lines wrap).
func cursorRow(b []byte, cols int) int {
	if cols <= 0 {
		return 0
	}
	row, col := 0, 0
	for i := 0; i < len(b); {
		c := b[i]
		switch {
		case c == 0x1b:
			n, dRow, dCol, setCol := parseMove(b[i:])
			row += dRow
			if setCol >= 0 {
				col = setCol
			} else {
				col += dCol
			}
			i += n
			continue
		case c == '\r':
			col = 0
		case c == '\b':
			if col > 0 {
				col--
			}
		case c < 0x20 || c == 0x7f:
		case c >= 0x80 && c < 0xc0: // UTF-8 continuation byte
		default:
			if col >= cols {
				row++
				col = 0
			}
			col++
		}
		i++
	}
	if row < 0 {
		row = 0
	}
	return row
}

// parseMove reads one escape sequence and how it moves the cursor.
func parseMove(b []byte) (n, dRow, dCol, setCol int) {
	setCol = -1
	if len(b) < 2 {
		return len(b), 0, 0, -1
	}
	switch b[1] {
	case '[':
		j := 2
		for j < len(b) && (b[j] < 0x40 || b[j] > 0x7e) {
			j++
		}
		if j >= len(b) {
			return len(b), 0, 0, -1
		}
		arg := atoiDefault(b[2:j], 1)
		switch b[j] {
		case 'A':
			dRow = -arg
		case 'B':
			dRow = arg
		case 'C':
			dCol = arg
		case 'D':
			dCol = -arg
		case 'G':
			setCol = arg - 1
		}
		return j + 1, dRow, dCol, setCol
	case ']':
		for j := 2; j < len(b); j++ {
			if b[j] == 0x07 {
				return j + 1, 0, 0, -1
			}
			if b[j] == 0x1b && j+1 < len(b) && b[j+1] == '\\' {
				return j + 2, 0, 0, -1
			}
		}
		return len(b), 0, 0, -1
	}
	return 2, 0, 0, -1
}

func atoiDefault(b []byte, def int) int {
	n, any := 0, false
	for _, c := range b {
		if c < '0' || c > '9' {
			break
		}
		n, any = n*10+int(c-'0'), true
	}
	if !any || n == 0 {
		return def
	}
	return n
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

// Attach adds a client of the given size. It returns the screen to start
// with: a cleared screen and the recent output, so the terminal looks like
// it did when the user left.
func (h *Hub) Attach(rows, cols uint16) (*Client, []byte) {
	c := &Client{out: make(chan []byte, clientQueue)}
	h.mu.Lock()
	var b bytes.Buffer
	b.WriteString("\x1b[H\x1b[2J")
	alt := h.alt
	if !alt {
		b.Write(replayable(h.tail, h.tailCut))
	}
	if h.closed {
		c.close()
	} else {
		h.clients[c] = struct{}{}
	}
	h.mu.Unlock()
	h.Resize(rows, cols)
	if alt {
		h.nudge() // make the full-screen program redraw itself
	}
	return c, b.Bytes()
}

// replayable is the part of the recent output that can be replayed safely:
// after the last full-screen program, from the start of a line.
func replayable(tail []byte, cut bool) []byte {
	if i := lastIndex(tail, altOff); i >= 0 {
		tail = tail[i:]
		cut = true
	}
	if cut {
		if i := bytes.IndexByte(tail, '\n'); i >= 0 {
			tail = tail[i+1:]
		}
	}
	return tail
}

func (h *Hub) Detach(c *Client) {
	h.mu.Lock()
	delete(h.clients, c)
	h.mu.Unlock()
	c.close()
}

// Attached is the number of attached clients.
func (h *Hub) Attached() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.clients)
}

// Input sends the user's keystrokes to the shell.
func (h *Hub) Input(p []byte) {
	h.mu.Lock()
	h.lastInput = time.Now()
	for _, c := range p {
		switch {
		case c == '\r' || c == '\n' || c == 0x03 || c == 0x04 || c == 0x15: // Enter, Ctrl-C, Ctrl-D, Ctrl-U
			h.userLine = false
		case c >= 0x20 && c != 0x7f:
			h.userLine = true
		}
	}
	h.mu.Unlock()
	_, _ = h.pty.Write(p)
}

// Type sends keystrokes on the Agent's behalf.
func (h *Hub) Type(p []byte) { _, _ = h.pty.Write(p) }

// UserTyping reports whether the user has an unfinished line (typed in the
// last minute and not sent with Enter).
func (h *Hub) UserTyping() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.userLine && time.Since(h.lastInput) < time.Minute
}

// ShellMark is a position in the shell's output, for ShellSince.
func (h *Hub) ShellMark() int64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.shellTotal
}

// ShellSince returns what the shell printed after mark (as much as is kept),
// and how long ago it last printed anything.
func (h *Hub) ShellSince(mark int64) ([]byte, time.Duration) {
	h.mu.Lock()
	defer h.mu.Unlock()
	start := h.shellTotal - int64(len(h.shellOut))
	if mark < start {
		mark = start
	}
	return append([]byte(nil), h.shellOut[mark-start:]...), time.Since(h.lastShell)
}

// ShellTail returns the shell's recent output (up to 256 KiB).
func (h *Hub) ShellTail() []byte {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]byte(nil), h.shellOut...)
}

// CurrentLine is the line the cursor is on, as plain text (usually the
// prompt and whatever is typed after it). Empty while a full-screen
// program runs.
func (h *Hub) CurrentLine() string {
	h.mu.Lock()
	cur := append([]byte(nil), h.cur...)
	alt := h.alt
	h.mu.Unlock()
	if alt {
		return ""
	}
	h.mu.Lock()
	cols := int(h.cols)
	var prev []byte
	if i := bytes.LastIndexByte(h.shellOut, '\n'); i > 0 {
		start := bytes.LastIndexByte(h.shellOut[:i], '\n') + 1
		prev = bytes.TrimRight(h.shellOut[start:i], "\r")
	}
	h.mu.Unlock()
	row := cursorRowText(cur, cols)
	// A prompt exactly as wide as the window: the shell moves to a new row
	// itself, leaving only a space on the cursor's row.
	if len(cur) > 0 && strings.TrimSpace(row) == "" && len(prev) > 0 {
		return cursorRowText(prev, cols) + row
	}
	return row
}

// cursorRowText returns the text of the screen row the cursor ends on after
// b is written from column 0 of an empty row, wrapping at cols (shells wrap
// long prompts by writing past the edge and returning to column 0).
func cursorRowText(b []byte, cols int) string {
	if cols <= 0 {
		cols = 80
	}
	rows := [][]rune{{}}
	row, col := 0, 0
	put := func(r rune) {
		if col >= cols {
			row, col = row+1, 0
		}
		for len(rows) <= row {
			rows = append(rows, []rune{})
		}
		for len(rows[row]) < col {
			rows[row] = append(rows[row], ' ')
		}
		if col < len(rows[row]) {
			rows[row][col] = r
		} else {
			rows[row] = append(rows[row], r)
		}
		col++
	}
	s := string(b)
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == 0x1b:
			n, dRow, dCol, setCol := parseMove([]byte(s[i:]))
			if i+1 < len(s) && s[i+1] == '[' {
				if final := s[i+n-1]; final == 'K' || final == 'J' {
					if row < len(rows) && col < len(rows[row]) {
						rows[row] = rows[row][:col]
					}
				}
			}
			row = max(row+dRow, 0)
			if setCol >= 0 {
				col = setCol
			} else {
				col = max(min(col+dCol, cols-1), 0)
			}
			i += n
			continue
		case r == '\r':
			col = 0
		case r == '\b':
			col = max(col-1, 0)
		case r < 0x20 || r == 0x7f:
		default:
			put(r)
		}
		i += size
	}
	if col >= cols { // deferred wrap: the cursor is still on the last row written
		col = cols - 1
	}
	for len(rows) <= row {
		rows = append(rows, []rune{})
	}
	return string(rows[row])
}

// FullScreen reports whether a full-screen program has the terminal.
func (h *Hub) FullScreen() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.alt
}

// Resize sets the terminal size (the last client to attach or resize wins).
func (h *Hub) Resize(rows, cols uint16) {
	if rows == 0 || cols == 0 {
		return
	}
	h.mu.Lock()
	h.rows, h.cols = rows, cols
	h.mu.Unlock()
	_ = pty.Setsize(h.pty, &pty.Winsize{Rows: rows, Cols: cols})
}

// nudge changes the size briefly so the foreground program gets SIGWINCH
// and redraws (programs ignore a SIGWINCH that does not change the size).
func (h *Hub) nudge() {
	h.mu.Lock()
	rows, cols := h.rows, h.cols
	h.mu.Unlock()
	if cols < 2 {
		return
	}
	_ = pty.Setsize(h.pty, &pty.Winsize{Rows: rows, Cols: cols - 1})
	time.AfterFunc(100*time.Millisecond, func() {
		_ = pty.Setsize(h.pty, &pty.Winsize{Rows: rows, Cols: cols})
	})
}

// CRLF turns bare \n into \r\n, as a terminal in raw mode needs.
func CRLF(b []byte) []byte {
	if !bytes.Contains(b, []byte("\n")) {
		return b
	}
	out := make([]byte, 0, len(b)+bytes.Count(b, []byte("\n")))
	for i, c := range b {
		if c == '\n' && (i == 0 || b[i-1] != '\r') {
			out = append(out, '\r')
		}
		out = append(out, c)
	}
	return out
}
