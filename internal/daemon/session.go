package daemon

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/catalinpan/terminal-share/internal/policy"
	"github.com/catalinpan/terminal-share/internal/proto"
	"github.com/catalinpan/terminal-share/internal/sandbox"
	"github.com/catalinpan/terminal-share/internal/termhub"
)

// Session is one active share.
type Session struct {
	ID       string
	token    string
	Root     *os.Root
	Created  time.Time
	Expires  time.Time
	TmpDir   string // private HOME and TMPDIR for commands
	ctx      context.Context
	cancel   context.CancelCauseFunc
	Warnings []string
	commands atomic.Int64
	fileOps  atomic.Int64
	denied   atomic.Int64
	once     sync.Once

	mu       sync.Mutex
	approved map[string]bool // commands the user allowed for the rest of the share

	hub          atomic.Pointer[termhub.Hub] // the shared terminal, when the server hosts the shell
	promptMarker string                      // shown in that terminal's prompt
	menuClosed   atomic.Int64                // when a question menu last closed (unix ns)

	// The share's rules, replaced as a whole when the configuration is
	// reloaded (see reload.go); read them through spec(), policy(), askPolicy().
	rules     atomic.Pointer[rules]
	configSig string // the configuration files' state the rules were built from
}

type rules struct {
	Spec      proto.ShareSpec
	Policy    *policy.Policy
	AskPolicy *policy.Policy // commands of ask = true groups: allowed after approval
}

func compileRules(spec proto.ShareSpec) (*rules, error) {
	pol, err := policy.Compile(spec.Allow, spec.Deny)
	if err != nil {
		return nil, err
	}
	askPol, err := policy.Compile(spec.AskAllow, spec.Deny)
	if err != nil {
		return nil, err
	}
	return &rules{Spec: spec, Policy: pol, AskPolicy: askPol}, nil
}

func (s *Session) spec() *proto.ShareSpec    { return &s.rules.Load().Spec }
func (s *Session) policy() *policy.Policy    { return s.rules.Load().Policy }
func (s *Session) askPolicy() *policy.Policy { return s.rules.Load().AskPolicy }

// update changes the share's spec (tests; the reload swaps whole rules).
func (s *Session) update(f func(*proto.ShareSpec)) {
	spec := s.rules.Load().Spec
	f(&spec)
	r, err := compileRules(spec)
	if err != nil {
		panic(err)
	}
	s.rules.Store(r)
}

func argvKey(argv []string) string { return strings.Join(argv, "\x00") }

func (s *Session) isApproved(argv []string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.approved[argvKey(argv)]
}

func (s *Session) approve(argv []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.approved[argvKey(argv)] = true
}

func newToken() (id, token string, err error) {
	b := make([]byte, 20)
	if _, err = rand.Read(b); err != nil {
		return "", "", err
	}
	token = strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(b))
	idb := make([]byte, 3)
	if _, err = rand.Read(idb); err != nil {
		return "", "", err
	}
	return hex.EncodeToString(idb), token, nil
}

func tokenKey(token string) string {
	h := sha256.Sum256([]byte(token))
	return hex.EncodeToString(h[:])
}

// ParseLink accepts "terminal-share://TOKEN", the bare token, or either with
// surrounding whitespace, quotes or a trailing slash.
func ParseLink(s string) string {
	s = strings.Trim(strings.TrimSpace(s), "\"'`<>")
	s = strings.TrimPrefix(s, proto.LinkPrefix)
	s = strings.TrimSuffix(s, "/")
	return strings.ToLower(s)
}

func newSession(parent context.Context, spec proto.ShareSpec) (*Session, error) {
	if !filepath.IsAbs(spec.Root) {
		return nil, fmt.Errorf("root must be an absolute path")
	}
	fi, err := os.Stat(spec.Root)
	if err != nil {
		return nil, err
	}
	if !fi.IsDir() {
		return nil, fmt.Errorf("%s is not a directory", spec.Root)
	}
	if err := sandbox.Check(spec.SandboxMode); err != nil {
		return nil, err
	}
	if spec.Network == "" {
		spec.Network = "open"
	}
	r, err := compileRules(spec)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(spec.Root)
	if err != nil {
		return nil, err
	}
	id, token, err := newToken()
	if err != nil {
		root.Close()
		return nil, err
	}
	base := filepath.Join(proto.RuntimeDir(), "sessions")
	if err := os.MkdirAll(base, 0o700); err != nil {
		root.Close()
		return nil, err
	}
	tmp, err := os.MkdirTemp(base, id+"-")
	if err != nil {
		root.Close()
		return nil, err
	}
	for _, d := range []string{"home", "tmp"} {
		if err := os.Mkdir(filepath.Join(tmp, d), 0o700); err != nil {
			root.Close()
			return nil, err
		}
	}
	ctx, cancel := context.WithCancelCause(parent)
	if real, err := filepath.EvalSymlinks(tmp); err == nil {
		tmp = real // Seatbelt matches resolved paths
	}
	s := &Session{
		ID: id, token: token, Root: root,
		Created: time.Now(), TmpDir: tmp, ctx: ctx, cancel: cancel,
		approved: map[string]bool{}, Warnings: warnings(spec),
	}
	s.rules.Store(r)
	if spec.TTL > 0 {
		s.Expires = s.Created.Add(spec.TTL)
	}
	return s, nil
}

func (s *Session) Link() string { return proto.LinkPrefix + s.token }

func (s *Session) Expired() bool {
	return !s.Expires.IsZero() && time.Now().After(s.Expires)
}

// close stops running commands and removes the private temp directory.
func (s *Session) close(reason string) {
	s.once.Do(func() {
		s.cancel(errors.New(reason))
		s.Root.Close()
		_ = os.RemoveAll(s.TmpDir)
	})
}

