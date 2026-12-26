package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"syscall"

	"github.com/catalinpan/terminal-share/groups"
	"github.com/catalinpan/terminal-share/internal/config"
	"github.com/catalinpan/terminal-share/internal/daemon"
	"github.com/catalinpan/terminal-share/internal/proto"
	"github.com/catalinpan/terminal-share/internal/sandbox"
)

// --- output helpers ---

var colour = func() bool {
	if os.Getenv("NO_COLOR") != "" {
		return false
	}
	return isTerminal(os.Stdout)
}()

func style(code, s string) string {
	if !colour {
		return s
	}
	return "\x1b[" + code + "m" + s + "\x1b[0m"
}

func bold(s string) string   { return style("1", s) }
func dim(s string) string    { return style("2", s) }
func red(s string) string    { return style("31", s) }
func yellow(s string) string { return style("33", s) }
func green(s string) string  { return style("32", s) }

func loadConfig() (*config.Config, error) {
	cfg, err := config.Load()
	if err != nil {
		return nil, err
	}
	return cfg, cfg.Validate()
}

func printEvent(ev *proto.Event, showSession bool) {
	ts := dim(ev.Time.Local().Format("15:04:05"))
	sess := ""
	if showSession {
		sess = dim(ev.Session) + " "
	}
	kind := fmt.Sprintf("%-8s", ev.Kind)
	switch ev.Kind {
	case "denied", "error", "rejected":
		kind = red(kind)
	case "open", "close":
		kind = bold(kind)
	case "ask":
		kind = yellow(kind)
	case "approved":
		kind = green(kind)
	}
	line := fmt.Sprintf("%s %s%s %s", ts, sess, kind, ev.Summary)
	if ev.ExitCode != nil {
		res := fmt.Sprintf("→ %d", *ev.ExitCode)
		if *ev.ExitCode != 0 {
			res = yellow(res)
		}
		line += fmt.Sprintf("  %s %s", res, dim(fmt.Sprintf("(%.1fs)", ev.Duration)))
	}
	if ev.Kind == "ask" {
		line += dim("  [" + ev.Approval + "]")
	}
	fmt.Println(line)
}

// --- log ---

func cmdLog(args []string) error {
	fs := flag.NewFlagSet("log", flag.ExitOnError)
	n := fs.Int("n", 20, "number of past events to show first")
	session := fs.String("session", "", "only this share (its id from `terminal-share status`)")
	parseFlags(fs, args)
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	c, err := dial()
	if err != nil {
		where := "set logs = true in the config to keep a record in audit.log"
		if cfg.Logs {
			where = "past activity is in " + filepath.Join(proto.StateDir(), "audit.log")
		}
		return fmt.Errorf("no terminal-share server is running (it starts with the first `terminal-share share`); %s", where)
	}
	defer c.Close()
	if err := c.send(proto.Request{Op: "watch", Session: *session, Backlog: *n, Interactive: true}); err != nil {
		return err
	}
	fmt.Println(dim("Following terminal-share activity. Approval requests can be answered here. Ctrl-C to stop."))
	events := streamEvents(c)
	p := newPrompter(cfg.Notify)
	answered := map[string]bool{}
	for {
		select {
		case ev, ok := <-events:
			if !ok {
				return nil
			}
			printEvent(ev, *session == "")
			// Replayed history: only requests still open need an answer.
			if ev.Kind == "approved" || ev.Kind == "rejected" {
				answered[ev.Approval] = true
			}
			if ev.Kind == "ask" && answered[ev.Approval] {
				continue
			}
			p.event(ev)
		case line := <-p.lines:
			p.answer(line)
		}
	}
}

// --- status ---

