package termhub

import (
	"bufio"
	"errors"
	"io"
	"strings"
	"unicode/utf8"
)

// RenderPlain turns terminal output into plain lines: carriage returns,
// backspaces, cursor moves along the line and line erases are applied, and
// colours and other escape sequences are dropped.
func RenderPlain(r io.Reader, w io.Writer) error {
	br := bufio.NewReader(r)
	bw := bufio.NewWriter(w)
	defer bw.Flush()
	var line []rune
	col := 0
	put := func(c rune) {
		for len(line) < col {
			line = append(line, ' ')
		}
		if col < len(line) {
			line[col] = c
		} else {
			line = append(line, c)
		}
		col++
	}
	for {
		c, _, err := br.ReadRune()
		if err != nil {
			if len(line) > 0 {
				bw.WriteString(string(line) + "\n")
			}
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		switch {
		case c == '\n':
			bw.WriteString(strings.TrimRight(string(line), " ") + "\n")
			line, col = line[:0], 0
		case c == '\r':
			col = 0
		case c == '\b':
			if col > 0 {
				col--
			}
		case c == '\t':
			for {
				put(' ')
				if col%8 == 0 {
					break
				}
			}
		case c == 0x1b:
			next, _, err := br.ReadRune()
			if err != nil {
				continue
			}
			switch next {
			case '[':
				var params []byte
				final := byte(0)
				for {
					b, err := br.ReadByte()
					if err != nil {
						break
					}
					if b >= 0x40 && b <= 0x7e {
						final = b
						break
					}
					params = append(params, b)
				}
				n := 1
				if v, ok := atoiParam(params); ok && v > 0 {
					n = v
				}
				switch final {
				case 'K', 'J': // erase to the end of the line (or screen)
					if col < len(line) {
						line = line[:col]
					}
				case 'C':
					col += n
				case 'D':
					col = max(col-n, 0)
				case 'G':
					col = n - 1
				}
			case ']': // OSC: skip to BEL or ESC \
				for {
					b, err := br.ReadByte()
					if err != nil || b == 0x07 {
						break
					}
					if b == 0x1b {
						_, _ = br.ReadByte()
						break
					}
				}
			}
		case c < 0x20 || c == 0x7f || c == utf8.RuneError:
		default:
			put(c)
		}
	}
}

func atoiParam(p []byte) (int, bool) {
	n, ok := 0, false
	for _, c := range p {
		if c < '0' || c > '9' {
			break
		}
		n, ok = n*10+int(c-'0'), true
	}
	return n, ok
}
