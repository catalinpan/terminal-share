package daemon

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/terminal-share/terminal-share/internal/policy"
	"github.com/terminal-share/terminal-share/internal/termhub"
)

// Tools that work in the shared terminal itself: reading what it shows, and
// typing commands into it as the user would. Typed commands run in the
// user's shell (or wherever it is, e.g. an ssh session), not in the sandbox,
// so they need the user's approval unless terminal_control = "groups" and
// the groups allow them.

type readTerminalIn struct {
	shareArg
	Lines int `json:"lines,omitempty" jsonschema:"how many of the last lines to return (default 100, max 2000)"`
}

type terminalRunIn struct {
	shareArg
	Command        string `json:"command" jsonschema:"the command line to type at the terminal's prompt, e.g. 'systemctl status nginx' or 'ssh web-1'"`
	TimeoutSeconds int    `json:"timeout_seconds,omitempty" jsonschema:"how long to wait for it to finish before returning what it printed so far (default 30)"`
}

type terminalKeysIn struct {
	shareArg
	Key string `json:"key" jsonschema:"one of: ctrl-c (interrupt), q (quit a pager), escape"`
}

func (d *Daemon) terminalOf(s *Session) (*termhub.Hub, error) {
	h := s.term()
	if h == nil {
		return nil, errors.New("this share has no terminal (it was started with --watch); use run instead")
	}
	select {
	case <-h.Done():
		return nil, errors.New("the shared terminal has been closed")
	default:
	}
	return h, nil
}

func plain(b []byte) string {
	var out strings.Builder
	_ = termhub.RenderPlain(bytes.NewReader(b), &out)
	return out.String()
}

func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

func (d *Daemon) toolReadTerminal(_ context.Context, req *mcp.CallToolRequest, in readTerminalIn) (*mcp.CallToolResult, any, error) {
	who := whoOf(req)
	s, err := d.session(in.Share)
	if err != nil {
		return nil, nil, err
	}
	h, err := d.terminalOf(s)
	if err != nil {
		return nil, nil, err
	}
	n := in.Lines
	if n <= 0 {
		n = 100
	}
	n = min(n, 2000)
	d.emitSimple(s, who, "terminal", fmt.Sprintf("read the terminal (last %d lines)", n), nil, 0)
	var b strings.Builder
	b.WriteString(lastLines(plain(h.ShellTail()), n))
	b.WriteString("\n--- state ---\n")
	switch {
	case h.FullScreen():
		b.WriteString("A full-screen program (editor, pager, top...) is open.\n")
	case h.UserTyping():
		b.WriteString("The user is typing a command right now.\n")
	case s.atPrompt(h.CurrentLine()):
		fmt.Fprintf(&b, "At a shell prompt: %q\n", h.CurrentLine())
	default:
		fmt.Fprintf(&b, "Not at a recognisable prompt (a program may be running or waiting for input); last line: %q\n", h.CurrentLine())
	}
	return text(b.String()), nil, nil
}

// looksLikePrompt guesses whether the cursor line is a shell prompt waiting
// for a command: it ends in $, #, %, > or a common prompt symbol.
func looksLikePrompt(line string) bool {
	t := strings.TrimRight(line, " ")
	if t == "" {
		return false
	}
	for _, end := range []string{"$", "#", "%", ">", "❯", "➜", "λ", "»"} {
		if strings.HasSuffix(t, end) {
			return true
		}
	}
	return false
}

