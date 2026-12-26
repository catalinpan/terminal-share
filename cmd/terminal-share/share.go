package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/catalinpan/terminal-share/internal/config"
	"github.com/catalinpan/terminal-share/internal/proto"
	"github.com/catalinpan/terminal-share/internal/sandbox"
)

func cmdShare(args []string) error {
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	fs := flag.NewFlagSet("share", flag.ExitOnError)
	var groups string
	fs.StringVar(&groups, "groups", "", "comma-separated permission groups, instead of default_groups; +a,b adds them to default_groups")
	fs.StringVar(&groups, "g", "", "shorthand for --groups")
	readOnly := fs.Bool("read-only", false, "the remote side may read but not change files")
	ttl := fs.Duration("ttl", cfg.DefaultTTL.Duration, "end the share after this long")
	watch := fs.Bool("watch", false, "show activity (and approval prompts) here instead of opening a shell; Ctrl-C ends the share")
	ask := fs.Bool("ask", cfg.Ask, "ask before running commands no granted group allows")
	autoApprove := fs.Bool("auto-approve", cfg.AutoApprove, "answer yes to every approval question; deny rules still apply")
	network := fs.String("network", cfg.Sandbox.Network, "open, or restricted to the groups' connect_ports")
	control := fs.String("control", cfg.TerminalControl, "typing into this terminal by the remote side: groups (allowed commands without approval; default), ask (approval for every command) or off")
	detach := fs.Bool("detach", false, "start the shared terminal in the background (attach later with `terminal-share attach`)")
	fs.BoolVar(detach, "d", false, "shorthand for --detach")
	noSandbox := fs.Bool("no-sandbox", false, "share without a sandbox (commands run with full user rights)")
	parseFlags(fs, args)

	if *control != "off" && *control != "ask" && *control != "groups" {
		return fmt.Errorf("--control must be off, ask or groups")
	}
	if *network != "open" && *network != "restricted" {
		return fmt.Errorf("--network must be open or restricted")
	}
	mode, err := sandbox.ResolveMode(cfg.Sandbox.Mode, *noSandbox)
	if err != nil {
		return err
	}
	dir := "."
	if fs.NArg() > 1 {
		return errors.New("share takes at most one directory")
	}
	if fs.NArg() == 1 {
		dir = fs.Arg(0)
	}
	root, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	if root, err = filepath.EvalSymlinks(root); err != nil {
		return err
	}
	if fi, err := os.Stat(root); err != nil || !fi.IsDir() {
		return fmt.Errorf("%s is not a directory", root)
	}
	home, _ := os.UserHomeDir()
	if realHome, err := filepath.EvalSymlinks(home); err == nil {
		home = realHome
	}
	if root == "/" || root == home {
		return fmt.Errorf("refusing to share %s as a whole; cd into a project folder first", root)
	}

	names := groupNames(groups, cfg.DefaultGroups)
	res, err := cfg.Resolve(names)
	if err != nil {
		return err
	}
	opts := proto.ShareOptions{
		ReadOnly: *readOnly, TTL: *ttl, Ask: *ask, AutoApprove: *autoApprove, Network: *network, SandboxMode: mode, Control: *control,
	}
	spec := proto.BuildSpec(cfg, res, root, opts)
	// The server rebuilds the rules from these when the config files change.
	spec.Reload = &proto.ReloadInfo{ConfigFile: os.Getenv(config.FileEnv), Groups: names, Options: opts, Env: os.Environ()}

	if *watch {
		return watchShare(spec, res, cfg)
	}
	if id := os.Getenv("TERMINAL_SHARE_ID"); id != "" && !*detach {
		return fmt.Errorf("this shell is already inside shared terminal %s; exit it first, or use --detach", id)
	}

	c, err := ensureServer()
	if err != nil {
		return err
	}
	defer c.Close()
	shell := os.Getenv("SHELL")
	if shell == "" {
		shell = "/bin/sh"
	}
	if err := c.send(proto.Request{Op: "open", Share: spec,
		Shell: &proto.ShellSpec{Argv: []string{shell}, Env: append(os.Environ(), "TERMINAL_SHARE_PROMPT="+cfg.PromptMarker)}}); err != nil {
		return err
	}
	resp, err := c.recv()
	if err != nil {
		return err
	}
	info := resp.Session
	var banner strings.Builder
	writeBanner(&banner, info, res, "hosted", cfg)
	rows, cols := termSize()
	if err := c.send(proto.Request{Op: "start", Banner: banner.String(), Attach: !*detach, Rows: rows, Cols: cols}); err != nil {
		return err
	}
	if _, err := c.recv(); err != nil {
		return err
	}
	if *detach {
		fmt.Print(banner.String())
		fmt.Printf("Started in the background. Attach with: terminal-share attach %s\n", info.ID)
		return nil
	}
	return runAttached(c, info.ID, cfg)
}

