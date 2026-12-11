package config

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestDefaultsParse(t *testing.T) {
	cfg, err := LoadString(DefaultTOML)
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, g := range []string{"base", "shell-base", "files", "git", "docker", "dev"} {
		if _, ok := cfg.Groups[g]; !ok {
			t.Errorf("default group %q missing", g)
		}
	}
	if cfg.Sandbox.Mode != "auto" || cfg.Sandbox.Network != "open" || cfg.DefaultTTL.Duration != 12*time.Hour {
		t.Errorf("unexpected defaults: %+v", cfg.Sandbox)
	}
	if cfg.Ask || !cfg.Notify || cfg.ApprovalTimeout.Duration != 2*time.Minute {
		t.Errorf("unexpected approval defaults: ask=%v notify=%v timeout=%v", cfg.Ask, cfg.Notify, cfg.ApprovalTimeout)
	}
	if !reflect.DeepEqual(cfg.Groups["shell-base"].ConnectPorts, []int{80, 443}) {
		t.Errorf("shell-base connect_ports = %v", cfg.Groups["shell-base"].ConnectPorts)
	}
}

func TestLayering(t *testing.T) {
	cfg, err := LoadString(DefaultTOML, `
default_ttl = "1h"
ask = true
[sandbox]
network = "restricted"
[limits]
timeout = "5s"
[groups.shell-base]
description = "smaller"
allow = ["ls"]
[groups.extra]
allow = ["echo"]
`)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DefaultTTL.Duration != time.Hour || !cfg.Ask || !cfg.Notify {
		t.Error("top-level settings not merged key by key")
	}
	if cfg.Sandbox.Network != "restricted" || cfg.Sandbox.Mode != "auto" || len(cfg.Sandbox.ReadPaths) == 0 {
		t.Errorf("[sandbox] not merged key by key: %+v", cfg.Sandbox)
	}
	if cfg.Limits.Timeout.Duration != 5*time.Second || cfg.Limits.MaxTimeout.Duration != 30*time.Minute {
		t.Errorf("limits merged wrongly: %+v", cfg.Limits)
	}
	if !reflect.DeepEqual(cfg.Groups["shell-base"].Allow, []string{"ls"}) || len(cfg.Groups["shell-base"].Deny) != 0 {
		t.Error("a redefined group must replace the earlier one entirely")
	}
	if _, ok := cfg.Groups["git"]; !ok {
		t.Error("groups not mentioned in a later file must be kept")
	}
	if !reflect.DeepEqual(cfg.Listen, []string{"127.0.0.1:7700", "docker0:7700"}) {
		t.Errorf("listen = %v", cfg.Listen)
	}
}

func builtinSources(t *testing.T) []string {
	t.Helper()
	cfg, err := LoadBuiltins()
	if err != nil {
		t.Fatal(err)
	}
	return cfg.Sources
}

func TestBuiltinsAlone(t *testing.T) {
	cfg, err := LoadBuiltins()
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, g := range []string{"base", "shell-base", "debug", "admin", "containers", "kubernetes", "terraform", "toolchains", "lint"} {
		if _, ok := cfg.Groups[g]; !ok {
			t.Errorf("built-in group %q missing", g)
		}
	}
	if !reflect.DeepEqual(cfg.DefaultGroups, []string{"shell-base"}) {
		t.Errorf("default_groups = %v", cfg.DefaultGroups)
	}
}

func TestAskAllow(t *testing.T) {
	cfg, err := LoadString(`
[groups.k]
allow = ["kubectl get"]
ask_allow = ["kubectl delete"]
`)
	if err != nil {
		t.Fatal(err)
	}
	r, err := cfg.Resolve([]string{"k"})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(r.Allow, []string{"kubectl get"}) || !reflect.DeepEqual(r.AskAllow, []string{"kubectl delete"}) {
		t.Errorf("allow = %v, ask = %v", r.Allow, r.AskAllow)
	}
}

func TestHistoryDaysRange(t *testing.T) {
	for days, ok := range map[int]bool{30: true, 1: true, 0: true, -1: true, -2: false} {
		cfg, err := LoadString(fmt.Sprintf("history_days = %d\n", days))
		if err != nil {
			t.Fatal(err)
		}
		if err := cfg.Validate(); (err == nil) != ok {
			t.Errorf("history_days = %d: valid = %v, want %v", days, err == nil, ok)
		}
	}
	if cfg, _ := LoadBuiltins(); cfg.Logs || cfg.HistoryDays != 30 {
		t.Errorf("defaults: logs = %v, history_days = %d; want false, 30", cfg.Logs, cfg.HistoryDays)
	}
}

func TestBadPatternRejected(t *testing.T) {
	cfg, err := LoadString("[groups.x]\ndeny = [\"sort ... -[^-]*o*\"]\n")
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.Validate(); err == nil {
		t.Error("a malformed pattern must be reported, not silently never match")
	}
}

func TestUnknownKeyRejected(t *testing.T) {
	if _, err := LoadString(`lisen = ["x"]`); err == nil {
		t.Error("misspelled setting should be an error")
	}
	if _, err := LoadString("[groups.x]\nalow = [\"ls\"]\n"); err == nil {
		t.Error("misspelled group key should be an error")
	}
}

