package main

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/term"
)

// The help screen (F1 in a shared terminal) stays on the normal screen,
// without a full-screen mode or mouse capture, so selection and copy/paste
// work as usual: the topics and a search bar at the top, the selected topic
// below (as much as fits). Enter on an empty search prints the whole topic
// as ordinary text, into the scrollback, and closes.

// fuzzyMatch reports whether all runes of q appear in s in order (case
// insensitive).
func fuzzyMatch(s, q string) bool {
	s, q = strings.ToLower(s), strings.ToLower(q)
	for _, r := range q {
		i := strings.IndexRune(s, r)
		if i < 0 {
			return false
		}
		s = s[i+utf8.RuneLen(r):]
	}
	return true
}

// findTopic returns the topic for a number (1-based) or a name: titles
// containing it first, then fuzzy title matches, then topics whose text
// contains it. -1 if nothing matches.
func findTopic(topics []helpTopic, bodies []string, q string) int {
	q = strings.ToLower(strings.TrimSpace(q))
	if n, err := strconv.Atoi(q); err == nil {
		if n >= 1 && n <= len(topics) {
			return n - 1
		}
		return -1
	}
	for _, match := range []func(i int) bool{
		func(i int) bool { return strings.Contains(strings.ToLower(topics[i].title), q) },
		func(i int) bool { return fuzzyMatch(topics[i].title, q) },
		func(i int) bool { return len(q) > 2 && strings.Contains(strings.ToLower(bodies[i]), q) },
	} {
		for i := range topics {
			if match(i) {
				return i
			}
		}
	}
	return -1
}

type helpMenu struct {
	topics []helpTopic
	bodies []string
	cur    int
	query  string
	note   string
	print  bool // print the topic when closing
}

func (m *helpMenu) topicText() string {
	return bold("── "+m.topics[m.cur].title+" ──") + "\r\n" +
		strings.ReplaceAll(highlight(strings.TrimRight(m.bodies[m.cur], "\n")), "\n", "\r\n") + "\x1b[0m\r\n"
}

// Colours of the selected topic and of the search bar: black on yellow.
const selStyle = "30;43"

func styled(code, s string) string { return "\x1b[" + code + "m" + s + "\x1b[0m" }

func visibleLen(s string) int {
	n, esc := 0, false
	for _, r := range s {
		switch {
		case esc:
			if r >= 0x40 && r <= 0x7e && r != '[' {
				esc = false
			}
		case r == 0x1b:
			esc = true
		default:
			n++
		}
	}
	return n
}

// show draws the help on the visible screen (the scrollback is kept):
// the topics, the search bar under them, then as much of the selected topic
// as fits, and a hint line. The cursor ends in the search bar.
func (m *helpMenu) show() {
	cols, rows, err := term.GetSize(int(os.Stdout.Fd()))
	if err != nil || cols < 20 || rows < 10 {
		cols, rows = 80, 24
	}
	var b strings.Builder
	b.WriteString("\x1b[H\x1b[2J")
	used := 0

	// Topics, in two columns when they fit.
	width := 0
	for _, t := range m.topics {
		width = max(width, utf8.RuneCountInString(t.title)+6)
	}
	perRow := max(1, min(2, cols/width))
	for i, t := range m.topics {
		item := fmt.Sprintf(" %d %s ", i+1, t.title)
		pad := width - utf8.RuneCountInString(item)
		if i == m.cur {
			item = styled(selStyle, item)
		}
		b.WriteString(item)
		if (i+1)%perRow == 0 || i == len(m.topics)-1 {
			b.WriteString("\r\n")
			used++
		} else {
			b.WriteString(strings.Repeat(" ", max(pad, 1)))
		}
	}

	// The search bar, across the whole width.
	searchRow := used + 1
	bar := " help> " + m.query
	b.WriteString(styled(selStyle, bar+strings.Repeat(" ", max(cols-utf8.RuneCountInString(bar), 0))) + "\r\n")
	used++
	if m.note != "" {
		b.WriteString(yellow(m.note) + "\r\n")
		used++
	}

	// The selected topic: as much as fits above the hint line.
	b.WriteString(dim(strings.Repeat("─", cols)) + "\r\n")
	b.WriteString(bold("── "+m.topics[m.cur].title+" ──") + "\r\n")
	used += 2
	lines := strings.Split(highlight(strings.TrimRight(m.bodies[m.cur], "\n")), "\n")
	avail := rows - used - 2 // the "more" line and the hint line
	shown := 0
	for _, l := range lines {
		need := max(1, (visibleLen(l)+cols-1)/cols)
		if need > avail {
			break
		}
		b.WriteString(l + "\x1b[0m\r\n")
		avail -= need
		shown++
	}
	if shown < len(lines) {
		b.WriteString(dim(fmt.Sprintf("… %d more lines · Enter (empty line) prints the full topic", len(lines)-shown)) + "\r\n")
	}
	b.WriteString(dim("↑/↓ topic · number or name + Enter · Enter (empty) prints the topic and closes · Esc closes"))
	// Back to the search bar.
	fmt.Fprintf(&b, "\x1b[%d;%dH", searchRow, min(utf8.RuneCountInString(bar)+1, cols))
	_, _ = os.Stdout.WriteString(b.String())
}

