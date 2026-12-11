// Package daemon is terminal-share's background server. It owns the active
// shares, serves the MCP endpoint the Agent connects to, and answers the CLI on
// a private unix socket.
package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/sys/unix"

	"github.com/terminal-share/terminal-share/internal/config"
	"github.com/terminal-share/terminal-share/internal/proto"
	"github.com/terminal-share/terminal-share/internal/sandbox"
)

type Options struct {
	Listen   []string
	IdleExit time.Duration // 0 = never
	Version  string
	Config   []string // the configuration files read, reported by status
	// Transcripts of shared terminals older than this many days are
	// deleted at start (0 keeps them).
	HistoryDays int  // history_days; 0 deletes a session's transcript when it ends
	Logs        bool // write audit.log
}

type Daemon struct {
	opts    Options
	version string
	build   string // proto.BuildID() at start: the program this server runs
	ctx     context.Context
	stop    context.CancelFunc

	mu         sync.Mutex
	sessions   map[string]*Session // by token hash
	endpoints  map[string]*http.Server
	pending    []string
	clients    int // open control connections
	lastActive time.Time
	subs       map[chan proto.Event]string // subscriber -> session filter
	backlog    []proto.Event
	approvals  []*approval           // oldest first
	owners     map[string]*ownerConn // session id -> the CLI that opened it (--watch shares)
	terms      map[string]*hosted    // session id -> its hosted shell

	audit   *os.File
	handler http.Handler
}

func New(opts Options) *Daemon {
	d := &Daemon{
		opts: opts, version: opts.Version, build: proto.BuildID(),
		sessions:   map[string]*Session{},
		endpoints:  map[string]*http.Server{},
		subs:       map[chan proto.Event]string{},
		owners:     map[string]*ownerConn{},
		terms:      map[string]*hosted{},
		lastActive: time.Now(),
	}
	d.ctx, d.stop = context.WithCancel(context.Background())
	srv := d.newMCPServer()
	mcpHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv },
		// Replaced by hostGuard, which also accepts the names containers use
		// to reach the host (Docker Desktop delivers them on loopback).
		&mcp.StreamableHTTPOptions{DisableLocalhostProtection: true})
	mux := http.NewServeMux()
	mux.Handle("/mcp", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// A browser (a plain GET without an MCP session) gets an explanation
		// instead of a protocol error.
		if r.Method == http.MethodGet && r.Header.Get("Mcp-Session-Id") == "" &&
			!strings.Contains(r.Header.Get("Accept"), "text/event-stream") {
			d.infoPage(w, r)
			return
		}
		mcpHandler.ServeHTTP(w, r)
	}))
	mux.HandleFunc("/", d.infoPage)
	d.handler = hostGuard(http.NewCrossOriginProtection().Handler(mux))
	return d
}

