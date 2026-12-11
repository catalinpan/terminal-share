package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/terminal-share/terminal-share/internal/config"
	"github.com/terminal-share/terminal-share/internal/proto"
)

func TestConfigReload(t *testing.T) {
	h := newHarness(t, []string{"shell-base"}, false)
	cfgFile := filepath.Join(t.TempDir(), "my.toml")
	write := func(s string) { must(t, os.WriteFile(cfgFile, []byte(s), 0o644)) }
	write("[groups.mine]\nallow = [\"echo\"]\n")
	h.s.update(func(sp *proto.ShareSpec) {
		sp.Reload = &proto.ReloadInfo{ConfigFile: cfgFile, Groups: []string{"mine"},
			Options: proto.ShareOptions{SandboxMode: sp.SandboxMode, Network: "open"}, Env: os.Environ()}
	})
	h.s.configSig = configSignature(config.FilesWith(cfgFile, config.EnvList(os.Environ())))

	h.fails("run", map[string]any{"command": "touch made.txt"}, "not allowed")

	// The file changes: the next check swaps the rules in, no restart.
	write("[groups.mine]\nallow = [\"echo\", \"touch\"]\ndeny = [\"echo secret\"]\n")
	h.d.checkConfig(h.s)
	h.ok("run", map[string]any{"command": "touch made.txt"}, "exit code: 0")
	h.fails("run", map[string]any{"command": "echo secret"}, "denied by rule")
	if g := h.s.spec().Groups; len(g) != 1 || g[0] != "mine" {
		t.Errorf("groups after reload: %v", g)
	}

	// A broken file keeps the previous rules.
	write("[groups.mine\nallow = oops\n")
	h.d.checkConfig(h.s)
	h.ok("run", map[string]any{"command": "touch made.txt"}, "exit code: 0")
	var reloads []string
	h.d.mu.Lock()
	for _, ev := range h.d.backlog {
		if ev.Kind == "reload" {
			reloads = append(reloads, ev.Summary)
		}
	}
	h.d.mu.Unlock()
	if len(reloads) != 2 || !strings.Contains(reloads[0], "+allow touch") || !strings.Contains(reloads[1], "previous rules kept") {
		t.Errorf("reload events: %q", reloads)
	}

	// Nothing changed: no event.
	h.d.checkConfig(h.s)
	h.d.mu.Lock()
	n := 0
	for _, ev := range h.d.backlog {
		if ev.Kind == "reload" {
			n++
		}
	}
	h.d.mu.Unlock()
	if n != 2 {
		t.Errorf("an unchanged file must not reload (%d events)", n)
	}
}