func (s *Session) Info(endpoints []string) proto.SessionInfo {
	return proto.SessionInfo{
		ID: s.ID, Root: s.spec().Root, Groups: s.spec().Groups, ReadOnly: s.spec().ReadOnly,
		Ask: s.spec().Ask, AutoApprove: s.spec().AutoApprove, Sandbox: s.spec().SandboxMode, Network: s.spec().Network, Control: s.spec().Control,
		Created: s.Created, Expires: s.Expires,
		Commands: s.commands.Load(), FileOps: s.fileOps.Load(), Denied: s.denied.Load(),
		Endpoints: endpoints, Warnings: s.Warnings,
	}
}

// warnings lists what this share cannot enforce on this machine.
func warnings(spec proto.ShareSpec) []string {
	var w []string
	if spec.SandboxMode == "off" {
		w = append(w, "no sandbox: commands run with full user rights; only the permission groups limit them")
		if spec.Network == "restricted" {
			w = append(w, "network restriction needs the sandbox; the network is open")
		}
		return w
	}
	caps := sandbox.Detect()
	if spec.Network == "restricted" && !caps.Network {
		w = append(w, "this kernel cannot restrict network connections (needs Landlock ABI 4); the network is open")
	}
	if spec.SandboxMode == "landlock" && !caps.UnixSockets {
		w = append(w, "this kernel cannot restrict unix sockets (needs Landlock ABI 9), so commands can connect to any socket of this user (e.g. D-Bus)")
	}
	return w
}

// rel converts a path given by the client into a path relative to the root.
// Absolute paths are accepted when they are inside the shared folder.
func (s *Session) rel(p string) (string, error) {
	p = strings.TrimSpace(p)
	if p == "" || p == "." || p == "./" {
		return ".", nil
	}
	if filepath.IsAbs(p) {
		r, err := filepath.Rel(s.spec().Root, filepath.Clean(p))
		if err != nil || !filepath.IsLocal(r) && r != "." {
			return "", fmt.Errorf("%s is outside the shared folder %s", p, s.spec().Root)
		}
		return r, nil
	}
	c := filepath.Clean(p)
	if c != "." && !filepath.IsLocal(c) {
		return "", fmt.Errorf("%s is outside the shared folder", p)
	}
	return c, nil
}

// env builds the environment for a command.
func (s *Session) env() []string {
	m := map[string]string{
		"PATH":           s.spec().Path,
		"HOME":           filepath.Join(s.TmpDir, "home"),
		"TMPDIR":         filepath.Join(s.TmpDir, "tmp"),
		"TERM":           "dumb",
		"NO_COLOR":       "1",
		"PAGER":          "cat",
		"GIT_PAGER":      "cat",
		"TERMINAL_SHARE": "1",
	}
	for k, v := range s.spec().Env {
		m[k] = v
	}
	out := make([]string, 0, len(m))
	for k, v := range m {
		out = append(out, k+"="+v)
	}
	sort.Strings(out)
	return out
}

func (s *Session) sandboxSpec() sandbox.Spec {
	sp := sandbox.Spec{
		Mode:            s.spec().SandboxMode,
		RestrictNetwork: s.spec().Network == "restricted",
		ConnectPorts:    s.spec().ConnectPorts,
	}
	if sp.Mode == "seatbelt" {
		sp.DenyRead = sandbox.PrivateDirs()
	}
	sp.ReadPaths = append(sp.ReadPaths, s.spec().ReadPaths...)
	sp.WritePaths = append(sp.WritePaths, s.TmpDir)
	sp.WritePaths = append(sp.WritePaths, s.spec().WritePaths...)
	if s.spec().ReadOnly {
		sp.ReadPaths = append(sp.ReadPaths, s.spec().Root)
	} else {
		sp.WritePaths = append(sp.WritePaths, s.spec().Root)
	}
	sp.UnixSockets = s.spec().UnixSockets
	return sp
}

// lookPath finds a program the way a shell would, but in the share's PATH,
// and refuses PATH matches that live inside the shared folder: The Agent can
// write there, so a planted "ls" must not shadow the real one.
func (s *Session) lookPath(prog, cwdAbs string) (string, error) {
	if strings.Contains(prog, "/") {
		p := prog
		if !filepath.IsAbs(p) {
			p = filepath.Join(cwdAbs, p)
			real, err := filepath.EvalSymlinks(p)
			if err != nil {
				return "", fmt.Errorf("%s: %w", prog, err)
			}
			if !within(s.spec().Root, real) {
				return "", fmt.Errorf("%s is outside the shared folder", prog)
			}
		}
		if err := isExecutable(p); err != nil {
			return "", fmt.Errorf("%s: %w", prog, err)
		}
		return p, nil
	}
	for _, dir := range filepath.SplitList(s.spec().Path) {
		if dir == "" || !filepath.IsAbs(dir) {
			continue
		}
		p := filepath.Join(dir, prog)
		if isExecutable(p) != nil {
			continue
		}
		real, err := filepath.EvalSymlinks(p)
		if err == nil && within(s.spec().Root, real) {
			continue
		}
		return p, nil
	}
	return "", fmt.Errorf("%s: command not found in PATH (%s)", prog, s.spec().Path)
}

func isExecutable(p string) error {
	fi, err := os.Stat(p)
	if err != nil {
		return err
	}
	if fi.IsDir() || fi.Mode()&0o111 == 0 {
		return errors.New("not an executable file")
	}
	return nil
}

func within(root, p string) bool {
	r, err := filepath.Rel(root, p)
	return err == nil && (r == "." || filepath.IsLocal(r))
}
