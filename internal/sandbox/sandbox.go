// Package sandbox runs commands confined to the shared folder.
//
//   - Linux: Landlock. The daemon cannot restrict itself, so each command is
//     started through the terminal-share binary again ("__sandbox-exec"),
//     which restricts its own process and then execs the real program.
//     Restrictions are inherited by everything the program starts.
//   - macOS: Seatbelt. Commands run under /usr/bin/sandbox-exec with a
//     generated profile.
//
// Where neither is available, a share needs an explicit --no-sandbox.
package sandbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"sync/atomic"
	"time"
)

const HelperArg = "__sandbox-exec"

// Spec describes what a sandboxed command may access.
type Spec struct {
	Mode            string   `json:"mode"`                  // landlock, seatbelt, off
	ReadPaths       []string `json:"read_paths,omitempty"`  // read + execute, files or dirs
	WritePaths      []string `json:"write_paths,omitempty"` // read + write + execute, files or dirs
	UnixSockets     []string `json:"unix_sockets,omitempty"`
	RestrictNetwork bool     `json:"restrict_network,omitempty"`
	ConnectPorts    []int    `json:"connect_ports,omitempty"`
	// Seatbelt only: everything is readable except these (the user's home and
	// temp directories), minus what ReadPaths/WritePaths open again.
	DenyRead []string `json:"deny_read,omitempty"`
}

// Caps says what the sandbox can enforce on this machine.
type Caps struct {
	Mode        string // landlock, seatbelt, or "" when there is none
	Network     bool   // can restrict outgoing TCP to chosen ports
	UnixSockets bool   // can restrict connecting to unix sockets
	Detail      string // e.g. "Landlock ABI 11"
}

// ResolveMode turns the configured mode into the one to use. "auto" picks
// this platform's sandbox. noSandbox (the --no-sandbox flag) forces "off".
func ResolveMode(configured string, noSandbox bool) (string, error) {
	if noSandbox || configured == "off" {
		return "off", nil
	}
	caps := Detect()
	if configured == "auto" {
		if caps.Mode == "" {
			return "", unavailable()
		}
		return caps.Mode, nil
	}
	if configured != caps.Mode {
		if caps.Mode == "" {
			return "", unavailable()
		}
		return "", fmt.Errorf("sandbox.mode %q is not available on this machine (it has %s)", configured, caps.Mode)
	}
	return configured, nil
}

func unavailable() error {
	switch runtime.GOOS {
	case "linux":
		return errors.New("the Landlock sandbox is not available in this kernel (needs Linux 5.13+ with Landlock enabled), " +
			"so commands cannot be confined to the shared folder. Share anyway with --no-sandbox, or set sandbox.mode = \"off\"")
	default:
		return errors.New("/usr/bin/sandbox-exec was not found, so commands cannot be confined to the shared folder. " +
			"Share anyway with --no-sandbox, or set sandbox.mode = \"off\"")
	}
}

// Check reports whether mode can be used here.
func Check(mode string) error {
	if mode == "off" {
		return nil
	}
	if Detect().Mode != mode {
		return unavailable()
	}
	return nil
}

// Request is one command to run.
type Request struct {
	Program  string // absolute path to the executable
	Argv     []string
	Dir      string
	Env      []string
	Stdin    string
	Timeout  time.Duration
	MaxBytes int
	Spec     Spec
	// Optional: also receive the output as it is produced (the shared
	// terminal shows it live).
	LiveStdout, LiveStderr io.Writer
}

type Result struct {
	ExitCode        int
	Stdout, Stderr  string
	StdoutTruncated int // bytes dropped
	StderrTruncated int
	TimedOut        bool
	Duration        time.Duration
}

func command(req Request) (*exec.Cmd, error) {
	var cmd *exec.Cmd
	switch req.Spec.Mode {
	case "off":
		cmd = exec.Command(req.Program)
		cmd.Args = req.Argv
	case "landlock":
		self, err := os.Executable()
		if err != nil {
			return nil, err
		}
		spec, _ := json.Marshal(req.Spec)
		cmd = exec.Command(self, append([]string{HelperArg, string(spec), req.Program}, req.Argv...)...)
	case "seatbelt":
		args := append([]string{"-p", SeatbeltProfile(req.Spec), req.Program}, req.Argv[1:]...)
		cmd = exec.Command(sandboxExec, args...)
	default:
		return nil, fmt.Errorf("unknown sandbox mode %q", req.Spec.Mode)
	}
	if err := Check(req.Spec.Mode); err != nil {
		return nil, err
	}
	return cmd, nil
}

const sandboxExec = "/usr/bin/sandbox-exec"

// Run starts the command in its sandbox and waits for it.
func Run(ctx context.Context, req Request) (*Result, error) {
	cmd, err := command(req)
	if err != nil {
		return nil, err
	}
	cmd.Dir = req.Dir
	cmd.Env = req.Env
	if req.Stdin != "" {
		cmd.Stdin = bytes.NewBufferString(req.Stdin)
	}
	stdout := &capWriter{max: req.MaxBytes}
	stderr := &capWriter{max: req.MaxBytes}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	if req.LiveStdout != nil {
		cmd.Stdout = io.MultiWriter(stdout, req.LiveStdout)
	}
	if req.LiveStderr != nil {
		cmd.Stderr = io.MultiWriter(stderr, req.LiveStderr)
	}
	setProcAttrs(cmd)
	cmd.WaitDelay = 2 * time.Second

	start := time.Now()
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, req.Timeout)
	defer cancel()
	done := make(chan struct{})
	var timedOut atomic.Bool
	go func() {
		select {
		case <-ctx.Done():
			timedOut.Store(errors.Is(ctx.Err(), context.DeadlineExceeded))
			killTree(cmd) // the whole process tree, not just the direct child
		case <-done:
		}
	}()
	err = cmd.Wait()
	close(done)
	res := &Result{
		Stdout: stdout.buf.String(), Stderr: stderr.buf.String(),
		StdoutTruncated: stdout.dropped, StderrTruncated: stderr.dropped,
		Duration: time.Since(start), TimedOut: timedOut.Load(),
	}
	var ee *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &ee):
		res.ExitCode = ee.ExitCode()
		if res.ExitCode < 0 {
			res.ExitCode = 137 // killed by a signal
		}
	case errors.Is(err, exec.ErrWaitDelay):
		// A background child kept stdout open; the command itself finished.
	default:
		return res, err
	}
	return res, nil
}

type capWriter struct {
	buf     bytes.Buffer
	max     int
	dropped int
}

func (w *capWriter) Write(p []byte) (int, error) {
	room := w.max - w.buf.Len()
	if room >= len(p) {
		w.buf.Write(p)
	} else {
		if room > 0 {
			w.buf.Write(p[:room])
		}
		w.dropped += len(p) - max(room, 0)
	}
	return len(p), nil
}

// MaybeRunHelper must be called first thing in main. If the process was
// started as the Landlock helper it never returns.
func MaybeRunHelper() {
	if len(os.Args) < 4 || os.Args[1] != HelperArg {
		return
	}
	var spec Spec
	if err := json.Unmarshal([]byte(os.Args[2]), &spec); err != nil {
		fail(126, "bad sandbox spec: %v", err)
	}
	prog, argv := os.Args[3], os.Args[4:]
	if err := restrict(spec); err != nil {
		fail(126, "cannot enable sandbox: %v", err)
	}
	execProgram(prog, argv)
}

func fail(code int, format string, a ...any) {
	fmt.Fprintf(os.Stderr, "terminal-share: "+format+"\n", a...)
	os.Exit(code)
}
