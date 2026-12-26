// Package config loads terminal-share's layered TOML configuration.
//
// The built-in defaults and the built-in groups (package groups) come
// first; then files are read in this order, later ones overriding earlier:
//
//	/etc/terminal-share/config.toml
//	/etc/terminal-share/conf.d/*.toml        (alphabetical)
//	~/.config/terminal-share/config.toml
//	~/.config/terminal-share/conf.d/*.toml   (alphabetical)
//
// With --config FILE, only the built-ins and FILE are read.
//
// Top-level settings and [limits]/[sandbox] keys are overridden one by one.
// A [groups.NAME] table defined again replaces the earlier definition as a
// whole, so a later file never silently widens a group it does not mention.
package config

import (
	_ "embed"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/catalinpan/terminal-share/groups"
	"github.com/catalinpan/terminal-share/internal/policy"
)

//go:embed default.toml
var DefaultTOML string

// SystemDir is the system-wide configuration directory.
var SystemDir = "/etc/terminal-share"

type Duration struct{ time.Duration }

func (d *Duration) UnmarshalText(b []byte) error {
	s := strings.TrimSpace(string(b))
	if s == "" || s == "0" {
		d.Duration = 0
		return nil
	}
	v, err := time.ParseDuration(s)
	if err != nil {
		return fmt.Errorf("invalid duration %q (use e.g. \"90s\", \"10m\", \"12h\")", s)
	}
	d.Duration = v
	return nil
}

func (d Duration) MarshalText() ([]byte, error) { return []byte(d.String()), nil }

type Limits struct {
	Timeout        Duration `toml:"timeout" json:"timeout"`
	MaxTimeout     Duration `toml:"max_timeout" json:"max_timeout"`
	MaxOutputBytes int      `toml:"max_output_bytes" json:"max_output_bytes"`
	MaxFileBytes   int      `toml:"max_file_bytes" json:"max_file_bytes"`
}

type Sandbox struct {
	// Mode is "auto" (Landlock on Linux, Seatbelt on macOS; refuse to share
	// where neither exists), "landlock", "seatbelt" or "off".
	Mode string `toml:"mode" json:"mode"`
	// Network is "open" (default) or "restricted": commands may then only
	// open TCP connections to the connect_ports of the granted groups.
	Network    string   `toml:"network" json:"network"`
	Path       string   `toml:"path" json:"path"`
	ReadPaths  []string `toml:"read_paths" json:"read_paths"`
	ReadFiles  []string `toml:"read_files" json:"read_files"`
	WriteFiles []string `toml:"write_files" json:"write_files"`
}

type Group struct {
	Description string   `toml:"description" json:"description,omitempty"`
	Include     []string `toml:"include" json:"include,omitempty"`
	Allow       []string `toml:"allow" json:"allow,omitempty"`
	// AskAllow: commands that may run after the user approves each one.
	AskAllow     []string          `toml:"ask_allow" json:"ask_allow,omitempty"`
	Deny         []string          `toml:"deny" json:"deny,omitempty"`
	Env          []string          `toml:"env" json:"env,omitempty"`
	SetEnv       map[string]string `toml:"set_env" json:"set_env,omitempty"`
	ReadPaths    []string          `toml:"read_paths" json:"read_paths,omitempty"`
	WritePaths   []string          `toml:"write_paths" json:"write_paths,omitempty"`
	UnixSockets  []string          `toml:"unix_sockets" json:"unix_sockets,omitempty"`
	ConnectPorts []int             `toml:"connect_ports" json:"connect_ports,omitempty"`
	// ReachesOutside marks groups whose commands act outside the shared
	// folder (e.g. docker talks to a root daemon). Shown as a warning.
	ReachesOutside bool `toml:"reaches_outside" json:"reaches_outside,omitempty"`
	// Ask: the commands this group allows (allow as well as ask_allow)
	// need the user's approval each time (its paths, sockets and ports are
	// granted all the same).
	Ask bool `toml:"ask" json:"ask,omitempty"`
}

