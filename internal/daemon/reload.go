package daemon

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/catalinpan/terminal-share/internal/config"
	"github.com/catalinpan/terminal-share/internal/proto"
)

// Live configuration: every share remembers which configuration files it
// was built from (ShareSpec.Reload). When they change, its rules (allowed
// and denied commands, paths, sockets, ports, environment, limits) are
// rebuilt and swapped in while it runs. What was chosen on the command line
// (folder, read-only, --control, --network, --ask, --auto-approve,
// expiry) stays.

const configPoll = 2 * time.Second

// configSignature describes the state of the files: a change in any name,
// size or modification time (or a new conf.d file) changes it.
func configSignature(files []string) string {
	var b strings.Builder
	for _, f := range files {
		if fi, err := os.Stat(f); err == nil {
			fmt.Fprintf(&b, "%s|%d|%d\n", f, fi.Size(), fi.ModTime().UnixNano())
		} else {
			fmt.Fprintf(&b, "%s|-\n", f)
		}
	}
	return b.String()
}

func (d *Daemon) watchConfig() {
	t := time.NewTicker(configPoll)
	defer t.Stop()
	for {
		select {
		case <-d.ctx.Done():
			return
		case <-t.C:
		}
		d.mu.Lock()
		sessions := make([]*Session, 0, len(d.sessions))
		for _, s := range d.sessions {
			sessions = append(sessions, s)
		}
		d.mu.Unlock()
		for _, s := range sessions {
			d.checkConfig(s)
		}
	}
}

// checkConfig reloads the share's rules if its configuration files changed.
func (d *Daemon) checkConfig(s *Session) {
	r := s.spec().Reload
	if r == nil {
		return
	}
	env := config.EnvList(r.Env)
	sig := configSignature(config.FilesWith(r.ConfigFile, env))
	s.mu.Lock()
	changed := sig != s.configSig
	s.configSig = sig
	s.mu.Unlock()
	if !changed {
		return
	}
	old := s.spec()
	spec, err := rebuild(old, env)
	if err != nil {
		d.emit(s, proto.Event{Kind: "reload", Summary: "configuration not reloaded, previous rules kept: " + err.Error()})
		return
	}
	rules, err := compileRules(*spec)
	if err != nil {
		d.emit(s, proto.Event{Kind: "reload", Summary: "configuration not reloaded, previous rules kept: " + err.Error()})
		return
	}
	s.rules.Store(rules)
	d.emit(s, proto.Event{Kind: "reload", Summary: "configuration reloaded: " + ruleChanges(old, spec)})
}

// rebuild builds the share's spec again from the current configuration,
// keeping what does not come from it.
func rebuild(old *proto.ShareSpec, env config.Env) (*proto.ShareSpec, error) {
	r := old.Reload
	cfg, err := config.LoadWith(r.ConfigFile, env)
	if err != nil {
		return nil, err
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	res, err := cfg.Resolve(r.Groups)
	if err != nil {
		return nil, err
	}
	spec := proto.BuildSpecWith(cfg, res, old.Root, r.Options, env)
	spec.Reload = r
	// Chosen when the share started; a reload does not change them.
	spec.SandboxMode, spec.ReadOnly, spec.TTL = old.SandboxMode, old.ReadOnly, old.TTL
	spec.Ask, spec.Network, spec.Control = old.Ask, old.Network, old.Control
	spec.AutoApprove = old.AutoApprove
	return spec, nil
}

// ruleChanges summarises what a reload changed in the command rules.
func ruleChanges(old, cur *proto.ShareSpec) string {
	diff := func(label string, a, b []string) []string {
		var out []string
		for _, x := range b {
			if !slices.Contains(a, x) {
				out = append(out, "+"+label+" "+x)
			}
		}
		for _, x := range a {
			if !slices.Contains(b, x) {
				out = append(out, "-"+label+" "+x)
			}
		}
		return out
	}
	var ch []string
	ch = append(ch, diff("allow", old.Allow, cur.Allow)...)
	ch = append(ch, diff("ask", old.AskAllow, cur.AskAllow)...)
	ch = append(ch, diff("deny", old.Deny, cur.Deny)...)
	if len(ch) == 0 {
		return "no change to the command rules"
	}
	if len(ch) > 6 {
		return strings.Join(ch[:6], ", ") + fmt.Sprintf(" and %d more", len(ch)-6)
	}
	return strings.Join(ch, ", ")
}