// writeBanner describes the share. In hosted mode it is the first thing the
// shared terminal shows (and so the start of its history). Wording is
// neutral: the other side may be any agent, tool or person.
func writeBanner(w io.Writer, info *proto.SessionInfo, res *config.Resolved, mode string, cfg *config.Config) {
	row := func(label, text string) { fmt.Fprintf(w, "  %-8s %s\n", label, text) }
	fmt.Fprintf(w, "\n%s  %s\n", bold("terminal-share"), bold(info.Root))
	row("link", green(info.Link))
	row("mcp", mcpURLs(info.Endpoints))

	access := []string{strings.Join(info.Groups, ","), "read-write"}
	if info.ReadOnly {
		access[1] = "read-only"
	}
	if info.Sandbox == "off" {
		access = append(access, red("NO SANDBOX"))
	} else {
		access = append(access, "sandbox "+info.Sandbox)
	}
	access = append(access, "network "+info.Network)
	if !info.Expires.IsZero() {
		access = append(access, "expires "+info.Expires.Format("15:04"))
	}
	row("access", strings.Join(access, " · "))
	if info.AutoApprove {
		row("warning", red("AUTO-APPROVE: every command that would ask runs without asking"))
	} else if info.Ask {
		row("run", "commands outside the groups require approval")
	}
	if mode != "watch" && !(info.AutoApprove && info.Control != "off") {
		switch info.Control {
		case "ask":
			row("typing", "each command requires approval")
		case "groups":
			row("typing", "allowed commands run directly (unsandboxed); others require approval")
		default:
			row("typing", "disabled (terminal readable)")
		}
	}
	if len(res.ReachesOutside) > 0 {
		row("note", yellow(strings.Join(res.ReachesOutside, ", ")+" act outside the folder"))
	}
	for _, warn := range info.Warnings {
		row("warning", yellow(warn))
	}
	if note := serverConfigNote(cfg); note != "" {
		row("note", yellow(note))
	}
	fmt.Fprintln(w)
	row("agents", "1. add the MCP server to the agent, once (name and URL; transport streamable HTTP):")
	for _, c := range mcpEndpointLines(info.Endpoints) {
		row("", "   "+highlight(c))
	}
	row("", "2. send the agent:")
	row("", "   "+highlight(agentMessage(info.Link)))
	for i, c := range connectCommands(info.Link, info.Endpoints) {
		label := ""
		if i == 0 {
			label = "humans"
		}
		row(label, highlight(c))
	}
	if mode == "watch" {
		row("session", "activity below · Ctrl-C ends the share")
	} else {
		detach := "close window"
		if _, on, _ := config.ParseEscapeKey(cfg.EscapeKey); on {
			detach = cfg.EscapeKey + " d"
		}
		row("session", highlight(fmt.Sprintf("detach %s · reattach: terminal-share attach %s · history: terminal-share history %s · end: exit", detach, info.ID, info.ID)))
	}
	fmt.Fprintln(w)
}

// mcpURLs lists the MCP endpoints: loopback first (this host), then the
// others (containers, LAN).
func mcpURLs(endpoints []string) string {
	if len(endpoints) == 0 {
		return yellow("not listening on any address (see terminal-share status)")
	}
	var local, other []string
	for _, e := range endpoints {
		if strings.Contains(e, "//127.") || strings.Contains(e, "//[::1]") {
			local = append(local, e)
		} else {
			other = append(other, e)
		}
	}
	var parts []string
	if len(local) > 0 {
		parts = append(parts, strings.Join(local, " ")+dim(" (this host)"))
	}
	if len(other) > 0 {
		parts = append(parts, strings.Join(other, " ")+dim(" (containers)"))
	}
	return strings.Join(parts, " · ")
}

func printSummary(r *proto.Response) {
	if r.Session == nil {
		fmt.Println(dim("terminal-share: share ended"))
		return
	}
	s := r.Session
	fmt.Println(dim(fmt.Sprintf("terminal-share: share ended · %d commands, %d file operations, %d denied",
		s.Commands, s.FileOps, s.Denied)))
}