// hostGuard blocks DNS rebinding: a request that arrives on a loopback
// address must name a local host, not some web page's domain.
func hostGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if la, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr); ok && isLoopback(la.String()) {
			host := r.Host
			if h, _, err := net.SplitHostPort(host); err == nil {
				host = h
			}
			switch strings.ToLower(strings.Trim(host, "[]")) {
			case "localhost", "127.0.0.1", "::1", "host.docker.internal", "host.containers.internal", "gateway.docker.internal":
			default:
				http.Error(w, fmt.Sprintf("Forbidden: invalid Host header %q", r.Host), http.StatusForbidden)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func isLoopback(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// Handler exposes the HTTP handler (used by tests).
func (d *Daemon) Handler() http.Handler { return d.handler }

// Run serves until Stop is called or the idle timeout passes.
func (d *Daemon) Run() error {
	dir := proto.RuntimeDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(dir, "daemon.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return errors.New("another terminal-share server is already running")
	}
	sock := proto.ControlSocket()
	_ = os.Remove(sock)
	ln, err := net.Listen("unix", sock)
	if err != nil {
		return err
	}
	_ = os.Chmod(sock, 0o600)
	defer os.Remove(sock)

	if d.opts.Logs {
		if err := os.MkdirAll(proto.StateDir(), 0o700); err == nil {
			d.audit, _ = os.OpenFile(filepath.Join(proto.StateDir(), "audit.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		}
	}
	_ = os.RemoveAll(filepath.Join(dir, "sessions")) // leftovers from a crash
	d.pruneTranscripts()

	d.bindAll()
	go d.housekeeping()
	go d.watchConfig()
	go func() {
		<-d.ctx.Done()
		ln.Close()
	}()
	log.Printf("terminal-share %s listening: control %s, MCP %v, pending %v", d.version, sock, d.Endpoints(), d.pending)
	for {
		c, err := ln.Accept()
		if err != nil {
			if d.ctx.Err() != nil {
				break
			}
			log.Printf("control accept: %v", err)
			continue
		}
		go d.serveControl(c.(*net.UnixConn))
	}
	d.shutdown()
	return nil
}

func (d *Daemon) Stop() { d.stop() }

func (d *Daemon) shutdown() {
	d.closeTerms()
	d.mu.Lock()
	sessions := make([]*Session, 0, len(d.sessions))
	for k, s := range d.sessions {
		sessions = append(sessions, s)
		delete(d.sessions, k)
	}
	servers := d.endpoints
	d.endpoints = map[string]*http.Server{}
	d.mu.Unlock()
	for _, s := range sessions {
		s.close("server stopped")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	for _, srv := range servers {
		_ = srv.Shutdown(ctx)
	}
	if d.audit != nil {
		d.audit.Close()
	}
	_ = os.RemoveAll(filepath.Join(proto.RuntimeDir(), "sessions"))
	d.pruneTranscripts()
}

// bindAll tries every listen entry that is not bound yet. Entries naming a
// network interface (docker0:7700) bind to its IPv4 addresses and are retried
// later if the interface does not exist yet.
func (d *Daemon) bindAll() {
	var pending []string
	for _, entry := range d.opts.Listen {
		addrs, err := resolveListen(entry)
		if err != nil {
			// docker0 only exists on Linux; elsewhere a missing interface
			// will not appear later, so do not keep reporting it.
			if runtime.GOOS == "linux" || !isInterfaceEntry(entry) {
				pending = append(pending, entry)
			}
			continue
		}
		for _, a := range addrs {
			d.mu.Lock()
			_, bound := d.endpoints[a]
			d.mu.Unlock()
			if bound {
				continue
			}
			ln, err := net.Listen("tcp", a)
			if err != nil {
				log.Printf("listen %s: %v", a, err)
				pending = append(pending, entry)
				continue
			}
			srv := &http.Server{Handler: d.handler, ReadHeaderTimeout: 10 * time.Second}
			d.mu.Lock()
			d.endpoints[a] = srv
			d.mu.Unlock()
			go func() {
				if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
					log.Printf("serve %s: %v", a, err)
				}
			}()
			log.Printf("MCP endpoint http://%s/mcp", a)
		}
	}
	d.mu.Lock()
	d.pending = pending
	d.mu.Unlock()
}

func isInterfaceEntry(entry string) bool {
	host, _, err := net.SplitHostPort(entry)
	return err == nil && host != "" && host != "localhost" && net.ParseIP(host) == nil
}

func resolveListen(entry string) ([]string, error) {
	host, port, err := net.SplitHostPort(entry)
	if err != nil {
		return nil, fmt.Errorf("listen %q: %w", entry, err)
	}
	if _, err := strconv.Atoi(port); err != nil {
		return nil, fmt.Errorf("listen %q: bad port", entry)
	}
	if !isInterfaceEntry(entry) {
		if host == "localhost" {
			host = "127.0.0.1"
		}
		return []string{net.JoinHostPort(host, port)}, nil
	}
	ifc, err := net.InterfaceByName(host)
	if err != nil {
		return nil, err
	}
	addrs, err := ifc.Addrs()
	if err != nil {
		return nil, err
	}
	var out []string
	for _, a := range addrs {
		if ipn, ok := a.(*net.IPNet); ok && ipn.IP.To4() != nil {
			out = append(out, net.JoinHostPort(ipn.IP.String(), port))
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("interface %s has no IPv4 address", host)
	}
	return out, nil
}

func (d *Daemon) Endpoints() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]string, 0, len(d.endpoints))
	for a := range d.endpoints {
		out = append(out, "http://"+a+"/mcp")
	}
	sort.Strings(out)
	return out
}

func (d *Daemon) housekeeping() {
	t := time.NewTicker(15 * time.Second)
	defer t.Stop()
	lastPrune := time.Now()
	for {
		select {
		case <-d.ctx.Done():
			return
		case <-t.C:
		}
		if time.Since(lastPrune) >= time.Hour {
			d.pruneTranscripts()
			lastPrune = time.Now()
		}
		d.mu.Lock()
		var expired []*Session
		for k, s := range d.sessions {
			if s.Expired() {
				expired = append(expired, s)
				delete(d.sessions, k)
			}
		}
		pending := len(d.pending) > 0
		idle := len(d.sessions) == 0 && len(d.terms) == 0 && d.clients == 0
		if !idle {
			d.lastActive = time.Now()
		}
		idleFor := time.Since(d.lastActive)
		d.mu.Unlock()
		for _, s := range expired {
			d.emit(s, proto.Event{Kind: "close", Summary: "share expired"})
			s.close("expired")
		}
		if pending {
			d.bindAll()
		}
		if d.opts.IdleExit > 0 && idle && idleFor > d.opts.IdleExit {
			log.Printf("no shares for %s, exiting", d.opts.IdleExit)
			d.stop()
			return
		}
	}
}

// AddSession registers a new share.
func (d *Daemon) AddSession(spec proto.ShareSpec) (*Session, error) {
	s, err := newSession(d.ctx, spec)
	if err != nil {
		return nil, err
	}
	if r := spec.Reload; r != nil {
		s.configSig = configSignature(config.FilesWith(r.ConfigFile, config.EnvList(r.Env)))
	}
	d.mu.Lock()
	d.sessions[tokenKey(s.token)] = s
	d.lastActive = time.Now()
	d.mu.Unlock()
	d.emit(s, proto.Event{Kind: "open", Summary: fmt.Sprintf("%s  groups=%v  sandbox=%s  network=%s  ask=%v",
		spec.Root, spec.Groups, spec.SandboxMode, spec.Network, spec.Ask)})
	return s, nil
}

// RemoveSession ends a share; its link stops working immediately.
func (d *Daemon) RemoveSession(s *Session, reason string) {
	d.mu.Lock()
	_, ok := d.sessions[tokenKey(s.token)]
	delete(d.sessions, tokenKey(s.token))
	delete(d.owners, s.ID)
	d.lastActive = time.Now()
	d.mu.Unlock()
	if ok {
		d.emit(s, proto.Event{Kind: "close", Summary: reason})
	}
	s.close(reason)
}

func (d *Daemon) lookup(token string) *Session {
	if token == "" {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	s := d.sessions[tokenKey(token)]
	if s == nil || s.Expired() {
		return nil
	}
	return s
}

// emit records an event: watchers, the audit log, and (for approval
// requests) the terminal that opened the share.
func (d *Daemon) emit(s *Session, ev proto.Event) proto.Event {
	ev.Time = time.Now()
	ev.Session = s.ID
	ev.Root = s.spec().Root
	d.mu.Lock()
	d.backlog = append(d.backlog, ev)
	if len(d.backlog) > 500 {
		d.backlog = d.backlog[len(d.backlog)-500:]
	}
	for ch, filter := range d.subs {
		if filter != "" && filter != ev.Session {
			continue
		}
		select {
		case ch <- ev:
		default: // slow watcher: drop rather than block the Agent
		}
	}
	owner := d.owners[s.ID]
	audit := d.audit
	d.mu.Unlock()
	s.showEvent(ev)
	if owner != nil && (ev.Kind == "ask" || ev.Kind == "approved" || ev.Kind == "rejected") {
		owner.send(proto.Response{OK: true, Event: &ev})
	}
	if audit != nil {
		if b, err := json.Marshal(ev); err == nil {
			_, _ = audit.Write(append(b, '\n'))
		}
	}
	return ev
}

// emitSimple is emit for the common tool events.
func (d *Daemon) emitSimple(s *Session, who, kind, summary string, exit *int, dur time.Duration) {
	d.emit(s, proto.Event{Kind: kind, Summary: summary, ExitCode: exit, Duration: dur.Seconds(), Who: who})
}

// ownerConn is the control connection of the CLI that opened a share.
type ownerConn struct {
	mu  sync.Mutex
	enc *json.Encoder
}

func (o *ownerConn) send(r proto.Response) {
	o.mu.Lock()
	defer o.mu.Unlock()
	_ = o.enc.Encode(r)
}

// --- control socket ---

func (d *Daemon) serveControl(c *net.UnixConn) {
	defer c.Close()
	if err := checkPeer(c); err != nil {
		log.Printf("control: %v", err)
		return
	}
	d.mu.Lock()
	d.clients++
	d.mu.Unlock()
	defer func() {
		d.mu.Lock()
		d.clients--
		d.lastActive = time.Now()
		d.mu.Unlock()
	}()

	r := bufio.NewReader(c)
	enc := json.NewEncoder(c)
	line, err := r.ReadBytes('\n')
	if err != nil {
		return
	}
	var req proto.Request
	if err := json.Unmarshal(line, &req); err != nil {
		_ = enc.Encode(proto.Response{Error: "bad request: " + err.Error()})
		return
	}
	if req.Proto != proto.Version {
		_ = enc.Encode(proto.Response{Error: fmt.Sprintf(
			"the running terminal-share server (%s) is a different version; stop it with `terminal-share server stop` and try again", d.version)})
		return
	}
	switch req.Op {
	case "status":
		_ = enc.Encode(d.status())
	case "stop":
		_ = enc.Encode(proto.Response{OK: true})
		d.stop()
	case "open":
		if req.Shell != nil {
			d.controlOpenHosted(c, r, enc, req)
		} else {
			d.controlOpen(r, enc, req)
		}
	case "attach":
		d.controlAttach(c, r, enc, req)
	case "watch":
		d.controlWatch(r, enc, req)
	case "decide":
		ev, err := d.decide(req.Approval, req.Session, req.Decision)
		if err != nil {
			_ = enc.Encode(proto.Response{Error: err.Error()})
			return
		}
		_ = enc.Encode(proto.Response{OK: true, Event: ev})
	case "pending":
		_ = enc.Encode(proto.Response{OK: true, Approvals: d.pendingApprovals(req.Session)})
	default:
		_ = enc.Encode(proto.Response{Error: "unknown op " + req.Op})
	}
}

func (d *Daemon) status() proto.Response {
	d.mu.Lock()
	var infos []proto.SessionInfo
	for _, s := range d.sessions {
		if d.terms[s.ID] == nil {
			infos = append(infos, s.Info(nil))
		}
	}
	pending := append([]string(nil), d.pending...)
	d.mu.Unlock()
	for _, h := range d.sortedTerms() {
		infos = append(infos, d.termInfo(h))
	}
	sort.Slice(infos, func(i, j int) bool { return infos[i].Created.Before(infos[j].Created) })
	caps := sandbox.Detect()
	return proto.Response{OK: true, Sessions: infos, Endpoints: d.Endpoints(), Pending: pending,
		Version: d.version, PID: os.Getpid(), Sandbox: caps.Detail, Config: d.opts.Config, Build: d.build}
}

// controlOpen creates a share that lives exactly as long as this connection.
func (d *Daemon) controlOpen(r *bufio.Reader, enc *json.Encoder, req proto.Request) {
	if req.Share == nil {
		_ = enc.Encode(proto.Response{Error: "open: missing share"})
		return
	}
	s, err := d.AddSession(*req.Share)
	if err != nil {
		_ = enc.Encode(proto.Response{Error: err.Error()})
		return
	}
	owner := &ownerConn{enc: enc}
	info := s.Info(d.Endpoints())
	info.Link = s.Link()
	owner.send(proto.Response{OK: true, Session: &info})
	d.mu.Lock()
	d.owners[s.ID] = owner
	d.mu.Unlock()

	gone := make(chan struct{})
	go func() {
		_, _ = io.Copy(io.Discard, r) // returns when the CLI exits or closes
		close(gone)
	}()
	var reason string
	expiry := (<-chan time.Time)(nil)
	if !s.Expires.IsZero() {
		t := time.NewTimer(time.Until(s.Expires))
		defer t.Stop()
		expiry = t.C
	}
	select {
	case <-gone:
		reason = "share closed"
	case <-expiry:
		reason = "expired"
	case <-s.ctx.Done():
		reason = context.Cause(s.ctx).Error()
	case <-d.ctx.Done():
		reason = "server stopped"
	}
	d.RemoveSession(s, reason)
	final := s.Info(nil)
	owner.send(proto.Response{OK: true, Ended: reason, Session: &final})
}

func (d *Daemon) controlWatch(r *bufio.Reader, enc *json.Encoder, req proto.Request) {
	ch := make(chan proto.Event, 256)
	d.mu.Lock()
	var backlog []proto.Event
	for _, ev := range d.backlog {
		if req.Session == "" || ev.Session == req.Session {
			backlog = append(backlog, ev)
		}
	}
	if req.Backlog >= 0 && len(backlog) > req.Backlog {
		backlog = backlog[len(backlog)-req.Backlog:]
	}
	d.subs[ch] = req.Session
	d.mu.Unlock()
	defer func() {
		d.mu.Lock()
		delete(d.subs, ch)
		d.mu.Unlock()
	}()
	sent := map[string]bool{}
	for i := range backlog {
		if backlog[i].Kind == "ask" {
			sent[backlog[i].Approval] = true
		}
		if enc.Encode(proto.Response{OK: true, Event: &backlog[i]}) != nil {
			return
		}
	}
	// Requests still waiting for an answer are replayed (if they fell out of
	// the backlog) so a newly opened `log` window can answer them.
	for _, ev := range d.pendingApprovals(req.Session) {
		if sent[ev.Approval] {
			continue
		}
		if enc.Encode(proto.Response{OK: true, Event: &ev}) != nil {
			return
		}
	}
	gone := make(chan struct{})
	go func() {
		_, _ = io.Copy(io.Discard, r)
		close(gone)
	}()
	for {
		select {
		case ev := <-ch:
			if enc.Encode(proto.Response{OK: true, Event: &ev}) != nil {
				return
			}
		case <-gone:
			return
		case <-d.ctx.Done():
			return
		}
	}
}

// checkPeer makes sure the other end of the control socket is our own user.
// The socket's 0600 mode already ensures this; this is a second check.
func checkPeer(c *net.UnixConn) error {
	raw, err := c.SyscallConn()
	if err != nil {
		return err
	}
	var uid int
	var uerr error
	if err := raw.Control(func(fd uintptr) { uid, uerr = peerUID(int(fd)) }); err != nil {
		return err
	}
	if uerr != nil {
		return uerr
	}
	if uid != os.Getuid() {
		return fmt.Errorf("refused control connection from uid %d", uid)
	}
	return nil
}

// infoPage explains the endpoint to a browser. It shows no share links.
func (d *Daemon) infoPage(w http.ResponseWriter, r *http.Request) {
	scheme := "http"
	url := scheme + "://" + r.Host + "/mcp"
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	page := `<!DOCTYPE html>
<html><head><meta charset="utf-8"><title>terminal-share</title>
<style>body{font:15px/1.5 ui-monospace,Menlo,Consolas,monospace;max-width:760px;margin:40px auto;padding:0 16px;color:#222}
code,pre{background:#f2f2f2;padding:2px 5px;border-radius:4px}pre{padding:10px;overflow-x:auto}h1{font-size:20px}h2{font-size:16px;margin-top:28px}</style></head><body>
<h1>terminal-share ` + html.EscapeString(d.version) + `</h1>
<p>MCP endpoint (streamable HTTP): <code>` + html.EscapeString(url) + `</code><br>
For MCP clients; browsers are not supported. Access requires a share link (<code>terminal-share://…</code>) issued by <code>terminal-share share</code> on this host.</p>
<h2>Agents</h2>
<pre>1. Add the endpoint as an MCP server in the agent, once
   (name: terminal-share, transport: streamable HTTP):
     ` + html.EscapeString(url) + `
2. Send the share link to the agent. Tools take it as "share"; share_info first.</pre>
<h2>People</h2>
<pre>terminal-share connect terminal-share://… --url ` + html.EscapeString(url) + `

  &lt;command&gt;       typed into the shared terminal (approval may be required)
  :run &lt;command&gt;  run in the shared folder, sandboxed
  :read [N]       last N lines of the shared terminal
  :quit           leave</pre>
</body></html>
`
	_, _ = io.WriteString(w, page)
}
