package main

import (
	"bufio"
	"flag"
	"fmt"
	"os"
	"strings"
	"unicode"

	"golang.org/x/term"

	"github.com/terminal-share/terminal-share/internal/proto"
)

// prompter answers approval requests interactively in `log` and
// `share --watch`. Requests are answered oldest first.
type prompter struct {
	notify      bool
	interactive bool
	queue       []*proto.Event
	lines       chan string
}

func newPrompter(notify bool) *prompter {
	p := &prompter{notify: notify, interactive: isTerminal(os.Stdin), lines: make(chan string)}
	if p.interactive {
		go func() {
			sc := bufio.NewScanner(os.Stdin)
			for sc.Scan() {
				p.lines <- strings.TrimSpace(sc.Text())
			}
		}()
	}
	return p
}

func (p *prompter) event(ev *proto.Event) {
	switch ev.Kind {
	case "ask":
		p.queue = append(p.queue, ev)
		desktopNotify(p.notify, "approval requested: "+ev.Summary)
		if len(p.queue) == 1 {
			p.prompt()
		}
	case "approved", "rejected":
		for i, q := range p.queue {
			if q.Approval == ev.Approval {
				p.queue = append(p.queue[:i], p.queue[i+1:]...)
				if i == 0 && len(p.queue) > 0 {
					p.prompt()
				}
				break
			}
		}
	}
}

func (p *prompter) prompt() {
	head := p.queue[0]
	if !p.interactive {
		fmt.Printf("         answer with: terminal-share approve %s [--always]  |  terminal-share deny %s\n", head.Approval, head.Approval)
		return
	}
	more := ""
	if n := len(p.queue) - 1; n > 0 {
		more = dim(fmt.Sprintf("  (%d more waiting)", n))
	}
	fmt.Printf("%s %s  %s %s  %s%s\n> ", yellow("  allow"), bold(head.Summary),
		"[y] once", "[a] always in this share", "[n] no", more)
}

func (p *prompter) answer(line string) {
	if len(p.queue) == 0 || line == "" {
		return
	}
	decision := map[string]string{"y": "once", "yes": "once", "a": "always", "always": "always", "n": "deny", "no": "deny"}[strings.ToLower(line)]
	if decision == "" {
		fmt.Print("  type y, a or n\n> ")
		return
	}
	if _, err := request(proto.Request{Op: "decide", Approval: p.queue[0].Approval, Decision: decision}); err != nil {
		fmt.Printf("  %s\n", red(err.Error()))
	}
	// The approved/rejected event removes it from the queue.
}

// desktopNotify asks the terminal to show a notification (OSC 9). Terminals
// that do not support it ignore the sequence.
func desktopNotify(enabled bool, msg string) {
	if !enabled || !isTerminal(os.Stdout) {
		return
	}
	clean := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, msg)
	if len(clean) > 200 {
		clean = clean[:200] + "…"
	}
	fmt.Fprintf(os.Stdout, "\x1b]9;terminal-share: %s\x07", clean)
}

func isTerminal(f *os.File) bool { return term.IsTerminal(int(f.Fd())) }

// cmdDecide implements `approve` and `deny`.
func cmdDecide(args []string, deny bool) error {
	name := "approve"
	if deny {
		name = "deny"
	}
	fs := flag.NewFlagSet(name, flag.ExitOnError)
	always := false
	if !deny {
		fs.BoolVar(&always, "always", false, "also allow this exact command for the rest of the share")
	}
	parseFlags(fs, args)
	req := proto.Request{Op: "decide", Decision: "once"}
	switch {
	case deny:
		req.Decision = "deny"
	case always:
		req.Decision = "always"
	}
	if fs.NArg() > 0 {
		req.Approval = fs.Arg(0)
	} else {
		// Inside a share's shell: the oldest request of that share.
		req.Session = os.Getenv("TERMINAL_SHARE_ID")
	}
	resp, err := request(req)
	if err != nil {
		return err
	}
	verb := map[string]string{"once": "approved", "always": "approved for the rest of the share", "deny": "denied"}[req.Decision]
	fmt.Printf("%s: %s\n", verb, resp.Event.Summary)
	return nil
}

func cmdPending(args []string) error {
	resp, err := request(proto.Request{Op: "pending"})
	if err != nil {
		return err
	}
	if len(resp.Approvals) == 0 {
		fmt.Println("Nothing is waiting for approval.")
		return nil
	}
	for _, ev := range resp.Approvals {
		fmt.Printf("%s  %s  %s  %s\n", bold(ev.Approval), dim(ev.Time.Local().Format("15:04:05")), dim(ev.Session), ev.Summary)
	}
	fmt.Println(dim("\nterminal-share approve ID [--always]  |  terminal-share deny ID"))
	return nil
}
