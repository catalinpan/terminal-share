package daemon

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/catalinpan/terminal-share/internal/proto"
)

// An approval is a command no granted group allows, waiting for the user.
type approval struct {
	ID      string
	session *Session
	event   proto.Event
	answer  chan string // "once", "always" or "deny"; buffered
	menu    *menu       // the question in the shared terminal, if there is one
}

var errNoAnswer = errors.New("no answer")

// ask blocks until the user answers, the request times out, the call is
// cancelled or the share ends. It returns "once", "always" or "deny".
func (d *Daemon) ask(ctx context.Context, s *Session, who string, argv []string, cwd string) (string, error) {
	if s.spec().AutoApprove {
		summary := strings.Join(argv, " ")
		if cwd != "." {
			summary += "   (in " + cwd + ")"
		}
		d.emit(s, proto.Event{Kind: "approved", Summary: summary + "  (auto)", Who: who})
		return "once", nil
	}
	b := make([]byte, 2)
	_, _ = rand.Read(b)
	a := &approval{ID: hex.EncodeToString(b), session: s, answer: make(chan string, 1)}
	summary := strings.Join(argv, " ")
	if cwd != "." {
		summary += "   (in " + cwd + ")"
	}
	// Complete the request before others can see it.
	a.event = proto.Event{Time: time.Now(), Session: s.ID, Root: s.spec().Root, Kind: "ask", Summary: summary, Approval: a.ID, Who: who}
	if h := s.term(); h != nil {
		a.menu = newMenu(h, who, summary, func(decision string) { _, _ = d.decide(a.ID, "", decision) })
	}
	d.mu.Lock()
	d.approvals = append(d.approvals, a)
	d.mu.Unlock()
	defer d.removeApproval(a)
	d.emit(s, a.event)
	result := ""
	if a.menu != nil {
		a.menu.open()
		defer func() {
			a.menu.finish(result)
			s.menuClosed.Store(time.Now().UnixNano())
		}()
	}
	shown := strings.TrimPrefix(summary, "⌨ ")

	timeout := s.spec().ApprovalTimeout
	if timeout <= 0 {
		timeout = 2 * time.Minute
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case ans := <-a.answer:
		kind := "approved"
		if ans == "deny" {
			kind = "rejected"
		}
		switch ans {
		case "once":
			result = "  " + sgrGreen + "✓ Allowed: " + clean(shown) + sgrReset
		case "always":
			result = "  " + sgrGreen + "✓ Allowed, and from now on in this share: " + clean(shown) + sgrReset
		default:
			result = "  " + sgrRed + "✗ Declined: " + clean(shown) + sgrReset
		}
		d.emit(s, proto.Event{Kind: kind, Summary: summary + "  (" + ans + ")", Approval: a.ID, Who: who})
		return ans, nil
	case <-timer.C:
		result = "  " + sgrYellow + "✗ Not answered within " + timeout.String() + ": " + clean(shown) + sgrReset
		d.emit(s, proto.Event{Kind: "rejected", Summary: summary + "  (no answer within " + timeout.String() + ")", Approval: a.ID, Who: who})
		return "", fmt.Errorf("%w within %s", errNoAnswer, timeout)
	case <-ctx.Done():
		result = "  " + sgrDim + "✗ Request withdrawn: " + clean(shown) + sgrReset
		d.emit(s, proto.Event{Kind: "rejected", Summary: summary + "  (request cancelled)", Approval: a.ID, Who: who})
		return "", ctx.Err()
	case <-s.ctx.Done():
		return "", errors.New("the share ended")
	}
}

func (d *Daemon) removeApproval(a *approval) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for i, x := range d.approvals {
		if x == a {
			d.approvals = append(d.approvals[:i], d.approvals[i+1:]...)
			return
		}
	}
}

// decide answers a pending request: by id, or the oldest one (in session if
// given).
func (d *Daemon) decide(id, session, decision string) (*proto.Event, error) {
	switch decision {
	case "once", "always", "deny":
	default:
		return nil, fmt.Errorf("decision must be once, always or deny, not %q", decision)
	}
	d.mu.Lock()
	var found *approval
	for _, a := range d.approvals {
		if (id != "" && a.ID == id) || (id == "" && (session == "" || a.session.ID == session)) {
			found = a
			break
		}
	}
	d.mu.Unlock()
	if found == nil {
		if id != "" {
			return nil, fmt.Errorf("no pending request %s (it may have been answered or timed out)", id)
		}
		return nil, errors.New("nothing is waiting for approval")
	}
	select {
	case found.answer <- decision:
	default:
		return nil, fmt.Errorf("request %s was already answered", found.ID)
	}
	ev := found.event
	return &ev, nil
}

func (d *Daemon) pendingApprovals(session string) []proto.Event {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []proto.Event
	for _, a := range d.approvals {
		if session == "" || a.session.ID == session {
			out = append(out, a.event)
		}
	}
	return out
}

// answerKey sends keys typed in a shared terminal to the question it shows
// (the oldest open request of that share). It reports whether the keys
// were taken; they are not, if nothing is asked or the question is not on
// screen (a full-screen program has the terminal).
func (d *Daemon) answerKey(s *Session, p []byte) bool {
	d.mu.Lock()
	var oldest *approval
	for _, a := range d.approvals {
		if a.session == s {
			oldest = a
			break
		}
	}
	d.mu.Unlock()
	if oldest == nil || oldest.menu == nil {
		// The mouse button release (or a cursor report) of the click that
		// answered the last question arrives just after it closed: it was
		// meant for the menu, not the shell.
		if time.Since(time.Unix(0, s.menuClosed.Load())) < time.Second && isTerminalReport(p) {
			return true
		}
		return false
	}
	if h := s.term(); h != nil && h.FullScreen() {
		return false
	}
	oldest.menu.input(p)
	return true
}

// isTerminalReport reports whether p consists only of mouse reports
// (ESC [ < ... M/m) and cursor position reports (ESC [ row ; col R).
func isTerminalReport(p []byte) bool {
	if len(p) == 0 {
		return false
	}
	for len(p) > 0 {
		if p[0] != 0x1b {
			return false
		}
		seq, n := escapeSeq(p)
		isMouse := strings.HasPrefix(seq, "\x1b[<") && (strings.HasSuffix(seq, "M") || strings.HasSuffix(seq, "m"))
		_, isCPR := parseCPR(seq)
		if !isMouse && !(isCPR && strings.HasSuffix(seq, "R")) {
			return false
		}
		p = p[n:]
	}
	return true
}
