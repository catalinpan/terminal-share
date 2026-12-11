package daemon

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/terminal-share/terminal-share/internal/proto"
	"github.com/terminal-share/terminal-share/internal/termhub"
)

// hosted is a share whose shell the server runs, like a screen session: it
// keeps running when the terminal window that started it closes, and any
// terminal can attach to it. The share (the link) can end before the shell.
type hosted struct {
	s        *Session
	hub      *termhub.Hub
	logPath  string
	metaPath string

	mu   sync.Mutex
	meta proto.TranscriptMeta
}

func (h *hosted) saveMeta() {
	h.mu.Lock()
	b, _ := json.MarshalIndent(h.meta, "", "  ")
	h.mu.Unlock()
	_ = os.WriteFile(h.metaPath, append(b, '\n'), 0o600)
}

// startHosted runs the user's shell for share s, recording everything it
// shows in a transcript.
func (d *Daemon) startHosted(s *Session, sh proto.ShellSpec, banner string, rows, cols uint16) (*hosted, error) {
	dir := proto.TranscriptDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	base := filepath.Join(dir, s.Created.Format("20060102-150405")+"-"+s.ID)
	f, err := os.OpenFile(base+".log", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	h := &hosted{s: s, logPath: base + ".log", metaPath: base + ".json",
		meta: proto.TranscriptMeta{ID: s.ID, Root: s.spec().Root, Groups: s.spec().Groups, Created: s.Created}}
	h.saveMeta()

	argv := sh.Argv
	if len(argv) == 0 {
		argv = []string{"/bin/sh"}
	}
	env := make([]string, 0, len(sh.Env)+2)
	for _, kv := range sh.Env {
		if !strings.HasPrefix(kv, "TERMINAL_SHARE_ID=") && !strings.HasPrefix(kv, "TERMINAL_SHARE_LINK=") {
			env = append(env, kv)
		}
	}
	env = append(env, "TERMINAL_SHARE_ID="+s.ID, "TERMINAL_SHARE_LINK="+s.Link())
	// The shell runs in a real terminal even when the share was started
	// from a script (TERM unset or "dumb").
	term := ""
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, "TERM="); ok {
			term = v
		}
	}
	if term == "" || term == "dumb" {
		env = append(env, "TERM=xterm-256color")
	}
	for _, kv := range sh.Env {
		if v, ok := strings.CutPrefix(kv, "TERMINAL_SHARE_PROMPT="); ok {
			s.promptMarker = v
			if v != "" && (strings.HasSuffix(argv[0], "bash") || strings.HasSuffix(argv[0], "zsh")) {
				s.promptMarker = v + " · F1 help" // the startup files bind F1
			}
		}
	}
	argv, env = promptShell(argv, env, s.promptMarker)
	hub, err := termhub.Start(termhub.Options{
		Argv: argv, Dir: s.spec().Root, Env: env, Rows: rows, Cols: cols,
		Transcript: f, Preamble: []byte(banner),
	})
	if err != nil {
		f.Close()
		_ = os.Remove(h.logPath)
		_ = os.Remove(h.metaPath)
		return nil, err
	}
	h.hub = hub
	s.hub.Store(hub)
	d.mu.Lock()
	d.terms[s.ID] = h
	d.mu.Unlock()

	go func() {
		<-hub.Done()
		reason := "shell exited"
		if d.ctx.Err() != nil {
			reason = "server stopped"
		}
		d.RemoveSession(s, reason)
		d.mu.Lock()
		delete(d.terms, s.ID)
		d.lastActive = time.Now()
		d.mu.Unlock()
		fmt.Fprintf(f, "\r\n\x1b[2m[terminal-share] session ended %s (%s)\x1b[0m\r\n", time.Now().Format("2006-01-02 15:04:05"), reason)
		f.Close()
		h.mu.Lock()
		h.meta.Ended, h.meta.Reason = time.Now(), reason
		h.mu.Unlock()
		h.saveMeta()
		if d.opts.HistoryDays == 0 { // history_days = 0: no history once a session ends
			_ = os.Remove(h.logPath)
			_ = os.Remove(h.metaPath)
		}
	}()
	return h, nil
}

// controlOpenHosted creates a share with a hosted shell. The CLI gets the
// share's details first (it builds the banner from them), then sends
// "start" with the banner and whether it attaches.
func (d *Daemon) controlOpenHosted(c net.Conn, r *bufio.Reader, enc *json.Encoder, req proto.Request) {
	s, err := d.AddSession(*req.Share)
	if err != nil {
		_ = enc.Encode(proto.Response{Error: err.Error()})
		return
	}
	info := s.Info(d.Endpoints())
	info.Link = s.Link()
	info.Terminal = true
	if enc.Encode(proto.Response{OK: true, Session: &info}) != nil {
		d.RemoveSession(s, "cancelled")
		return
	}
	line, err := r.ReadBytes('\n')
	var start proto.Request
	if err == nil {
		err = json.Unmarshal(line, &start)
	}
	if err != nil || start.Op != "start" {
		d.RemoveSession(s, "cancelled")
		return
	}
	h, err := d.startHosted(s, *req.Shell, start.Banner, start.Rows, start.Cols)
	if err != nil {
		d.RemoveSession(s, "cancelled")
		_ = enc.Encode(proto.Response{Error: "starting the shell: " + err.Error()})
		return
	}
	if enc.Encode(proto.Response{OK: true, Session: &info}) != nil || !start.Attach {
		return
	}
	d.attachStream(c, r, h, start.Rows, start.Cols)
}

