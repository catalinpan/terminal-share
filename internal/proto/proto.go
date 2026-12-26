// Package proto defines the messages between the terminal-share CLI and its
// background server over the local control socket (newline-delimited JSON),
// and where that socket and the logs live.
package proto

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"time"

	"github.com/catalinpan/terminal-share/internal/config"
)

// Version is bumped when the control protocol changes incompatibly.
const Version = 3

// LinkPrefix starts every share link.
const LinkPrefix = "terminal-share://"

type Request struct {
	Proto int    `json:"proto"`
	Op    string `json:"op"` // open, start, attach, watch, status, stop, decide, pending
	// open
	Share *ShareSpec `json:"share,omitempty"`
	// open: run this shell in the share, hosted by the server (like screen);
	// without it the share lasts as long as the connection (--watch).
	Shell *ShellSpec `json:"shell,omitempty"`
	// start (after open with a shell): the banner to show first, and whether
	// this connection attaches. attach: Session names the terminal.
	Banner string `json:"banner,omitempty"`
	Attach bool   `json:"attach,omitempty"`
	Rows   uint16 `json:"rows,omitempty"`
	Cols   uint16 `json:"cols,omitempty"`
	// watch: only this session id; past events to replay; whether this
	// watcher will answer approval requests
	Session     string `json:"session,omitempty"`
	Backlog     int    `json:"backlog,omitempty"`
	Interactive bool   `json:"interactive,omitempty"`
	// decide: the approval id (empty: the oldest pending one, in Session if
	// set) and the answer: "once", "always" or "deny"
	Approval string `json:"approval,omitempty"`
	Decision string `json:"decision,omitempty"`
}

// ShellSpec is the shell the server runs for a share, in the user's
// environment.
type ShellSpec struct {
	Argv []string `json:"argv"`
	Env  []string `json:"env"`
}

// ShareSpec is everything the server needs to run a share. The CLI builds it
// from the configuration and the environment of the terminal it runs in.
type ShareSpec struct {
	Root            string                  `json:"root"`
	Groups          []string                `json:"groups"`
	GroupInfo       map[string]config.Group `json:"group_info"`
	Allow           []string                `json:"allow"`
	AskAllow        []string                `json:"ask_allow,omitempty"` // allowed once the user approves
	Deny            []string                `json:"deny"`
	ReachesOutside  []string                `json:"reaches_outside,omitempty"`
	Env             map[string]string       `json:"env"`
	ReadOnly        bool                    `json:"read_only"`
	TTL             time.Duration           `json:"ttl"`
	Ask             bool                    `json:"ask"`
	AutoApprove     bool                    `json:"auto_approve,omitempty"`
	ApprovalTimeout time.Duration           `json:"approval_timeout"`
	Limits          config.Limits           `json:"limits"`
	SandboxMode     string                  `json:"sandbox_mode"` // landlock, seatbelt, off (resolved, never auto)
	Network         string                  `json:"network"`      // open, restricted
	ConnectPorts    []int                   `json:"connect_ports,omitempty"`
	Path            string                  `json:"path"`
	ReadPaths       []string                `json:"read_paths"`
	WritePaths      []string                `json:"write_paths"`
	UnixSockets     []string                `json:"unix_sockets"`
	Notify          bool                    `json:"notify"`  // desktop notification for approval requests
	Control         string                  `json:"control"` // off, ask, groups (terminal_run)
	// Reload lets the server rebuild the rules when the configuration files
	// change (nil: rules fixed for the life of the share).
	Reload *ReloadInfo `json:"reload,omitempty"`
}

// ReloadInfo is what a share was built from, so the server can build it
// again from changed configuration files.
type ReloadInfo struct {
	ConfigFile string       `json:"config_file,omitempty"` // --config FILE; "" = the usual files
	Groups     []string     `json:"groups"`                // as requested (-g or default_groups)
	Options    ShareOptions `json:"options"`
	Env        []string     `json:"env"` // of the terminal the share was started from
}