type Config struct {
	Listen          []string         `toml:"listen"`
	DefaultTTL      Duration         `toml:"default_ttl"`
	IdleExit        Duration         `toml:"idle_exit"`
	DefaultGroups   []string         `toml:"default_groups"`
	Ask             bool             `toml:"ask"`
	AutoApprove     bool             `toml:"auto_approve"`
	ApprovalTimeout Duration         `toml:"approval_timeout"`
	Notify          bool             `toml:"notify"`
	EscapeKey       string           `toml:"escape_key"`
	TerminalControl string           `toml:"terminal_control"`
	PromptMarker    string           `toml:"prompt_marker"`
	HistoryDays     int              `toml:"history_days"`
	Logs            bool             `toml:"logs"`
	Limits          Limits           `toml:"limits"`
	Sandbox         Sandbox          `toml:"sandbox"`
	Groups          map[string]Group `toml:"groups"`

	// Sources lists the files that were read, in order.
	Sources []string `toml:"-"`
	// GroupSources names the source (an entry of Sources) that defined each
	// group last.
	GroupSources map[string]string `toml:"-"`
}

// FileEnv names a single configuration file to use instead of the usual
// ones (set by the --config flag, and inherited by the server it starts).
const FileEnv = "TERMINAL_SHARE_CONFIG"

// Env looks up an environment variable: os.LookupEnv, or the environment of
// the terminal a share was started from (EnvList).
type Env func(string) (string, bool)

// EnvList makes an Env from KEY=VALUE pairs.
func EnvList(kv []string) Env {
	m := make(map[string]string, len(kv))
	for _, e := range kv {
		if k, v, ok := strings.Cut(e, "="); ok {
			m[k] = v
		}
	}
	return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
}

func getenv(env Env, k string) string { v, _ := env(k); return v }

// Files returns the configuration files to read, in order. The first entry is
// the system config.toml; Load skips files that do not exist. When FileEnv is
// set, it is the only file.
func Files() []string { return FilesWith(os.Getenv(FileEnv), os.LookupEnv) }

// FilesWith is Files for a given --config file ("" for the usual ones) and
// environment.
func FilesWith(file string, env Env) []string {
	if file != "" {
		return []string{file}
	}
	var files []string
	files = append(files, filepath.Join(SystemDir, "config.toml"))
	files = append(files, globSorted(filepath.Join(SystemDir, "conf.d", "*.toml"))...)
	if dir := userDirWith(env); dir != "" {
		files = append(files, filepath.Join(dir, "config.toml"))
		files = append(files, globSorted(filepath.Join(dir, "conf.d", "*.toml"))...)
	}
	return files
}

// UserDir is ~/.config/terminal-share (honouring XDG_CONFIG_HOME), on macOS
// too, where command-line tools conventionally use ~/.config.
func UserDir() string { return userDirWith(os.LookupEnv) }

func userDirWith(env Env) string {
	if x := getenv(env, "XDG_CONFIG_HOME"); x != "" {
		return filepath.Join(x, "terminal-share")
	}
	home := getenv(env, "HOME")
	if home == "" {
		return ""
	}
	return filepath.Join(home, ".config", "terminal-share")
}

func globSorted(pattern string) []string {
	m, _ := filepath.Glob(pattern)
	sort.Strings(m)
	return m
}

// Load reads the built-in defaults and groups, then every configuration
// file that exists.
func Load() (*Config, error) { return LoadWith(os.Getenv(FileEnv), os.LookupEnv) }

