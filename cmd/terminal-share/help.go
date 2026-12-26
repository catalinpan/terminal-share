package main

import (
	"fmt"
	"os"
	"strings"

	"github.com/catalinpan/terminal-share/internal/proto"
)

// helpTopic is one page of the built-in help (F1 in a shared terminal).
type helpTopic struct {
	title string
	body  func() string
}

func helpTopics() []helpTopic {
	static := func(s string) func() string { return func() string { return s } }
	return []helpTopic{
		{"This share", thisShareHelp},
		{"Connect an agent (MCP)", agentHelp},
		{"Connect as a person", personHelp},
		{"Approvals", static(`Commands that need approval show a question in the shared terminal:

  🤖 Request: type in this terminal
    systemctl status nginx
    ❯ 1. Yes
      2. Yes, and don't ask again for this command
      3. No

Answer: click an option, ↑/↓ + Enter, 1-3, y / a / n. Esc or Ctrl-C = No.
Keys during the first half second are ignored. The keys are handled by
terminal-share, so answers also work inside ssh sessions.
Other terminals: terminal-share pending · approve [--always] · deny.
No answer within approval_timeout (default 2m) = declined.

No questions at all: terminal-share share --auto-approve (or auto_approve =
true in the config). Everything that would ask runs. Deny rules still refuse
plain command lines, but not inside pipes, && or bash -c: the remote side
effectively has your account. Fixed when the share starts.`)},
		{"Typing into this terminal", static(`terminal_run types commands at the prompt of this terminal, as if typed
here, wherever the terminal is (including ssh sessions). Not sandboxed.

  --control groups   commands allowed by the share's groups run directly;
                     not listed, shell syntax and ask-groups (ssh) require
                     approval (default)
  --control ask      every typed command requires approval
  --control off      terminal readable only

No typing while a line is half-typed here, while a full-screen program
runs, or when the terminal is not at a prompt (e.g. a password prompt).
Typed commands appear as "🤖 ⌨ <command>" (👤 for a person using
terminal-share connect).`)},
		{"Sandboxed commands (run)", static(`run executes one command in the shared folder:
  - no shell: pipes, redirects, ; && $VARS $(...) ~ are rejected
  - only patterns of the share's permission groups are accepted;
    deny rules always win
  - sandbox (Landlock on Linux, Seatbelt on macOS): writes only inside the
    shared folder, HOME is an empty temporary directory
Shown here as "🤖 $ <command>", output live (each line marked "│"),
then [exit N]. File actions: "🤖 · read <file>". 👤 marks a person using
terminal-share connect.`)},
		{"Session: detach, reattach, history", static(`ctrl-a d                       detach; shell and link keep running
terminal-share attach [ID]     reattach (any terminal of this user)
terminal-share ls              list shared terminals
terminal-share history [ID]    saved transcripts; -f follow, --plain text
exit                           end the shell and revoke the link
ctrl-a a                       send a literal ctrl-a to the shell`)},
		{"Permission groups", static(`Groups grant command patterns, paths, sockets and ports.
  terminal-share groups -v       list groups and rules
  terminal-share share -g a,b    choose groups for a share

Patterns: prefix match; * = one argument; ... = any arguments; $ = end.
  "git status"        git status, with any arguments
  "docker compose *$" docker compose with exactly one more argument
Config: /etc/terminal-share/, ~/.config/terminal-share/ (config.toml, conf.d/*.toml)`)},
		{"All commands", static(strings.TrimSpace(usage))},
	}
}

// thisShareHelp describes the share this terminal belongs to.
func thisShareHelp() string {
	id, link := os.Getenv("TERMINAL_SHARE_ID"), os.Getenv("TERMINAL_SHARE_LINK")
	if id == "" {
		return "Not inside a shared terminal.\n\nStart one: terminal-share share"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "id     %s\nlink   %s\n", id, link)
	if st, err := request(proto.Request{Op: "status"}); err == nil {
		for _, e := range st.Endpoints {
			fmt.Fprintf(&b, "mcp    %s\n", e)
		}
		for _, s := range st.Sessions {
			if s.ID != id {
				continue
			}
			access := "read-write"
			if s.ReadOnly {
				access = "read-only"
			}
			fmt.Fprintf(&b, "root   %s\ngroups %s\naccess %s · sandbox %s · network %s · typing %s\n",
				s.Root, strings.Join(s.Groups, ", "), access, s.Sandbox, s.Network, s.Control)
			if s.AutoApprove {
				b.WriteString("auto-approve on: nothing asks\n")
			}
			if !s.Expires.IsZero() {
				fmt.Fprintf(&b, "expiry %s\n", s.Expires.Format("2006-01-02 15:04"))
			}
			fmt.Fprintf(&b, "usage  %d commands · %d file operations · %d denied\n", s.Commands, s.FileOps, s.Denied)
		}
	}
	_, urls := shareEndpoints()
	fmt.Fprintf(&b, "\nagent:  %s\n", agentMessage(link))
	for _, c := range connectCommands(link, urls) {
		fmt.Fprintf(&b, "person: %s\n", c)
	}
	return b.String()
}