type SessionInfo struct {
	ID       string   `json:"id"`
	Link     string   `json:"link,omitempty"` // only sent to the CLI that opened it
	Root     string   `json:"root"`
	Groups   []string `json:"groups"`
	ReadOnly bool     `json:"read_only"`
	Ask      bool     `json:"ask"`
	// AutoApprove: every approval question is answered yes.
	AutoApprove bool      `json:"auto_approve,omitempty"`
	Sandbox     string    `json:"sandbox"`
	Network     string    `json:"network"`
	Control     string    `json:"control,omitempty"`
	Created     time.Time `json:"created"`
	Expires     time.Time `json:"expires"`
	Commands    int64     `json:"commands"`
	FileOps     int64     `json:"file_ops"`
	Denied      int64     `json:"denied"`
	Endpoints   []string  `json:"endpoints,omitempty"`
	Warnings    []string  `json:"warnings,omitempty"`
	// Shares with a hosted shell (the default): how many terminals are
	// attached, and whether the share has ended while the shell runs on.
	Terminal   bool `json:"terminal,omitempty"`
	Attached   int  `json:"attached,omitempty"`
	ShareEnded bool `json:"share_ended,omitempty"`
}

type Response struct {
	OK        bool          `json:"ok"`
	Error     string        `json:"error,omitempty"`
	Session   *SessionInfo  `json:"session,omitempty"`
	Sessions  []SessionInfo `json:"sessions,omitempty"`
	Endpoints []string      `json:"endpoints,omitempty"`
	Pending   []string      `json:"pending,omitempty"` // listen entries not bound yet
	Version   string        `json:"version,omitempty"`
	PID       int           `json:"pid,omitempty"`
	Sandbox   string        `json:"sandbox,omitempty"` // what this machine supports
	Config    []string      `json:"config,omitempty"`  // status: the files the server read
	Build     string        `json:"build,omitempty"`   // status: fingerprint of the server's program
	Event     *Event        `json:"event,omitempty"`
	Approvals []Event       `json:"approvals,omitempty"` // pending: open requests
	Ended     string        `json:"ended,omitempty"`     // open: why the share ended
}

type Event struct {
	Time    time.Time `json:"time"`
	Session string    `json:"session"`
	// run, read, write, edit, list, search, info, denied, error, open, close,
	// ask (approval requested), approved, rejected
	Kind     string  `json:"kind"`
	Summary  string  `json:"summary"`
	ExitCode *int    `json:"exit_code,omitempty"`
	Duration float64 `json:"duration_s,omitempty"`
	Approval string  `json:"approval,omitempty"` // ask/approved/rejected: the request id
	Who      string  `json:"who,omitempty"`      // 🤖 an agent, 👤 a person (terminal-share connect)
	Root     string  `json:"root,omitempty"`
}

// RuntimeDir holds the control socket and per-share temporary directories:
// $XDG_RUNTIME_DIR/terminal-share, ~/Library/Caches/terminal-share on macOS
// (the same for a terminal and for launchd, unlike $TMPDIR), or a per-user
// directory under /tmp.
func RuntimeDir() string {
	if x := os.Getenv("XDG_RUNTIME_DIR"); x != "" {
		return filepath.Join(x, "terminal-share")
	}
	if runtime.GOOS == "darwin" {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, "Library", "Caches", "terminal-share")
		}
	}
	return filepath.Join(os.TempDir(), fmt.Sprintf("terminal-share-%d", os.Getuid()))
}

func ControlSocket() string { return filepath.Join(RuntimeDir(), "control.sock") }

// StateDir holds the audit and server logs: $XDG_STATE_HOME/terminal-share
// or ~/.local/state/terminal-share.
func StateDir() string {
	if x := os.Getenv("XDG_STATE_HOME"); x != "" {
		return filepath.Join(x, "terminal-share")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "state", "terminal-share")
}