// key handles one read of input, which may hold several keys (typed fast
// or pasted). It reports whether the help closes; m.print says whether the
// topic is printed on closing (Enter) or not (Esc).
func (m *helpMenu) key(p []byte) bool {
	s := string(p)
	m.note = ""
	for len(s) > 0 {
		tok := s[:1]
		switch {
		case s[0] == 0x1b && len(s) > 2 && s[1] == '[':
			j := 2
			for j < len(s) && (s[j] < 0x40 || s[j] > 0x7e) {
				j++
			}
			tok = s[:min(j+1, len(s))]
		case s[0] == 0x1b && len(s) > 2 && s[1] == 'O':
			tok = s[:3]
		case s[0] >= 0x80:
			_, n := utf8.DecodeRuneInString(s)
			tok = s[:n]
		}
		s = s[len(tok):]
		if m.token(tok) {
			return true
		}
	}
	return false
}

func (m *helpMenu) token(s string) bool {
	switch s {
	case "\x1b", "\x03", "\x07", "\x04": // Esc, Ctrl-C, Ctrl-G, Ctrl-D
		m.print = false
		return true
	case "\x1b[A", "\x1bOA", "\x10", "\x1b[Z": // ↑, Ctrl-P, Shift-Tab
		m.cur = (m.cur + len(m.topics) - 1) % len(m.topics)
		m.query = ""
		return false
	case "\x1b[B", "\x1bOB", "\x0e", "\t": // ↓, Ctrl-N, Tab
		m.cur = (m.cur + 1) % len(m.topics)
		m.query = ""
		return false
	case "\r", "\n":
		if strings.TrimSpace(m.query) == "" {
			m.print = true
			return true
		}
		if i := findTopic(m.topics, m.bodies, m.query); i >= 0 {
			m.cur = i
			m.note = ""
		} else {
			m.note = fmt.Sprintf("no topic matches %q", m.query)
		}
		m.query = ""
		return false
	case "\x7f", "\b":
		if r := []rune(m.query); len(r) > 0 {
			m.query = string(r[:len(r)-1])
		}
		return false
	case "\x15": // Ctrl-U
		m.query = ""
		return false
	}
	if strings.HasPrefix(s, "\x1b") {
		return false // other keys
	}
	for _, r := range s {
		if r >= 0x20 && r != 0x7f {
			m.query += string(r)
		}
	}
	return false
}

// runHelpMenu runs the help until it is closed; the last topic stays on
// screen.
func runHelpMenu(topics []helpTopic) error {
	m := &helpMenu{topics: topics, bodies: make([]string, len(topics))}
	for i, t := range topics {
		m.bodies[i] = t.body()
	}
	fd := int(os.Stdin.Fd())
	old, err := term.MakeRaw(fd)
	if err != nil {
		return err
	}
	defer func() { _ = term.Restore(fd, old) }()
	buf := make([]byte, 256)
	for {
		m.show()
		n, err := os.Stdin.Read(buf)
		if err != nil || m.key(buf[:n]) {
			fmt.Print("\x1b[H\x1b[2J")
			if m.print {
				fmt.Print(m.topicText())
			}
			return nil
		}
	}
}
