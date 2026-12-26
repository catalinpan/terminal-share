// Command terminal-share shares a folder of this machine with the Agent
// (or any MCP client), letting it run only the commands you grant.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/catalinpan/terminal-share/internal/config"
	"github.com/catalinpan/terminal-share/internal/sandbox"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

const usage = `terminal-share - shared terminals and folders for agents, tools and people, limited to granted commands

Usage:
  terminal-share share [-g groups] [--ask] [--auto-approve] [--read-only]
                     [--network restricted] [--ttl 2h] [-d] [--watch] [--no-sandbox] [DIR]
        Share DIR (default: current directory) in a new shell, like screen.
        Remote commands and their output appear in it as they run; local
        typing continues as usual. Ctrl-A d detaches; shell and link remain
        until exit. -d: start detached. --watch: no shell, activity only;
        Ctrl-C ends the share.
        --ask: ask about commands no group allows, instead of refusing them.
        --auto-approve: run everything that would ask without asking. Deny
        rules cannot see inside pipes or bash -c, so this gives the remote
        side your account.
  terminal-share connect LINK [--url URL]
        Interactive client for a shared terminal (for people).
  terminal-share attach [ID]   Reattach to a shared terminal (like screen -r).
  terminal-share ls            List the shared terminals (like screen -ls).
  terminal-share history [ID] [--plain] [-f]
                               List saved sessions, or show everything one
                               showed (-f: follow it live; --plain: no colours).
  terminal-share log [-n 20] [--session ID]
        Follow activity in all shares and answer approval requests.
  terminal-share approve [ID] [--always]
  terminal-share deny [ID]     Answer an approval request (default: the oldest;
                               inside a share's shell, the oldest of that share).
  terminal-share pending       List requests waiting for approval.
  terminal-share status        Show the server and the active shares.
  terminal-share groups [-v] [NAME...]
                               List permission groups (-v: with their rules).
  terminal-share config [--default]
                               Show which config files are read (--default:
                               print the built-in config).
  terminal-share setup         How agents and clients connect; system checks.
  terminal-share server [--idle-exit 10m]
                               Run the background server in the foreground
                               (normally started automatically, or by systemd).
  terminal-share server stop   Stop the background server and end all shares.
  terminal-share service install|uninstall|status
                               Run the server at login (systemd user unit on
                               Linux, launchd agent on macOS).
  terminal-share version

Configuration: /etc/terminal-share/config.toml, /etc/terminal-share/conf.d/*.toml,
~/.config/terminal-share/config.toml, ~/.config/terminal-share/conf.d/*.toml

  --config FILE   (any command) use the built-in defaults plus FILE only,
                  ignoring the files above; the server it starts uses it too.
                  Same as setting TERMINAL_SHARE_CONFIG=FILE.
`

func main() {
	sandbox.MaybeRunHelper() // never returns when running as the sandbox helper

	argv, err := takeConfigFlag(os.Args[1:])
	if err != nil {
		fmt.Fprintln(os.Stderr, "terminal-share:", err)
		os.Exit(2)
	}
	if len(argv) < 1 {
		fmt.Fprint(os.Stderr, highlight(usage))
		os.Exit(2)
	}
	cmd, args := argv[0], argv[1:]
	switch cmd {
	case "share":
		err = cmdShare(args)
	case "attach", "a", "-r":
		err = cmdAttach(args)
	case "connect":
		err = cmdConnect(args)
	case "ls", "list", "-ls":
		err = cmdList(args)
	case "history":
		err = cmdHistory(args)
	case "log", "logs":
		err = cmdLog(args)
	case "status":
		err = cmdStatus(args)
	case "approve", "allow":
		err = cmdDecide(args, false)
	case "deny":
		err = cmdDecide(args, true)
	case "pending":
		err = cmdPending(args)
	case "groups":
		err = cmdGroups(args)
	case "config":
		err = cmdConfig(args)
	case "setup":
		err = cmdSetup(args)
	case "server", "daemon":
		err = cmdServer(args)
	case "service":
		err = cmdService(args)
	case "version", "--version", "-v":
		fmt.Println("terminal-share", version)
	case "help":
		err = cmdHelp(args)
	case "--help", "-h":
		fmt.Print(highlight(usage))
	default:
		fmt.Fprintf(os.Stderr, "terminal-share: unknown command %q\n\n%s", cmd, highlight(usage))
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "terminal-share: %v\n", err)
		os.Exit(1)
	}
}

// takeConfigFlag removes --config FILE / --config=FILE from anywhere in the
// arguments and exports it as TERMINAL_SHARE_CONFIG (an absolute path), so
// that the background server started by this command reads the same file.
func takeConfigFlag(args []string) ([]string, error) {
	var out []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		var file string
		switch {
		case a == "--":
			out = append(out, args[i:]...)
			i = len(args)
			continue
		case a == "--config" || a == "-config":
			if i+1 >= len(args) {
				return nil, fmt.Errorf("--config needs a file")
			}
			i++
			file = args[i]
		case strings.HasPrefix(a, "--config=") || strings.HasPrefix(a, "-config="):
			file = a[strings.Index(a, "=")+1:]
		default:
			out = append(out, a)
			continue
		}
		abs, err := filepath.Abs(file)
		if err != nil {
			return nil, err
		}
		if fi, err := os.Stat(abs); err != nil {
			return nil, fmt.Errorf("--config: %w", err)
		} else if fi.IsDir() {
			return nil, fmt.Errorf("--config: %s is a directory", abs)
		}
		os.Setenv(config.FileEnv, abs)
	}
	return out, nil
}