func cmdStatus(args []string) error {
	resp, err := request(proto.Request{Op: "status"})
	if err != nil {
		var ne *net.OpError
		if errors.As(err, &ne) || errors.Is(err, os.ErrNotExist) {
			fmt.Println("No terminal-share server is running. It starts with the first `terminal-share share`.")
			return nil
		}
		return err
	}
	fmt.Printf("%s %s (pid %d)\n", bold("terminal-share server"), resp.Version, resp.PID)
	if resp.Build != "" && resp.Build != proto.BuildID() {
		fmt.Printf("  %s\n", yellow("older build than this terminal-share program: terminal-share server stop (ends all shares), then share again"))
	}
	fmt.Printf("  sandbox    %s\n", resp.Sandbox)
	fmt.Printf("  config     %s\n", strings.Join(resp.Config, ", "))
	for _, e := range resp.Endpoints {
		fmt.Printf("  endpoint   %s\n", e)
	}
	for _, p := range resp.Pending {
		fmt.Printf("  waiting    %s %s\n", p, dim("(not available yet; retried every 15s)"))
	}
	if len(resp.Sessions) == 0 {
		fmt.Println("\nNo active shares.")
		return nil
	}
	fmt.Println()
	for _, s := range resp.Sessions {
		access := "rw"
		if s.ReadOnly {
			access = "ro"
		}
		exp := ""
		if !s.Expires.IsZero() {
			exp = " · expires " + s.Expires.Format("15:04")
		}
		extra := ""
		if s.AutoApprove {
			extra += " · auto-approve"
		} else if s.Ask {
			extra += " · ask"
		}
		if s.Network == "restricted" {
			extra += " · network restricted"
		}
		fmt.Printf("%s  %s  [%s] %s  %s\n", bold(s.ID), s.Root, access, strings.Join(s.Groups, ","), termState(s))
		fmt.Printf("        sandbox %s%s · since %s%s · %d commands, %d file ops, %d denied\n",
			s.Sandbox, extra, s.Created.Format("15:04"), exp, s.Commands, s.FileOps, s.Denied)
		for _, w := range s.Warnings {
			fmt.Printf("        %s\n", yellow("warning: "+w))
		}
	}
	if p, err := request(proto.Request{Op: "pending"}); err == nil && len(p.Approvals) > 0 {
		fmt.Printf("\n%s\n", yellow(fmt.Sprintf("%d request(s) waiting for approval: terminal-share pending", len(p.Approvals))))
	}
	return nil
}

// termState describes a share's terminal for status and ls.
func termState(s proto.SessionInfo) string {
	if !s.Terminal {
		return dim("(--watch, no terminal)")
	}
	state := yellow("detached")
	if s.Attached == 1 {
		state = green("attached")
	} else if s.Attached > 1 {
		state = green(fmt.Sprintf("attached ×%d", s.Attached))
	}
	if s.ShareEnded {
		state += dim(" · share ended, shell still open")
	}
	return state
}

// cmdList lists the shared terminals, like screen -ls.
func cmdList(args []string) error {
	resp, err := request(proto.Request{Op: "status"})
	if err != nil {
		fmt.Println("No terminal-share server is running, so there are no shared terminals.")
		return nil
	}
	n := 0
	for _, s := range resp.Sessions {
		if !s.Terminal {
			continue
		}
		if n == 0 {
			fmt.Println(bold("Shared terminals:"))
		}
		n++
		exp := ""
		if !s.Expires.IsZero() && !s.ShareEnded {
			exp = " · link expires " + s.Expires.Format("15:04")
		}
		fmt.Printf("  %s  %-22s %s\n", bold(s.ID), termState(s), s.Root)
		fmt.Printf("          %s\n", dim(fmt.Sprintf("since %s%s · %d commands, %d file ops, %d denied",
			s.Created.Format("Mon 15:04"), exp, s.Commands, s.FileOps, s.Denied)))
	}
	if n == 0 {
		fmt.Println("No shared terminals. Start one with `terminal-share share`.")
		return nil
	}
	fmt.Println(dim("\nAttach: terminal-share attach ID · history: terminal-share history ID"))
	return nil
}

// --- groups ---

