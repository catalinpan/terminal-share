package termhub

import (
	"bytes"
	"fmt"
	"sync"
	"unicode/utf8"
)

// Sanitize makes command output safe to show in the user's terminal: escape
// sequences and other control characters (which could retitle the window,
// write the clipboard, or fake prompts) are shown as ^[ etc. Newlines, tabs
// and carriage returns are kept.
func Sanitize(b []byte) []byte {
	out := make([]byte, 0, len(b))
	for len(b) > 0 {
		r, size := utf8.DecodeRune(b)
		switch {
		case r == utf8.RuneError && size <= 1:
			out = append(out, "�"...)
		case r == '\n' || r == '\t' || r == '\r':
			out = append(out, byte(r))
		case r < 0x20:
			out = append(out, '^', byte(r)+'@')
		case r == 0x7f:
			out = append(out, "^?"...)
		case r >= 0x80 && r < 0xa0:
			out = append(out, fmt.Sprintf("\\u%04x", r)...)
		default:
			out = append(out, b[:size]...)
		}
		b = b[size:]
	}
	return out
}

// A LineWriter shows a command's output in the session as it arrives, a
// complete line at a time, sanitized, with an optional style per line.
type LineWriter struct {
	h      *Hub
	mu     *sync.Mutex // shared by a command's stdout and stderr writers
	style  string      // SGR parameters, e.g. "31" for red; "" for none
	max    *int        // bytes left to show, shared likewise
	note   *bool
	prefix string // before every line, e.g. a dim gutter
	buf    []byte
}

// NewLineWriters returns writers for a command's stdout and stderr (shown
// in red) that together show at most max bytes; every line starts with
// prefix.
func (h *Hub) NewLineWriters(max int, prefix string) (stdout, stderr *LineWriter) {
	mu, note := &sync.Mutex{}, new(bool)
	left := max
	return &LineWriter{h: h, mu: mu, max: &left, note: note, prefix: prefix},
		&LineWriter{h: h, mu: mu, max: &left, note: note, style: "31", prefix: prefix}
}

func (w *LineWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf = append(w.buf, p...)
	var out []byte
	if i := bytes.LastIndexByte(w.buf, '\n'); i >= 0 {
		out = w.take(w.buf[:i+1])
		w.buf = append(w.buf[:0], w.buf[i+1:]...)
	} else if len(w.buf) > 4096 {
		// A very long line: show it in pieces, cut at a character boundary.
		cut := len(w.buf)
		for cut > 0 && !utf8.RuneStart(w.buf[cut-1]) {
			cut--
		}
		if cut > 0 {
			cut--
		}
		if cut == 0 {
			cut = len(w.buf)
		}
		out = w.take(append(append([]byte(nil), w.buf[:cut]...), '\n'))
		w.buf = append(w.buf[:0], w.buf[cut:]...)
	}
	if len(out) > 0 {
		w.h.Inject(out)
	}
	return len(p), nil
}

// Close shows what is left of an unfinished last line.
func (w *LineWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.buf) > 0 {
		if out := w.take(append(w.buf, '\n')); len(out) > 0 {
			w.h.Inject(out)
		}
		w.buf = nil
	}
	return nil
}

// take applies the size limit, sanitizes and styles complete lines.
func (w *LineWriter) take(lines []byte) []byte {
	if *w.max <= 0 {
		if !*w.note {
			*w.note = true
			return []byte("\x1b[2m… output truncated here (full output returned to the caller up to its limit)\x1b[0m\n")
		}
		return nil
	}
	if len(lines) > *w.max {
		lines = append(lines[:*w.max:*w.max], '\n')
	}
	*w.max -= len(lines)
	clean := Sanitize(lines)
	if w.style == "" && w.prefix == "" {
		return clean
	}
	var b bytes.Buffer
	for _, line := range bytes.SplitAfter(clean, []byte("\n")) {
		if len(line) == 0 {
			continue
		}
		body := bytes.TrimSuffix(line, []byte("\n"))
		b.WriteString(w.prefix)
		if w.style != "" {
			b.WriteString("\x1b[" + w.style + "m")
			b.Write(body)
			b.WriteString("\x1b[0m\n")
		} else {
			b.Write(body)
			b.WriteString("\n")
		}
	}
	return b.Bytes()
}