// controlAttach connects this connection to a running hosted terminal.
func (d *Daemon) controlAttach(c net.Conn, r *bufio.Reader, enc *json.Encoder, req proto.Request) {
	h, err := d.findTerm(req.Session)
	if err != nil {
		_ = enc.Encode(proto.Response{Error: err.Error()})
		return
	}
	info := d.termInfo(h)
	if enc.Encode(proto.Response{OK: true, Session: &info}) != nil {
		return
	}
	d.attachStream(c, r, h, req.Rows, req.Cols)
}

func (d *Daemon) findTerm(id string) (*hosted, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.terms) == 0 {
		return nil, errors.New("no shared terminals are running (start one with `terminal-share share`)")
	}
	var match []*hosted
	for tid, h := range d.terms {
		if id == "" || strings.HasPrefix(tid, id) {
			match = append(match, h)
		}
	}
	switch {
	case len(match) == 1:
		return match[0], nil
	case len(match) == 0:
		return nil, fmt.Errorf("no shared terminal %q (see `terminal-share ls`)", id)
	case id == "":
		// Prefer the only one nobody is attached to, like screen -r.
		var free []*hosted
		for _, h := range match {
			if h.hub.Attached() == 0 {
				free = append(free, h)
			}
		}
		if len(free) == 1 {
			return free[0], nil
		}
		return nil, errors.New("several shared terminals are running; name one (see `terminal-share ls`)")
	default:
		return nil, fmt.Errorf("%q matches several terminals; use more of the id", id)
	}
}

func (d *Daemon) termInfo(h *hosted) proto.SessionInfo {
	info := h.s.Info(nil)
	info.Terminal = true
	info.Attached = h.hub.Attached()
	info.ShareEnded = d.lookup(h.s.token) == nil
	return info
}

// attachStream relays a hosted terminal to and from this connection until the
// client detaches (closes the connection) or the shell exits.
func (d *Daemon) attachStream(w io.Writer, r *bufio.Reader, h *hosted, rows, cols uint16) {
	client, screen := h.hub.Attach(rows, cols)
	defer h.hub.Detach(client)
	if proto.WriteFrame(w, proto.FrameOutput, screen) != nil {
		return
	}
	inputDone := make(chan struct{})
	go func() {
		defer close(inputDone)
		for {
			typ, p, err := proto.ReadFrame(r)
			if err != nil {
				return
			}
			switch typ {
			case proto.FrameInput:
				if !d.answerKey(h.s, p) {
					h.hub.Input(p)
				}
			case proto.FrameResize:
				if rows, cols, ok := proto.ParseResize(p); ok {
					h.hub.Resize(rows, cols)
				}
			}
		}
	}()
	for {
		select {
		case b, ok := <-client.Output():
			if !ok {
				reason := "detached: this terminal could not keep up"
				select {
				case <-h.hub.Done():
					reason = "shell exited"
				case <-time.After(500 * time.Millisecond):
				}
				_ = proto.WriteFrame(w, proto.FrameEnd, []byte(reason))
				return
			}
			if proto.WriteFrame(w, proto.FrameOutput, b) != nil {
				return
			}
		case <-inputDone:
			return
		case <-d.ctx.Done():
			_ = proto.WriteFrame(w, proto.FrameEnd, []byte("server stopped"))
			return
		}
	}
}

// closeTerms hangs up every hosted shell (server shutdown).
func (d *Daemon) closeTerms() {
	d.mu.Lock()
	terms := make([]*hosted, 0, len(d.terms))
	for _, h := range d.terms {
		terms = append(terms, h)
	}
	d.mu.Unlock()
	var wg sync.WaitGroup
	for _, h := range terms {
		wg.Add(1)
		go func() {
			defer wg.Done()
			h.hub.Close()
		}()
	}
	wg.Wait()
	// Let the exit handlers finish their transcripts.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		d.mu.Lock()
		n := len(d.terms)
		d.mu.Unlock()
		if n == 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// pruneTranscripts deletes the transcripts of ended sessions by
// history_days: older than that many days, every one with 0, none with -1.
// Running sessions are never touched.
func (d *Daemon) pruneTranscripts() {
	d.mu.Lock()
	live := make([]string, 0, len(d.terms))
	for id := range d.terms {
		live = append(live, id)
	}
	d.mu.Unlock()
	pruneTranscripts(proto.TranscriptDir(), d.opts.HistoryDays, live, time.Now())
}

func pruneTranscripts(dir string, days int, live []string, now time.Time) {
	if days < 0 {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	cutoff := now.AddDate(0, 0, -days)
	for _, e := range entries {
		// <created>-<id>.log and .json
		name := e.Name()
		if slices.ContainsFunc(live, func(id string) bool {
			return strings.HasSuffix(name, "-"+id+".log") || strings.HasSuffix(name, "-"+id+".json")
		}) {
			continue
		}
		if fi, err := e.Info(); err == nil && (days == 0 || fi.ModTime().Before(cutoff)) {
			if err := os.Remove(filepath.Join(dir, name)); err != nil {
				log.Printf("history: %v", err)
			}
		}
	}
}

// sortedTerms lists hosted terminals, oldest first.
func (d *Daemon) sortedTerms() []*hosted {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]*hosted, 0, len(d.terms))
	for _, h := range d.terms {
		out = append(out, h)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].s.Created.Before(out[j].s.Created) })
	return out
}
