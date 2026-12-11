package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/terminal-share/terminal-share/internal/proto"
)

type conn struct {
	c   *net.UnixConn
	r   *bufio.Reader
	enc *json.Encoder
}

func dial() (*conn, error) {
	c, err := net.Dial("unix", proto.ControlSocket())
	if err != nil {
		return nil, err
	}
	uc := c.(*net.UnixConn)
	return &conn{c: uc, r: bufio.NewReader(uc), enc: json.NewEncoder(uc)}, nil
}

func (c *conn) send(req proto.Request) error {
	req.Proto = proto.Version
	return c.enc.Encode(req)
}

func (c *conn) recv() (*proto.Response, error) {
	line, err := c.r.ReadBytes('\n')
	if err != nil {
		return nil, err
	}
	var resp proto.Response
	if err := json.Unmarshal(line, &resp); err != nil {
		return nil, err
	}
	if !resp.OK && resp.Error != "" {
		return &resp, errors.New(resp.Error)
	}
	return &resp, nil
}

func (c *conn) Close() error { return c.c.Close() }

// request sends one request and reads one response.
func request(req proto.Request) (*proto.Response, error) {
	c, err := dial()
	if err != nil {
		return nil, err
	}
	defer c.Close()
	if err := c.send(req); err != nil {
		return nil, err
	}
	return c.recv()
}

// ensureServer connects to the background server, starting it if needed.
func ensureServer() (*conn, error) {
	if c, err := dial(); err == nil {
		return c, nil
	}
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	// The server's output comes back here while it starts, so a failed
	// start can be explained; afterwards nobody reads it (the server then
	// writes its log file, if `logs` is on).
	pr, pw, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer pr.Close()
	cmd := exec.Command(self, "server")
	cmd.Stdout, cmd.Stderr = pw, pw
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	err = cmd.Start()
	pw.Close()
	if err != nil {
		return nil, fmt.Errorf("starting the server: %w", err)
	}
	var out lockedBuffer
	copied := make(chan struct{})
	go func() { _, _ = io.Copy(&out, pr); close(copied) }()
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if c, err := dial(); err == nil {
			return c, nil
		}
		select {
		case err := <-exited:
			// Lost a start race with another terminal: that server will do.
			if c, derr := dial(); derr == nil {
				return c, nil
			}
			select {
			case <-copied:
			case <-time.After(time.Second):
			}
			return nil, fmt.Errorf("the server exited (%v)%s", err, out.indented())
		case <-time.After(50 * time.Millisecond):
		}
	}
	return nil, fmt.Errorf("the server did not start within 5s%s", out.indented())
}

// lockedBuffer collects the server's output while it starts.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.b.Len() < 64<<10 {
		l.b.Write(p)
	}
	return len(p), nil
}

// indented is the output as ":\n    line\n    line", or "" if there was none.
func (l *lockedBuffer) indented() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	s := strings.TrimSpace(l.b.String())
	if s == "" {
		return ""
	}
	return ":\n    " + strings.ReplaceAll(s, "\n", "\n    ")
}

// parseFlags parses flags anywhere among the arguments ("connect LINK --url
// URL" as well as "connect --url URL LINK"; the flag package alone stops at
// the first non-flag). The other arguments end up in fs.Args(); after "--"
// everything is an argument.
func parseFlags(fs *flag.FlagSet, args []string) {
	var pos []string
	for {
		_ = fs.Parse(args)
		rest := fs.Args()
		if len(rest) == 0 {
			break
		}
		if used := len(args) - len(rest); used > 0 && args[used-1] == "--" {
			pos = append(pos, rest...)
			break
		}
		pos = append(pos, rest[0])
		args = rest[1:]
	}
	_ = fs.Parse(append([]string{"--"}, pos...))
}
