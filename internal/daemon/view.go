package daemon

import (
	"fmt"
	"strings"
	"time"

	"github.com/terminal-share/terminal-share/internal/proto"
	"github.com/terminal-share/terminal-share/internal/termhub"
)

// What the Agent does is shown in the shared terminal: its commands as if typed
// at a prompt, with their output live, and its file operations as one line.
// Everything that comes from the Agent or its commands is sanitized so it cannot
// send escape sequences to the user's terminal.

const (
	sgrPrompt = "\x1b[1;36m"
	sgrBold   = "\x1b[1m"
	sgrDim    = "\x1b[2m"
	sgrRed    = "\x1b[31m"
	sgrYellow = "\x1b[33m"
	sgrGreen  = "\x1b[32m"
	sgrReset  = "\x1b[0m"
)

func (s *Session) term() *termhub.Hub { return s.hub.Load() }

// show writes lines (ending in \n) into the shared terminal, if there is one.
func (s *Session) show(lines string) {
	if h := s.term(); h != nil {
		h.Inject([]byte(lines))
	}
}

// clean makes the Agent-provided text safe and keeps it on one line.
func clean(t string) string {
	t = strings.NewReplacer("\r", `\r`, "\n", `\n`).Replace(t)
	return string(termhub.Sanitize([]byte(t)))
}

// Everything shown on behalf of the other side starts with who did it:
// 🤖 an agent, 👤 a person (terminal-share connect).
func label(who string) string {
	if who == "" {
		return "🤖"
	}
	return who
}

func promptLine(who, cmd string) string {
	return label(who) + " " + sgrPrompt + "$" + sgrReset + " " + sgrBold + clean(cmd) + sgrReset + "\n"
}

func (s *Session) showDenied(who, cmd, reason string) {
	s.show(promptLine(who, cmd) + sgrRed + "  ✗ " + clean(reason) + sgrReset + "\n")
}

func (s *Session) showRunStart(who, cmd string) { s.show(promptLine(who, cmd)) }

func (s *Session) showRunEnd(code int, dur time.Duration, timedOut bool, timeout time.Duration) {
	status := fmt.Sprintf("[exit %d · %.1fs]", code, dur.Seconds())
	if timedOut {
		status = fmt.Sprintf("[killed after the %s timeout]", timeout)
	}
	style := sgrDim
	if code != 0 {
		style = sgrYellow
	}
	s.show(style + status + sgrReset + "\n")
}

// showEvent shows the events that are not commands (those are shown live by
// the run tool).
func (s *Session) showEvent(ev proto.Event) {
	if s.term() == nil {
		return
	}
	one := func(what string) { s.show(label(ev.Who) + " " + sgrDim + "· " + clean(what) + sgrReset + "\n") }
	switch ev.Kind {
	case "info":
		one("share_info")
	case "read":
		one("read " + ev.Summary)
	case "write":
		one("wrote " + ev.Summary)
	case "edit":
		one("edited " + ev.Summary)
	case "list":
		one("listed " + ev.Summary)
	case "search":
		one("searched " + ev.Summary)
	case "terminal":
		one(ev.Summary)
	case "reload":
		style := sgrDim
		if strings.Contains(ev.Summary, "not reloaded") {
			style = sgrYellow
		}
		s.show(style + "[terminal-share] " + clean(ev.Summary) + sgrReset + "\n")
	case "type":
		// Shown just before the typed text appears at the prompt.
		s.show(label(ev.Who) + " " + sgrDim + "⌨ " + clean(ev.Summary) + sgrReset + "\n")
	case "ask":
		// The question itself is a menu (see menu.go); here only the
		// desktop notification (OSC 9: Ghostty, iTerm2, kitty, WezTerm).
		if s.spec().Notify {
			note := strings.Map(func(r rune) rune {
				if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) {
					return -1
				}
				return r
			}, strings.TrimPrefix(ev.Summary, "⌨ "))
			s.term().SendClients([]byte("\x1b]9;terminal-share: approval requested: " + note + "\x07"))
		}
	case "close":
		if ev.Summary != "shell exited" && ev.Summary != "server stopped" {
			s.show(sgrYellow + "[terminal-share] share ended (" + clean(ev.Summary) + "): link revoked; shell still open (exit to close)" + sgrReset + "\n")
		}
	}
}