func cmdGroups(args []string) error {
	fs := flag.NewFlagSet("groups", flag.ExitOnError)
	verbose := fs.Bool("v", false, "show each group's rules")
	parseFlags(fs, args)
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	names := fs.Args()
	listing := len(names) == 0
	if listing {
		// Built-in groups first, then each file's, in the order they were read.
		order := map[string]int{}
		for i, s := range cfg.Sources {
			order[s] = i
		}
		for n := range cfg.Groups {
			names = append(names, n)
		}
		sort.Slice(names, func(i, j int) bool {
			bi, bj := isBuiltin(cfg.GroupSources[names[i]]), isBuiltin(cfg.GroupSources[names[j]])
			if bi != bj {
				return bi
			}
			if !bi {
				if oi, oj := order[cfg.GroupSources[names[i]]], order[cfg.GroupSources[names[j]]]; oi != oj {
					return oi < oj
				}
			}
			return names[i] < names[j]
		})
	} else {
		*verbose = true
	}
	heading := ""
	def := map[string]bool{}
	for _, n := range cfg.DefaultGroups {
		def[n] = true
	}
	for _, n := range names {
		g, ok := cfg.Groups[n]
		if !ok {
			return fmt.Errorf("unknown group %q", n)
		}
		if listing {
			h := "Built in"
			if src := cfg.GroupSources[n]; !isBuiltin(src) {
				h = "From " + src
			}
			if h != heading {
				if heading != "" {
					fmt.Println()
				}
				fmt.Println(dim(h + ":"))
				heading = h
			}
		}
		mark := ""
		if def[n] {
			mark = dim(" (default)")
		}
		fmt.Printf("%s%s  %s\n", bold(n), mark, g.Description)
		if !*verbose {
			continue
		}
		list := func(label string, items []string) {
			if len(items) > 0 {
				fmt.Printf("    %-12s %s\n", label, strings.Join(items, ", "))
			}
		}
		list("include", g.Include)
		if g.Ask {
			list("allow", append([]string{"(each requires approval)"}, g.Allow...))
		} else {
			list("allow", g.Allow)
		}
		if len(g.AskAllow) > 0 {
			list("ask_allow", append([]string{"(each requires approval)"}, g.AskAllow...))
		}
		list("deny", g.Deny)
		list("env", g.Env)
		var set []string
		for k, v := range g.SetEnv {
			set = append(set, k+"="+v)
		}
		sort.Strings(set)
		list("set_env", set)
		list("read_paths", g.ReadPaths)
		list("write_paths", g.WritePaths)
		list("unix_sockets", g.UnixSockets)
		if !listing {
			fmt.Printf("    %-12s %s\n", "defined in", cfg.GroupSources[n])
		}
		if g.ReachesOutside {
			fmt.Printf("    %s\n", yellow("acts outside the shared folder"))
		}
		fmt.Println()
	}
	if !*verbose {
		fmt.Println(dim("\n`terminal-share groups -v` or `terminal-share groups NAME` shows the rules."))
	}
	return nil
}

func isBuiltin(source string) bool { return strings.HasPrefix(source, config.BuiltinSource) }

// --- config ---

