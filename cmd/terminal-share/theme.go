package main

import (
	"regexp"
	"strings"
)

// A quiet colour theme for help text (F1 help, share-help, --help): muted
// 256-colour tones that separate commands, flags, placeholders, links and
// comments from prose without drawing the eye. Plain text keeps the
// terminal's default colour. Off when colour is off (not a terminal,
// NO_COLOR).
const (
	themeCommand     = "38;5;110" // soft steel blue
	themeFlag        = "38;5;139" // muted mauve
	themePlaceholder = "38;5;180" // soft tan
	themeLink        = "38;5;108" // muted green
	themeComment     = "38;5;243" // grey
)

var (
	reToken   = regexp.MustCompile(`terminal-share://\S+|https?://\S+|<[^>\s]+>|\[[^\]]+\]|--?[a-zA-Z][\w-]*|\S+`)
	reLinkish = regexp.MustCompile(`terminal-share://[\w.…/]+|https?://[^\s)]+|<[^>\s]+>`)
	reHeading = regexp.MustCompile(`^[A-Z][A-Za-z ()-]{0,28}:$`) // short labels like "Usage:"
	cmdWords  = []string{"terminal-share", "share-help", "docker", "cd"}
	cmdEnds   = []string{"  ", " · ", ", ", ". ", " - ", " # ", ": "}
)

// commandAt reports the length of the command starting at l[i:] (0 if none):
// a command word followed by a space (or the end of the line), up to a
// column gap, " · ", ", ", ". ", " - ", a comment or the end of the line.
func commandAt(l string, i int) int {
	if i > 0 && !strings.ContainsRune(" \t:(", rune(l[i-1])) {
		return 0
	}
	for _, w := range cmdWords {
		if !strings.HasPrefix(l[i:], w) {
			continue
		}
		rest := l[i+len(w):]
		if rest != "" && rest[0] != ' ' {
			return 0 // terminal-share://..., terminal-share, prose
		}
		if strings.HasPrefix(rest, " - ") {
			return 0 // "terminal-share - description"
		}
		end := len(l) - i
		for _, e := range cmdEnds {
			if j := strings.Index(l[i+len(w):], e); j >= 0 && len(w)+j < end {
				end = len(w) + j
			}
		}
		return end
	}
	return 0
}

// highlight colours help text, line by line. The input must be plain text.
func highlight(text string) string {
	if !colour {
		return text
	}
	lines := strings.Split(text, "\n")
	for i, l := range lines {
		lines[i] = highlightLine(l)
	}
	return strings.Join(lines, "\n")
}

func highlightLine(l string) string {
	if reHeading.MatchString(strings.TrimSpace(l)) && !strings.HasPrefix(l, " ") {
		return style("1", l)
	}
	// A comment: " # ..." to the end of the line.
	comment := ""
	if i := strings.Index(l, "   # "); i >= 0 {
		l, comment = l[:i], style(themeComment, l[i:])
	} else if i := strings.Index(l, " # "); i >= 0 && strings.Contains(l[:i], "terminal-share") {
		l, comment = l[:i], style(themeComment, l[i:])
	}
	// The continuation of a command's options ("    [--ttl 2h] [-d]"), or an
	// option line ("  --config FILE   description"): options up to the gap.
	if t := strings.TrimLeft(l, " "); strings.HasPrefix(t, "[") || (strings.HasPrefix(t, "-") && len(t) > 1 && t[1] != ' ') {
		indent := l[:len(l)-len(t)]
		opts, desc, _ := strings.Cut(t, "  ")
		if desc != "" {
			desc = "  " + desc
		}
		return indent + command(opts) + prose(desc) + comment
	}
	var b strings.Builder
	last := 0
	for i := 0; i < len(l); i++ {
		if n := commandAt(l, i); n > 0 {
			b.WriteString(prose(l[last:i]))
			b.WriteString(command(l[i : i+n]))
			i += n - 1
			last = i + 1
		}
	}
	b.WriteString(prose(l[last:]))
	return b.String() + comment
}

// command colours the words of a command line.
func command(c string) string {
	return reToken.ReplaceAllStringFunc(c, func(t string) string {
		switch {
		case strings.HasPrefix(t, "terminal-share://") || strings.HasPrefix(t, "http"):
			return style(themeLink, t)
		case strings.HasPrefix(t, "<") || strings.HasPrefix(t, "[") || isPlaceholder(t):
			return style(themePlaceholder, t)
		case strings.HasPrefix(t, "-") && len(t) > 1:
			return style(themeFlag, t)
		}
		return style(themeCommand, t)
	})
}

// prose colours links and <placeholders> inside ordinary text.
func prose(s string) string {
	return reLinkish.ReplaceAllStringFunc(s, func(t string) string {
		if strings.HasPrefix(t, "<") {
			return style(themePlaceholder, t)
		}
		return style(themeLink, t)
	})
}

func isPlaceholder(t string) bool {
	t = strings.TrimSuffix(t, "...")
	if len(t) < 2 {
		return false
	}
	for _, r := range t {
		if (r < 'A' || r > 'Z') && r != '_' {
			return false
		}
	}
	return true
}