func TestResolveIncludes(t *testing.T) {
	cfg, err := LoadString(DefaultTOML)
	if err != nil {
		t.Fatal(err)
	}
	r, err := cfg.Resolve([]string{"dev", "docker"})
	if err != nil {
		t.Fatal(err)
	}
	has := func(list []string, s string) bool {
		for _, x := range list {
			if x == s {
				return true
			}
		}
		return false
	}
	if !has(r.Allow, "git status") || !has(r.Allow, "touch") || !has(r.Allow, "docker ps") {
		t.Error("includes not expanded")
	}
	if !reflect.DeepEqual(r.ReachesOutside, []string{"docker"}) {
		t.Errorf("reaches_outside = %v", r.ReachesOutside)
	}
	if _, err := cfg.Resolve([]string{"nope"}); err == nil {
		t.Error("unknown group should fail")
	}
	cyc, _ := LoadString("[groups.a]\ninclude=[\"b\"]\n[groups.b]\ninclude=[\"a\"]\n")
	if _, err := cyc.Resolve([]string{"a"}); err == nil {
		t.Error("include cycle should fail")
	}
	r2, _ := cfg.Resolve([]string{"shell-base", "go", "node"})
	if !reflect.DeepEqual(r2.ConnectPorts, []int{80, 443}) {
		t.Errorf("connect_ports should be a sorted union: %v", r2.ConnectPorts)
	}
	bad, _ := LoadString("[groups.x]\nallow=[\"ls\"]\nconnect_ports=[70000]\n")
	if bad.Validate() == nil {
		t.Error("invalid port should fail validation")
	}
}

func TestLoadFiles(t *testing.T) {
	dir := t.TempDir()
	SystemDir = filepath.Join(dir, "etc")
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "home"))
	user := filepath.Join(dir, "home", "terminal-share")
	os.MkdirAll(filepath.Join(SystemDir, "conf.d"), 0o755)
	os.MkdirAll(filepath.Join(user, "conf.d"), 0o755)
	os.WriteFile(filepath.Join(SystemDir, "config.toml"), []byte("default_groups = [\"a\"]\n[groups.a]\nallow=[\"ls\"]\n"), 0o644)
	os.WriteFile(filepath.Join(SystemDir, "conf.d", "20-b.toml"), []byte("[groups.b]\nallow=[\"pwd\"]\n"), 0o644)
	os.WriteFile(filepath.Join(SystemDir, "conf.d", "10-a.toml"), []byte("[groups.a]\nallow=[\"cat\"]\n"), 0o644)
	os.WriteFile(filepath.Join(user, "conf.d", "x.toml"), []byte("default_groups = [\"b\"]\n"), 0o644)
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if n := len(cfg.Sources) - len(builtinSources(t)); n != 4 {
		t.Errorf("%d files read, want 4: %v", n, cfg.Sources)
	}
	for _, g := range []string{"git", "debug", "kubernetes"} {
		if _, ok := cfg.Groups[g]; !ok {
			t.Errorf("built-in group %q must be there under the system config", g)
		}
	}
	if cfg.GroupSources["b"] != filepath.Join(SystemDir, "conf.d", "20-b.toml") {
		t.Errorf("group b comes from %q", cfg.GroupSources["b"])
	}
	if !reflect.DeepEqual(cfg.Groups["a"].Allow, []string{"cat"}) {
		t.Error("conf.d must override config.toml")
	}
	if !reflect.DeepEqual(cfg.DefaultGroups, []string{"b"}) {
		t.Error("user conf.d must override system settings")
	}
}

func TestExpandPath(t *testing.T) {
	t.Setenv("TS_TEST_SET", "/x")
	os.Unsetenv("TS_TEST_UNSET")
	if p, ok := ExpandPath("$TS_TEST_SET/sock"); !ok || p != "/x/sock" {
		t.Errorf("got %q %v", p, ok)
	}
	if _, ok := ExpandPath("$TS_TEST_UNSET/sock"); ok {
		t.Error("unset variable should drop the path")
	}
	home, _ := os.UserHomeDir()
	if p, _ := ExpandPath("~/.gitconfig"); p != filepath.Join(home, ".gitconfig") {
		t.Errorf("~ not expanded: %q", p)
	}
}

func TestLoadConfigFlag(t *testing.T) {
	dir := t.TempDir()
	SystemDir = filepath.Join(dir, "etc")
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "home"))
	os.MkdirAll(SystemDir, 0o755)
	os.WriteFile(filepath.Join(SystemDir, "config.toml"), []byte("[groups.system]\nallow=[\"ls\"]\n"), 0o644)
	mine := filepath.Join(dir, "my.toml")
	os.WriteFile(mine, []byte("default_groups = [\"mine\"]\n[groups.mine]\nallow=[\"echo\"]\n"), 0o644)
	t.Setenv(FileEnv, mine)
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(cfg.Sources, append(builtinSources(t), mine)) {
		t.Errorf("sources = %v", cfg.Sources)
	}
	if _, ok := cfg.Groups["system"]; ok {
		t.Error("--config must ignore the system config")
	}
	for _, g := range []string{"git", "debug"} {
		if _, ok := cfg.Groups[g]; !ok {
			t.Errorf("--config builds on the built-ins; %q is missing", g)
		}
	}
	if !reflect.DeepEqual(cfg.DefaultGroups, []string{"mine"}) {
		t.Error("--config settings override the built-in defaults")
	}
	t.Setenv(FileEnv, filepath.Join(dir, "missing.toml"))
	if _, err := Load(); err == nil {
		t.Error("a missing --config file must be an error")
	}
}