// LoadWith is Load for a given --config file ("" for the usual ones) and
// environment (the server reloads a share's configuration with the
// environment of the terminal the share was started from).
func LoadWith(file string, env Env) (*Config, error) {
	cfg := newConfig()
	files := FilesWith(file, env)
	if file != "" {
		// --config: the built-ins, then this file and nothing else.
		if _, err := os.Stat(file); err != nil {
			return nil, fmt.Errorf("config file: %w", err)
		}
	}
	if err := cfg.mergeBuiltins(); err != nil {
		return nil, err
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if err := cfg.merge(f, string(b)); err != nil {
			return nil, err
		}
	}
	cfg.applyFallbacks()
	return cfg, nil
}

// BuiltinSource marks the built-in defaults and groups in Sources.
const BuiltinSource = "(built-in)"

func newConfig() *Config {
	return &Config{Groups: map[string]Group{}, GroupSources: map[string]string{}}
}

// mergeBuiltins reads the built-in defaults and the built-in groups. Files
// read after them override settings key by key and may redefine a group.
func (c *Config) mergeBuiltins() error {
	if err := c.merge(BuiltinSource+" defaults", DefaultTOML); err != nil {
		return err
	}
	for _, f := range groups.Files() {
		if err := c.merge(BuiltinSource+" groups/"+f.Name, f.TOML); err != nil {
			return err
		}
	}
	return nil
}

// LoadBuiltins is the configuration with no files: the built-in defaults
// and groups.
func LoadBuiltins() (*Config, error) {
	cfg := newConfig()
	if err := cfg.mergeBuiltins(); err != nil {
		return nil, err
	}
	cfg.applyFallbacks()
	return cfg, nil
}

// LoadString merges the given documents in order (used in tests).
func LoadString(docs ...string) (*Config, error) {
	cfg := newConfig()
	for i, d := range docs {
		if err := cfg.merge(fmt.Sprintf("doc%d", i), d); err != nil {
			return nil, err
		}
	}
	cfg.applyFallbacks()
	return cfg, nil
}

func (c *Config) merge(name, doc string) error {
	var f Config
	md, err := toml.Decode(doc, &f)
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	if und := md.Undecoded(); len(und) > 0 {
		keys := make([]string, len(und))
		for i, k := range und {
			keys[i] = k.String()
		}
		return fmt.Errorf("%s: unknown setting(s): %s", name, strings.Join(keys, ", "))
	}
	// Copy every key the document defines: top-level scalars and lists, and
	// the keys of [limits] and [sandbox] one by one.
	copyDefined(md, reflect.ValueOf(c).Elem(), reflect.ValueOf(&f).Elem(), nil)
	for g, def := range f.Groups {
		c.Groups[g] = def
		c.GroupSources[g] = name
	}
	c.Sources = append(c.Sources, name)
	return nil
}

func copyDefined(md toml.MetaData, dst, src reflect.Value, prefix []string) {
	t := src.Type()
	for i := 0; i < t.NumField(); i++ {
		key := t.Field(i).Tag.Get("toml")
		if key == "" || key == "-" || key == "groups" {
			continue
		}
		path := append(append([]string{}, prefix...), key)
		sf := src.Field(i)
		if sf.Kind() == reflect.Struct && sf.Type() != reflect.TypeOf(Duration{}) {
			copyDefined(md, dst.Field(i), sf, path)
			continue
		}
		if md.IsDefined(path...) {
			dst.Field(i).Set(sf)
		}
	}
}

func (c *Config) applyFallbacks() {
	if len(c.Listen) == 0 {
		c.Listen = []string{"127.0.0.1:7700"}
	}
	if c.Limits.Timeout.Duration == 0 {
		c.Limits.Timeout.Duration = 2 * time.Minute
	}
	if c.Limits.MaxTimeout.Duration == 0 {
		c.Limits.MaxTimeout.Duration = 30 * time.Minute
	}
	if c.Limits.MaxOutputBytes == 0 {
		c.Limits.MaxOutputBytes = 256 << 10
	}
	if c.Limits.MaxFileBytes == 0 {
		c.Limits.MaxFileBytes = 2 << 20
	}
	if c.ApprovalTimeout.Duration == 0 {
		c.ApprovalTimeout.Duration = 2 * time.Minute
	}
	if c.EscapeKey == "" {
		c.EscapeKey = "ctrl-a"
	}
	if c.TerminalControl == "" {
		c.TerminalControl = "groups"
	}
	if c.Sandbox.Mode == "" {
		c.Sandbox.Mode = "auto"
	}
	if c.Sandbox.Network == "" {
		c.Sandbox.Network = "open"
	}
	if c.Sandbox.Path == "" {
		c.Sandbox.Path = DefaultPath()
	}
}

