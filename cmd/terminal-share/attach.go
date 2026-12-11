package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"sync"
	"syscall"

	"golang.org/x/term"

	"github.com/terminal-share/terminal-share/internal/config"
	"github.com/terminal-share/terminal-share/internal/proto"
)

// cmdAttach reattaches this terminal to a shared terminal, like screen -r.
func cmdAttach(args []string) error {
	fs := flag.NewFlagSet("attach", flag.ExitOnError)
	parseFlags(fs, args)
	if fs.NArg() > 1 {
		return errors.New("usage: terminal-share attach [ID]")
	}
	if id := os.Getenv("TERMINAL_SHARE_ID"); id != "" {
		return fmt.Errorf("this shell is already inside shared terminal %s; detach first (%s d)", id, escapeName())
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	c, err := dial()
	if err != nil {
		return errors.New("no terminal-share server is running, so there is nothing to attach to")
	}
	defer c.Close()
	rows, cols := termSize()
	if err := c.send(proto.Request{Op: "attach", Session: fs.Arg(0), Rows: rows, Cols: cols}); err != nil {
		return err
	}
	resp, err := c.recv()
	if err != nil {
		return err
	}
	return runAttached(c, resp.Session.ID, cfg)
}

func termSize() (rows, cols uint16) {
	if w, h, err := term.GetSize(int(os.Stdout.Fd())); err == nil && w > 0 && h > 0 {
		return uint16(h), uint16(w)
	}
	return 24, 80
}

var escapeKeyName = "ctrl-a"

func escapeName() string { return escapeKeyName }

// runAttached connects this terminal to a hosted shell until the user
// detaches (escape key, then d) or the shell exits.
func runAttached(c *conn, id string, cfg *config.Config) error {
	escape, escapeOn, _ := config.ParseEscapeKey(cfg.EscapeKey)
	escapeKeyName = cfg.EscapeKey

	stdinTTY := isTerminal(os.Stdin)
	if stdinTTY {
		old, err := term.MakeRaw(int(os.Stdin.Fd()))
		if err != nil {
			return err
		}
		defer term.Restore(int(os.Stdin.Fd()), old)
	}

	var wmu sync.Mutex
	send := func(typ byte, p []byte) error {
		wmu.Lock()
		defer wmu.Unlock()
		return proto.WriteFrame(c.c, typ, p)
	}

	detached := make(chan struct{})
	var detachOnce sync.Once
	detach := func() { detachOnce.Do(func() { close(detached) }) }

	// Keystrokes, with the escape key handled here like screen's.
	go func() {
		buf := make([]byte, 4096)
		pending := false
		for {
			n, err := os.Stdin.Read(buf)
			if n > 0 {
				var out []byte
				for _, b := range buf[:n] {
					switch {
					case pending:
						pending = false
						switch b {
						case 'd', 'd' & 0x1f:
							detach()
							return
						case escape, 'a':
							out = append(out, escape)
						default:
							out = append(out, escape, b)
						}
					case escapeOn && b == escape:
						pending = true
					default:
						out = append(out, b)
					}
				}
				if len(out) > 0 && send(proto.FrameInput, out) != nil {
					return
				}
			}
			if err != nil {
				if !stdinTTY {
					return // input ended (scripted use): stay attached for output
				}
				detach()
				return
			}
		}
	}()

	// Window size changes.
	winch := make(chan os.Signal, 1)
	signal.Notify(winch, syscall.SIGWINCH)
	defer signal.Stop(winch)
	go func() {
		for range winch {
			rows, cols := termSize()
			_ = send(proto.FrameResize, proto.ResizePayload(rows, cols))
		}
	}()
	// Closing the window or being killed only detaches; the shell runs on.
	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP, syscall.SIGTERM)
	defer signal.Stop(hup)
	go func() {
		<-hup
		detach()
	}()

	ended := make(chan string, 1)
	go func() {
		for {
			typ, p, err := proto.ReadFrame(c.r)
			if err != nil {
				if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
					ended <- "the terminal-share server closed the connection"
				} else {
					ended <- err.Error()
				}
				return
			}
			switch typ {
			case proto.FrameOutput:
				_, _ = os.Stdout.Write(p)
			case proto.FrameEnd:
				ended <- string(p)
				return
			}
		}
	}()

	select {
	case <-detached:
		_ = c.c.Close()
		restore(stdinTTY)
		fmt.Printf("\r\n[detached from %s; the shell keeps running. Back: terminal-share attach %s]\r\n", id, id)
	case reason := <-ended:
		restore(stdinTTY)
		fmt.Printf("\r\n[terminal-share %s: %s]\r\n", id, reason)
	}
	return nil
}

// restore leaves raw mode before the final message (the deferred Restore
// would come too late for it).
func restore(tty bool) {
	if tty {
		fmt.Print("\x1b[0m")
	}
}
