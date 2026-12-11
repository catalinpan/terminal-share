// Package policy turns a command line into an argument list without a shell
// and decides whether a permission group allows it.
package policy

import (
	"fmt"
	"strings"
)

// Word is one parsed argument. Glob is true when it contains unquoted
// wildcard characters that should be expanded against the shared folder.
type Word struct {
	Text string
	Glob bool
}

// ErrShellSyntax explains that the command used shell features we do not run.
type ErrShellSyntax struct{ What string }

func (e *ErrShellSyntax) Error() string {
	return fmt.Sprintf("%s: commands run without a shell, so pipes, redirects, ';', '&&', "+
		"variables and command substitution are not available. Run one command per call "+
		"(stdout and stderr are returned separately), use the read_file/write_file/edit_file "+
		"tools for file contents, and quote special characters with single quotes", e.What)
}

// Split parses a command line using shell-like quoting rules:
// whitespace separates words, '…' is literal, "…" is literal except for \" and
// \\, and a backslash outside quotes escapes the next character. Any shell
// operator or expansion outside single quotes is rejected rather than being
// passed on as a literal, since the caller almost certainly expected a shell.
func Split(line string) ([]Word, error) {
	var (
		words   []Word
		cur     strings.Builder
		inWord  bool
		glob    bool
		runes   = []rune(line)
		special = func(r rune) bool { return strings.ContainsRune("|&;<>()`$", r) }
	)
	flush := func() {
		if inWord {
			words = append(words, Word{Text: cur.String(), Glob: glob})
		}
		cur.Reset()
		inWord, glob = false, false
	}
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		switch {
		case r == ' ' || r == '\t':
			flush()
		case r == '\n' || r == '\r':
			return nil, &ErrShellSyntax{"newline in command"}
		case r == '\'':
			inWord = true
			j := i + 1
			for j < len(runes) && runes[j] != '\'' {
				cur.WriteRune(runes[j])
				j++
			}
			if j >= len(runes) {
				return nil, fmt.Errorf("unterminated single quote")
			}
			i = j
		case r == '"':
			inWord = true
			j := i + 1
			for ; j < len(runes) && runes[j] != '"'; j++ {
				c := runes[j]
				if c == '\\' && j+1 < len(runes) && strings.ContainsRune("\"\\", runes[j+1]) {
					cur.WriteRune(runes[j+1])
					j++
					continue
				}
				if c == '$' || c == '`' {
					return nil, &ErrShellSyntax{fmt.Sprintf("%q inside double quotes (no variable or command expansion)", c)}
				}
				cur.WriteRune(c)
			}
			if j >= len(runes) {
				return nil, fmt.Errorf("unterminated double quote")
			}
			i = j
		case r == '\\':
			if i+1 >= len(runes) {
				return nil, fmt.Errorf("trailing backslash")
			}
			inWord = true
			cur.WriteRune(runes[i+1])
			i++
		case special(r):
			return nil, &ErrShellSyntax{fmt.Sprintf("shell operator %q", string(r))}
		case r == '~' && !inWord:
			return nil, &ErrShellSyntax{"'~' (there is no home directory here; use paths relative to the shared folder)"}
		default:
			inWord = true
			if r == '*' || r == '?' || r == '[' {
				glob = true
			}
			cur.WriteRune(r)
		}
	}
	flush()
	if len(words) == 0 {
		return nil, fmt.Errorf("empty command")
	}
	if strings.Contains(words[0].Text, "=") && !strings.Contains(words[0].Text, "/") {
		return nil, &ErrShellSyntax{"variable assignment before the command"}
	}
	return words, nil
}