// DefaultPath is the PATH commands get unless sandbox.path is set.
func DefaultPath() string {
	if runtime.GOOS == "darwin" {
		return "/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"
	}
	return "/usr/local/bin:/usr/bin:/bin:/usr/local/sbin:/usr/sbin:/sbin"
}

// Validate checks settings that would otherwise fail late.
func (c *Config) Validate() error {
	switch c.Sandbox.Mode {
	case "auto", "landlock", "seatbelt", "off":
	default:
		return fmt.Errorf("sandbox.mode must be \"auto\", \"landlock\", \"seatbelt\" or \"off\", got %q", c.Sandbox.Mode)
	}
	switch c.Sandbox.Network {
	case "open", "restricted":
	default:
		return fmt.Errorf("sandbox.network must be \"open\" or \"restricted\", got %q", c.Sandbox.Network)
	}
	if _, _, err := ParseEscapeKey(c.EscapeKey); err != nil {
		return err
	}
	switch c.TerminalControl {
	case "off", "ask", "groups":
	default:
		return fmt.Errorf("terminal_control must be \"off\", \"ask\" or \"groups\", got %q", c.TerminalControl)
	}
	if c.HistoryDays < -1 {
		return fmt.Errorf("history_days must be a number of days, 0 (delete when a session ends) or -1 (keep forever), got %d", c.HistoryDays)
	}
	for name, g := range c.Groups {
		if name == "" || strings.ContainsAny(name, ", \t") {
			return fmt.Errorf("invalid group name %q", name)
		}
		for _, inc := range g.Include {
			if _, ok := c.Groups[inc]; !ok {
				return fmt.Errorf("group %q includes unknown group %q", name, inc)
			}
		}
		for _, p := range g.ConnectPorts {
			if p < 1 || p > 65535 {
				return fmt.Errorf("group %q: connect_ports: %d is not a TCP port", name, p)
			}
		}
		for _, rules := range [][]string{g.Allow, g.AskAllow, g.Deny} {
			for _, r := range rules {
				if _, err := policy.ParseRule(r); err != nil {
					return fmt.Errorf("group %q: %w", name, err)
				}
			}
		}
	}
	return nil
}

// Resolved is the union of a set of groups, with includes expanded.
type Resolved struct {
	Names          []string          `json:"names"`
	Allow          []string          `json:"allow"`
	AskAllow       []string          `json:"ask_allow"` // allowed after approval (groups with ask = true)
	Deny           []string          `json:"deny"`
	Env            []string          `json:"env"`
	SetEnv         map[string]string `json:"set_env"`
	ReadPaths      []string          `json:"read_paths"`
	WritePaths     []string          `json:"write_paths"`
	UnixSockets    []string          `json:"unix_sockets"`
	ConnectPorts   []int             `json:"connect_ports"`
	ReachesOutside []string          `json:"reaches_outside"`
	// Groups holds the definition of every group involved, for display.
	Groups map[string]Group `json:"groups"`
}