func (d *Daemon) toolTerminalRun(ctx context.Context, req *mcp.CallToolRequest, in terminalRunIn) (*mcp.CallToolResult, any, error) {
	who := whoOf(req)
	s, err := d.session(in.Share)
	if err != nil {
		return nil, nil, err
	}
	if s.spec().Control == "off" || s.spec().Control == "" {
		return nil, nil, errors.New("typing into the terminal is disabled for this share (--control off); use run, or a share with --control groups or ask")
	}
	h, err := d.terminalOf(s)
	if err != nil {
		return nil, nil, err
	}
	line := strings.TrimSpace(in.Command)
	if line == "" || strings.ContainsAny(line, "\r\n") || strings.ContainsFunc(line, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return nil, nil, errors.New("give one command line, without newlines or control characters")
	}

	// Policy: deny rules are final; the groups decide what may be typed
	// without asking (terminal_control = "groups"); everything else asks.
	needAsk := true
	if words, perr := policy.Split(line); perr == nil {
		argv := make([]string, len(words))
		for i, w := range words {
			argv[i] = w.Text
		}
		if len(argv) == 0 {
			return nil, nil, errors.New("empty command")
		}
		var denied *policy.DeniedError
		if err := s.policy().CheckDeny(argv); errors.As(err, &denied) {
			s.denied.Add(1)
			d.emitSimple(s, who, "denied", "⌨ "+line, nil, 0)
			s.show(sgrRed + who + " ⌨ " + clean(line) + "  ✗ " + clean(err.Error()) + sgrReset + "\n")
			return nil, nil, err
		}
		if s.spec().Control == "groups" && s.policy().Check(argv) == nil {
			needAsk = false
		}
	}
	key := []string{"⌨", line}
	if needAsk && s.isApproved(key) {
		needAsk = false
	}

	if err := terminalReady(s, h); err != nil {
		return nil, nil, err
	}
	if needAsk {
		answer, err := d.ask(ctx, s, who, key, ".")
		switch {
		case err != nil:
			s.denied.Add(1)
			return nil, nil, fmt.Errorf("typing %q was not approved (%v)", line, err)
		case answer == "deny":
			s.denied.Add(1)
			return nil, nil, fmt.Errorf("the owner declined typing %q; do not retry without asking", line)
		case answer == "always":
			s.approve(key)
		}
		// The terminal may have changed while the user decided.
		if err := terminalReady(s, h); err != nil {
			return nil, nil, err
		}
	}

	timeout := 30 * time.Second
	if in.TimeoutSeconds > 0 {
		timeout = time.Duration(in.TimeoutSeconds) * time.Second
	}
	timeout = min(timeout, s.spec().Limits.MaxTimeout.Duration)

	s.commands.Add(1)
	d.emitSimple(s, who, "type", line, nil, 0)
	start := time.Now()
	mark := h.ShellMark()
	h.Type([]byte(line + "\r"))

	finished := false
	deadline := time.Now().Add(timeout)
wait:
	for {
		select {
		case <-ctx.Done():
			break wait
		case <-h.Done():
			finished = true
			break wait
		case <-time.After(100 * time.Millisecond):
		}
		out, quiet := h.ShellSince(mark)
		if quiet >= 400*time.Millisecond && len(out) > len(line) && !h.FullScreen() && s.atPrompt(h.CurrentLine()) &&
			!strings.HasSuffix(strings.TrimRight(h.CurrentLine(), " "), strings.TrimSpace(line)) {
			finished = true
			break
		}
		if time.Now().After(deadline) {
			break
		}
	}
	out, _ := h.ShellSince(mark)
	result := plain(out)
	if max := s.spec().Limits.MaxOutputBytes; len(result) > max {
		result = "[earlier output cut]\n" + result[len(result)-max:]
	}
	var b strings.Builder
	if finished {
		fmt.Fprintf(&b, "Typed into the terminal and back at the prompt after %.1fs. Output (including the echoed command and the new prompt):\n", time.Since(start).Seconds())
	} else {
		fmt.Fprintf(&b, "Typed into the terminal; still running after %s (or waiting for input). Output so far:\n", timeout)
	}
	b.WriteString(result)
	if !finished {
		b.WriteString("\n\nCall read_terminal to check on it later, or terminal_keys ctrl-c to interrupt it. Passwords and confirmations are left to the owner.")
	}
	return text(b.String()), nil, nil
}

// terminalReady refuses to type while the user is typing, while a
// full-screen program runs, or when the terminal is not at a prompt
// (something is running, or a password prompt is waiting).
func terminalReady(s *Session, h *termhub.Hub) error {
	switch {
	case h.UserTyping():
		return errors.New("the terminal owner is typing; retry shortly")
	case h.FullScreen():
		return errors.New("a full-screen program (editor, pager...) is open in the terminal; use terminal_keys (q or escape) or ask the owner to close it")
	case !s.atPrompt(h.CurrentLine()):
		return fmt.Errorf("the terminal is not at a shell prompt (its last line is %q): a program may be running or waiting for input. check with read_terminal, interrupt with terminal_keys ctrl-c, or ask the owner", h.CurrentLine())
	}
	return nil
}

func (d *Daemon) toolTerminalKeys(_ context.Context, req *mcp.CallToolRequest, in terminalKeysIn) (*mcp.CallToolResult, any, error) {
	who := whoOf(req)
	s, err := d.session(in.Share)
	if err != nil {
		return nil, nil, err
	}
	if s.spec().Control == "off" || s.spec().Control == "" {
		return nil, nil, errors.New("typing into the terminal is disabled for this share (--control off)")
	}
	h, err := d.terminalOf(s)
	if err != nil {
		return nil, nil, err
	}
	keys := map[string][]byte{"ctrl-c": {0x03}, "q": {'q'}, "escape": {0x1b}}
	k, ok := keys[strings.ToLower(strings.TrimSpace(in.Key))]
	if !ok {
		return nil, nil, errors.New("key must be ctrl-c, q or escape")
	}
	if h.UserTyping() {
		return nil, nil, errors.New("the terminal owner is typing; retry shortly")
	}
	d.emitSimple(s, who, "type", "key "+in.Key, nil, 0)
	mark := h.ShellMark()
	h.Type(k)
	time.Sleep(500 * time.Millisecond)
	out, _ := h.ShellSince(mark)
	return text(fmt.Sprintf("Sent %s. The terminal printed:\n%s", in.Key, plain(out))), nil, nil
}