// cmdHelp shows the help (F1 in a shared terminal): the selected topic at
// the top, the topics at the bottom, on the normal screen.
//
//	terminal-share help             the help screen (usage without a terminal)
//	terminal-share help --print     cheat sheet, printed (share-help in a shared shell)
//	terminal-share help TOPIC...    one topic, printed (fuzzy match on the title)
func cmdHelp(args []string) error {
	printOnly := false
	var words []string
	for _, a := range args {
		switch a {
		case "-p", "--print", "-print":
			printOnly = true
		default:
			words = append(words, a)
		}
	}
	topics := helpTopics()
	if len(words) > 0 {
		q := strings.Join(words, " ")
		for _, t := range topics {
			if fuzzyMatch(t.title, q) {
				printTopic(t)
				return nil
			}
		}
		return fmt.Errorf("no help topic matches %q; topics: %s", q, topicTitles(topics))
	}
	if printOnly || !isTerminal(os.Stdin) || !isTerminal(os.Stdout) {
		fmt.Print(highlight(cheatSheet(topics)))
		return nil
	}
	return runHelpMenu(topics)
}

func printTopic(t helpTopic) {
	fmt.Printf("\n%s\n%s\n\n", bold("── "+t.title+" ──"), highlight(strings.TrimRight(t.body(), "\n")))
}

func topicTitles(topics []helpTopic) string {
	var t []string
	for _, x := range topics {
		t = append(t, strings.ToLower(x.title))
	}
	return strings.Join(t, ", ")
}

// cheatSheet is the short printed help: this share, keys, commands, topics.
func cheatSheet(topics []helpTopic) string {
	var b strings.Builder
	b.WriteString("terminal-share help\n")
	if link, urls := shareEndpoints(); link != "" {
		fmt.Fprintf(&b, "  link       %s\n", link)
		for _, c := range connectCommands(link, urls) {
			fmt.Fprintf(&b, "  person     %s\n", c)
		}
		for _, c := range mcpEndpointLines(urls) {
			fmt.Fprintf(&b, "  agent      %s\n", c)
		}
		fmt.Fprintf(&b, "  then send  %s\n", agentMessage(link))
	}
	b.WriteString(`  keys       F1 help screen · ctrl-a d detach · ctrl-a a literal ctrl-a
  approvals  click, ↑/↓ + Enter, 1-3, y / a / n; Esc or Ctrl-C = no
  session    terminal-share attach · ls · history [ID] · exit ends the share
  status     terminal-share status · pending · log
`)
	fmt.Fprintf(&b, "  topics     share-help <topic>: %s\n", topicTitles(topics))
	return b.String()
}

// shareEndpoints returns this terminal's share link and the server's MCP
// URLs (empty outside a shared terminal or without a server).
func shareEndpoints() (link string, urls []string) {
	link = os.Getenv("TERMINAL_SHARE_LINK")
	if st, err := request(proto.Request{Op: "status"}); err == nil {
		urls = st.Endpoints
	}
	return link, urls
}

func agentHelp() string {
	link, urls := shareEndpoints()
	if link == "" {
		link = "terminal-share://…"
	}
	var b strings.Builder
	b.WriteString("1. Add the MCP server to the agent, once, in its MCP settings or with its\n")
	b.WriteString("   own command (name and URL; transport streamable HTTP):\n")
	for _, c := range mcpEndpointLines(urls) {
		fmt.Fprintf(&b, "   %s\n", c)
	}
	b.WriteString("2. Send the agent:\n")
	fmt.Fprintf(&b, "   %s\n", agentMessage(link))
	b.WriteString(`
The agent passes the link as "share" to every tool.
Agents load MCP servers when they start. If the agent started before the
terminal-share server, reconnect the server in the agent, or restart it.
Permanent server: terminal-share service install.
The MCP URL is not a web page; a browser shows only a short description.`)
	return b.String()
}

func personHelp() string {
	link, urls := shareEndpoints()
	if link == "" {
		link = "terminal-share://…"
	}
	var b strings.Builder
	b.WriteString("Interactive client for a shared terminal, run in another terminal:\n\n")
	for _, c := range connectCommands(link, urls) {
		fmt.Fprintf(&b, "  %s\n", c)
	}
	b.WriteString(`
Inside the client:
  <command>       typed into the shared terminal (approval may be required)
  :run <command>  run in the shared folder, sandboxed
  :read [N]       last N lines of the shared terminal
  :info           share details and allowed commands
  :key ctrl-c     send ctrl-c, q or escape
  :quit           leave (the share stays open)

The client needs the terminal-share binary. A browser cannot connect.`)
	return b.String()
}