// Resolve expands the named groups (and their includes) into one policy.
func (c *Config) Resolve(names []string) (*Resolved, error) {
	r := &Resolved{SetEnv: map[string]string{}, Groups: map[string]Group{}}
	seen := map[string]bool{}
	ports := map[int]bool{}
	var visit func(name string, stack []string) error
	visit = func(name string, stack []string) error {
		for _, s := range stack {
			if s == name {
				return fmt.Errorf("group include cycle: %s -> %s", strings.Join(stack, " -> "), name)
			}
		}
		g, ok := c.Groups[name]
		if !ok {
			return fmt.Errorf("unknown permission group %q (see `terminal-share groups`)", name)
		}
		if seen[name] {
			return nil
		}
		seen[name] = true
		for _, inc := range g.Include {
			if err := visit(inc, append(stack, name)); err != nil {
				return err
			}
		}
		r.Groups[name] = g
		if g.Ask {
			r.AskAllow = append(r.AskAllow, g.Allow...)
		} else {
			r.Allow = append(r.Allow, g.Allow...)
		}
		r.AskAllow = append(r.AskAllow, g.AskAllow...)
		r.Deny = append(r.Deny, g.Deny...)
		r.Env = append(r.Env, g.Env...)
		for k, v := range g.SetEnv {
			r.SetEnv[k] = v
		}
		r.ReadPaths = append(r.ReadPaths, g.ReadPaths...)
		r.WritePaths = append(r.WritePaths, g.WritePaths...)
		r.UnixSockets = append(r.UnixSockets, g.UnixSockets...)
		for _, p := range g.ConnectPorts {
			if !ports[p] {
				ports[p] = true
				r.ConnectPorts = append(r.ConnectPorts, p)
			}
		}
		if g.ReachesOutside {
			r.ReachesOutside = append(r.ReachesOutside, name)
		}
		return nil
	}
	for _, n := range names {
		n = strings.TrimSpace(n)
		if n == "" {
			continue
		}
		if err := visit(n, nil); err != nil {
			return nil, err
		}
		r.Names = append(r.Names, n)
	}
	if len(r.Names) == 0 {
		return nil, errors.New("no permission groups given")
	}
	sort.Ints(r.ConnectPorts)
	return r, nil
}

// ExpandPath expands a leading ~ and $VARS in a configured path. ok is false
// when the path refers to an unset variable (the path is then skipped rather
// than silently turning "$XDG_RUNTIME_DIR/x" into "/x").
func ExpandPath(p string) (string, bool) { return ExpandPathWith(p, os.LookupEnv) }

// ExpandPathWith is ExpandPath with the given environment.
func ExpandPathWith(p string, env Env) (string, bool) {
	ok := true
	p = os.Expand(p, func(v string) string {
		val := getenv(env, v)
		if val == "" {
			ok = false
		}
		return val
	})
	if p == "~" || strings.HasPrefix(p, "~/") {
		home := getenv(env, "HOME")
		if home == "" {
			return "", false
		}
		p = filepath.Join(home, p[1:])
	}
	if p == "" {
		ok = false
	}
	return p, ok
}

// ExpandPaths expands every path and drops the ones that refer to unset
// variables.
func ExpandPaths(ps []string) []string { return ExpandPathsWith(ps, os.LookupEnv) }

// ExpandPathsWith is ExpandPaths with the given environment.
func ExpandPathsWith(ps []string, env Env) []string {
	var out []string
	for _, p := range ps {
		if e, ok := ExpandPathWith(p, env); ok {
			out = append(out, e)
		}
	}
	return out
}

// ParseEscapeKey turns escape_key ("ctrl-a" ... "ctrl-z", or "none") into
// the byte the terminal sends for it.
func ParseEscapeKey(s string) (b byte, enabled bool, err error) {
	k := strings.ToLower(strings.TrimSpace(s))
	if k == "none" || k == "off" {
		return 0, false, nil
	}
	for _, p := range []string{"ctrl-", "ctrl+", "c-", "^"} {
		if rest, ok := strings.CutPrefix(k, p); ok && len(rest) == 1 && rest[0] >= 'a' && rest[0] <= 'z' {
			return rest[0] - 'a' + 1, true, nil
		}
	}
	return 0, false, fmt.Errorf("escape_key must be like \"ctrl-a\" or \"none\", got %q", s)
}