// ShareOptions are the per-share choices made on the command line.
type ShareOptions struct {
	ReadOnly    bool
	TTL         time.Duration
	Ask         bool
	AutoApprove bool
	Network     string // open, restricted
	SandboxMode string // landlock, seatbelt, off (already resolved)
	Control     string // off, ask, groups: typing into the shared terminal by the remote side
}

// BuildSpec turns the configuration and the requested groups into a share,
// taking environment variables from the current process (the terminal the
// share is started from).
func BuildSpec(cfg *config.Config, res *config.Resolved, root string, o ShareOptions) *ShareSpec {
	return BuildSpecWith(cfg, res, root, o, os.LookupEnv)
}

// BuildSpecWith is BuildSpec with the given environment (a reload in the
// server uses the environment the share was started with).
func BuildSpecWith(cfg *config.Config, res *config.Resolved, root string, o ShareOptions, lookup config.Env) *ShareSpec {
	env := map[string]string{}
	for _, k := range []string{"LANG", "LC_ALL", "LC_CTYPE", "TZ", "USER", "LOGNAME"} {
		if v, ok := lookup(k); ok {
			env[k] = v
		}
	}
	for k, v := range res.SetEnv {
		if e, ok := config.ExpandPathWith(v, lookup); ok {
			env[k] = e
		}
	}
	for _, k := range res.Env {
		if v, ok := lookup(k); ok {
			env[k] = v
		}
	}
	read := config.ExpandPathsWith(append(append(append([]string{}, cfg.Sandbox.ReadPaths...), cfg.Sandbox.ReadFiles...), res.ReadPaths...), lookup)
	write := config.ExpandPathsWith(append(append([]string{}, cfg.Sandbox.WriteFiles...), res.WritePaths...), lookup)
	path := cfg.Sandbox.Path
	if path == "" {
		path = config.DefaultPath()
	}
	return &ShareSpec{
		Root: root, Groups: res.Names, GroupInfo: res.Groups,
		Allow: res.Allow, AskAllow: res.AskAllow, Deny: res.Deny, ReachesOutside: res.ReachesOutside,
		Env: env, ReadOnly: o.ReadOnly, TTL: o.TTL, Ask: o.Ask, AutoApprove: o.AutoApprove, Notify: cfg.Notify,
		ApprovalTimeout: cfg.ApprovalTimeout.Duration, Limits: cfg.Limits,
		SandboxMode: o.SandboxMode, Network: o.Network, Control: o.Control, ConnectPorts: res.ConnectPorts,
		Path: path, ReadPaths: read, WritePaths: write,
		UnixSockets: config.ExpandPathsWith(res.UnixSockets, lookup),
	}
}

// TranscriptDir holds one transcript per hosted session: ID.log (everything
// the terminal showed) and ID.json (TranscriptMeta).
func TranscriptDir() string { return filepath.Join(StateDir(), "sessions") }

type TranscriptMeta struct {
	ID      string    `json:"id"`
	Root    string    `json:"root"`
	Groups  []string  `json:"groups"`
	Created time.Time `json:"created"`
	Ended   time.Time `json:"ended,omitzero"`
	Reason  string    `json:"reason,omitempty"`
}

// ConnectClientName is the MCP client name of terminal-share connect; its
// requests are shown as a person's (👤) rather than an agent's (🤖).
const ConnectClientName = "terminal-share-connect"

// BuildID fingerprints the running program (a hash of its file), so a CLI can
// tell that the background server still runs an older build: the version
// string is the same for every build of an uncommitted tree.
func BuildID() string {
	buildOnce.Do(func() {
		exe, err := os.Executable()
		if err != nil {
			return
		}
		f, err := os.Open(exe)
		if err != nil {
			return
		}
		defer f.Close()
		h := sha256.New()
		if _, err := io.Copy(h, f); err == nil {
			buildID = hex.EncodeToString(h.Sum(nil))[:12]
		}
	})
	return buildID
}

var (
	buildOnce sync.Once
	buildID   string
)