// watchShare shares without a shell: the activity is shown here, approval
// requests are answered here, and Ctrl-C ends the share.
func watchShare(spec *proto.ShareSpec, res *config.Resolved, cfg *config.Config) error {
	c, err := ensureServer()
	if err != nil {
		return err
	}
	defer c.Close()
	if err := c.send(proto.Request{Op: "open", Share: spec}); err != nil {
		return err
	}
	resp, err := c.recv()
	if err != nil {
		return err
	}
	info := resp.Session
	writeBanner(os.Stdout, info, res, "watch", cfg)
	ended := make(chan *proto.Response, 1)
	go func() {
		for {
			r, err := c.recv()
			if err != nil {
				ended <- &proto.Response{Ended: "the terminal-share server stopped"}
				return
			}
			if r.Ended != "" {
				ended <- r
				return
			}
		}
	}()

	w, err := dial()
	if err != nil {
		return err
	}
	defer w.Close()
	if err := w.send(proto.Request{Op: "watch", Session: info.ID, Interactive: true}); err != nil {
		return err
	}
	events := streamEvents(w)
	p := newPrompter(cfg.Notify)
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	for {
		select {
		case ev, ok := <-events:
			if !ok {
				return nil
			}
			printEvent(ev, false)
			p.event(ev)
		case line := <-p.lines:
			p.answer(line)
		case r := <-ended:
			printSummary(r)
			return nil
		case <-sig:
			fmt.Println()
			_ = c.c.CloseWrite() // ends the share
			select {
			case r := <-ended:
				printSummary(r)
			case <-time.After(2 * time.Second):
			}
			return nil
		}
	}
}

// streamEvents turns a watch connection into a channel of events.
func streamEvents(w *conn) <-chan *proto.Event {
	events := make(chan *proto.Event)
	go func() {
		defer close(events)
		for {
			r, err := w.recv()
			if err != nil {
				return
			}
			if r.Event != nil {
				events <- r.Event
			}
		}
	}()
	return events
}

// serverConfigNote points out a server that was started with other config
// files: the groups come from this command's config, but the addresses the
// server listens on come from the config it was started with.
func serverConfigNote(cfg *config.Config) string {
	st, err := request(proto.Request{Op: "status"})
	if err != nil {
		return ""
	}
	if st.Build != "" && st.Build != proto.BuildID() {
		return "the running server is an older build of terminal-share (pid " + fmt.Sprint(st.PID) + "); " +
			"to use this one: terminal-share server stop (ends all shares), then share again"
	}
	if st.Config == nil || slices.Equal(st.Config, cfg.Sources) {
		return ""
	}
	return fmt.Sprintf("note: the running server was started with other config files (%s); "+
		"its listen addresses come from those. `terminal-share server stop` restarts it (ending all shares)",
		strings.Join(st.Config, ", "))
}

// connectCommands are the exact commands a person runs to connect: one per
// endpoint, labelled like the mcp line.
func connectCommands(link string, endpoints []string) []string {
	if len(endpoints) == 0 {
		return []string{"terminal-share connect " + link}
	}
	var out []string
	for _, e := range endpoints {
		// A shell comment, so the whole line can be copied and run.
		where := "   # from containers"
		if strings.Contains(e, "//127.") || strings.Contains(e, "//[::1]") {
			where = "   # from this host"
		}
		out = append(out, "terminal-share connect "+link+" --url "+e+where)
	}
	// This host first.
	sort.SliceStable(out, func(i, j int) bool {
		return strings.Contains(out[i], "# from this host") && !strings.Contains(out[j], "# from this host")
	})
	return out
}

// mcpEndpointLines are the MCP servers an agent adds, as "terminal-share URL"
// (name and URL), one per endpoint (this host first), each with where it is
// reachable from. Any MCP
// client works; how to add a server differs per agent, so no client-specific
// command is shown.
func mcpEndpointLines(endpoints []string) []string {
	if len(endpoints) == 0 {
		endpoints = []string{"http://127.0.0.1:7700/mcp"}
	}
	var local, other []string
	for _, e := range endpoints {
		if strings.Contains(e, "//127.") || strings.Contains(e, "//[::1]") {
			local = append(local, "terminal-share "+e+"   # agent on this host")
		} else {
			other = append(other, "terminal-share "+e+"   # agent in a container")
		}
	}
	return append(local, other...)
}

// groupNames turns --groups into the list of groups: the default groups
// when it is empty, the given ones instead of them, or with a leading "+"
// the default groups plus the given ones. Duplicates are dropped.
func groupNames(flag string, defaults []string) []string {
	flag = strings.TrimSpace(flag)
	var names []string
	switch {
	case flag == "":
		names = append(names, defaults...)
	case strings.HasPrefix(flag, "+"):
		names = append(append(names, defaults...), strings.Split(flag[1:], ",")...)
	default:
		names = strings.Split(flag, ",")
	}
	seen := map[string]bool{}
	out := names[:0]
	for _, n := range names {
		if n = strings.TrimSpace(n); n != "" && !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	return out
}

// agentMessage is what to send an agent so it joins the share.
func agentMessage(link string) string {
	return "Connect to the terminal session " + link + " using the terminal-share MCP tools; start with share_info."
}