func cmdConfig(args []string) error {
	fs := flag.NewFlagSet("config", flag.ExitOnError)
	printDefault := fs.Bool("default", false, "print the built-in default configuration")
	parseFlags(fs, args)
	if *printDefault {
		fmt.Print(config.DefaultTOML)
		for _, f := range groups.Files() {
			fmt.Printf("\n# ======== built-in groups: %s ========\n\n%s", f.Name, f.TOML)
		}
		return nil
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	fmt.Println(bold("Files read, in order:"))
	for _, s := range cfg.Sources {
		fmt.Printf("  %s\n", s)
	}
	if os.Getenv(config.FileEnv) != "" {
		fmt.Println(dim("\n(--config: other config files are not read)"))
	} else {
		printOtherConfigFiles(cfg)
	}
	fmt.Println(bold("\nEffective settings:"))
	fmt.Printf("  listen          %s\n", strings.Join(cfg.Listen, ", "))
	fmt.Printf("  default_groups  %s\n", strings.Join(cfg.DefaultGroups, ", "))
	fmt.Printf("  default_ttl     %s\n", cfg.DefaultTTL.Duration)
	fmt.Printf("  history_days    %d\n", cfg.HistoryDays)
	fmt.Printf("  logs            %v\n", cfg.Logs)
	fmt.Printf("  idle_exit       %s\n", cfg.IdleExit.Duration)
	fmt.Printf("  sandbox.mode    %s\n", cfg.Sandbox.Mode)
	fmt.Printf("  limits          timeout %s (max %s), output %d bytes, files %d bytes\n",
		cfg.Limits.Timeout.Duration, cfg.Limits.MaxTimeout.Duration, cfg.Limits.MaxOutputBytes, cfg.Limits.MaxFileBytes)
	fmt.Printf("  groups          %d (see `terminal-share groups`)\n", len(cfg.Groups))
	return nil
}

// --- setup ---

func cmdSetup(args []string) error {
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	port := "7700"
	if len(cfg.Listen) > 0 {
		if _, p, err := net.SplitHostPort(cfg.Listen[0]); err == nil {
			port = p
		}
	}
	fmt.Println(bold("Connecting to a shared terminal"))
	fmt.Println("  Agents: any MCP client, streamable HTTP transport, at one of these URLs:")
	fmt.Printf("    http://127.0.0.1:%s/mcp            same host\n", port)
	fmt.Printf("    http://host.docker.internal:%s/mcp container on this host", port)
	if runtime.GOOS == "linux" {
		fmt.Print(dim("  (docker run --add-host=host.docker.internal:host-gateway, or the docker0 address)"))
	}
	fmt.Println()
	fmt.Println("    Add it once in the agent's MCP settings (name terminal-share). Then send the agent the")
	fmt.Println("    share link; it passes the link as \"share\" to every tool, starting with share_info.")
	fmt.Println("  Humans:  terminal-share connect LINK [--url URL]   (default URL: this host)")
	fmt.Println(bold("\nSharing"))
	fmt.Println("  cd /path/to/project && terminal-share share -g shell-base,git")
	fmt.Println(bold("\nChecks"))
	caps := sandbox.Detect()
	if caps.Mode != "" {
		fmt.Printf("   %s sandbox available: %s\n", green("✓"), caps.Detail)
		if !caps.Network {
			fmt.Printf("   %s sandbox.network = \"restricted\" is not enforceable here (needs Landlock ABI 4)\n", yellow("!"))
		}
		if !caps.UnixSockets {
			fmt.Printf("   %s unix sockets cannot be restricted here (needs Landlock ABI 9)\n", yellow("!"))
		}
	} else {
		fmt.Printf("   %s no sandbox (%s): shares need --no-sandbox\n", red("✗"), caps.Detail)
	}
	resp, err := request(proto.Request{Op: "status"})
	if err != nil {
		fmt.Printf("   %s server not running (starts with the first share); it will listen on %s\n",
			dim("-"), strings.Join(cfg.Listen, ", "))
		return nil
	}
	fmt.Printf("   %s server running\n", green("✓"))
	for _, e := range resp.Endpoints {
		fmt.Printf("   %s listening on %s\n", green("✓"), e)
	}
	for _, p := range resp.Pending {
		fmt.Printf("   %s not listening on %s yet (interface missing?)\n", yellow("!"), p)
	}
	return nil
}

// --- server ---

func cmdServer(args []string) error {
	if len(args) > 0 && args[0] == "stop" {
		if _, err := request(proto.Request{Op: "stop"}); err != nil {
			fmt.Println("No terminal-share server is running.")
			return nil
		}
		fmt.Println("terminal-share server stopped; all shares ended.")
		return nil
	}
	fs := flag.NewFlagSet("server", flag.ExitOnError)
	idle := fs.String("idle-exit", "", "exit after this long without shares (0 = never; default: idle_exit from the config)")
	parseFlags(fs, args)
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	idleExit := cfg.IdleExit.Duration
	if *idle != "" {
		var d config.Duration
		if err := d.UnmarshalText([]byte(*idle)); err != nil {
			return err
		}
		idleExit = d.Duration
	}
	log.SetFlags(log.LstdFlags)
	// stderr goes to the terminal-share CLI that started the server (it
	// reads it until the server is up, to report a failed start) or to the
	// service manager (journald). Once the CLI has gone, writes to it fail
	// with EPIPE instead of killing the server.
	signal.Notify(make(chan os.Signal, 1), syscall.SIGPIPE)
	if cfg.Logs {
		if err := os.MkdirAll(proto.StateDir(), 0o700); err != nil {
			return err
		}
		f, err := os.OpenFile(filepath.Join(proto.StateDir(), "server.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		defer f.Close()
		log.SetOutput(io.MultiWriter(f, os.Stderr)) // the file first: a gone stderr must not stop it
	}
	d := daemon.New(daemon.Options{Listen: cfg.Listen, IdleExit: idleExit, Version: version, Config: cfg.Sources,
		HistoryDays: cfg.HistoryDays, Logs: cfg.Logs})
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-sig
		d.Stop()
	}()
	return d.Run()
}

func printOtherConfigFiles(cfg *config.Config) {
	fmt.Println(bold("\nAlso looked for:"))
	read := map[string]bool{}
	for _, s := range cfg.Sources {
		read[s] = true
	}
	for _, f := range config.Files() {
		if !read[f] {
			fmt.Printf("  %s %s\n", f, dim("(not present)"))
		}
	}
	fmt.Printf("  %s %s\n", filepath.Join(config.SystemDir, "conf.d", "*.toml"), dim("(any)"))
	if d := config.UserDir(); d != "" {
		fmt.Printf("  %s %s\n", filepath.Join(d, "conf.d", "*.toml"), dim("(any)"))
	}
}
