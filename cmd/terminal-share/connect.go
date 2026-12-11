package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/terminal-share/terminal-share/internal/proto"
)

const connectHelp = `  <command>       type into the shared terminal (approval may be required)
  :run <command>  run in the shared folder, sandboxed
  :read [N]       last N lines of the shared terminal (default 40)
  :info           share details and allowed commands
  :key <key>      send ctrl-c, q or escape
  :help           this list
  :quit           leave (the share stays open)`

// cmdConnect is an interactive client for a shared terminal, for people:
// the same tools an agent uses, one line at a time.
func cmdConnect(args []string) error {
	fs := flag.NewFlagSet("connect", flag.ExitOnError)
	url := fs.String("url", envOr("TERMINAL_SHARE_URL", "http://127.0.0.1:7700/mcp"), "MCP endpoint of the sharing host")
	parseFlags(fs, args)
	if fs.NArg() != 1 {
		return errors.New("usage: terminal-share connect LINK [--url URL]")
	}
	link := strings.TrimSpace(fs.Arg(0))

	ctx := context.Background()
	client := mcp.NewClient(&mcp.Implementation{Name: proto.ConnectClientName, Version: version}, nil)
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	cs, err := client.Connect(cctx, &mcp.StreamableClientTransport{Endpoint: *url, MaxRetries: -1}, nil)
	cancel()
	if err != nil {
		return fmt.Errorf("connecting to %s: %w", *url, err)
	}
	defer cs.Close()

	call := func(tool string, a map[string]any) (string, bool) {
		a["share"] = link
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: a})
		if err != nil {
			return err.Error(), true
		}
		var b strings.Builder
		for _, c := range res.Content {
			if t, ok := c.(*mcp.TextContent); ok {
				b.WriteString(t.Text)
			}
		}
		return strings.TrimRight(b.String(), "\n"), res.IsError
	}
	show := func(out string, isErr bool) {
		if isErr {
			fmt.Println(red(out))
		} else {
			fmt.Println(out)
		}
	}

	info, isErr := call("share_info", map[string]any{})
	if isErr {
		return errors.New(info)
	}
	head, _, _ := strings.Cut(info, "\n\n")
	fmt.Printf("%s %s\n%s\n%s\n\n", bold("connected"), dim(*url), head, dim(connectHelp))

	in := bufio.NewScanner(os.Stdin)
	in.Buffer(make([]byte, 64<<10), 1<<20)
	for {
		fmt.Print(bold("share> "))
		if !in.Scan() {
			fmt.Println()
			return in.Err()
		}
		line := strings.TrimSpace(in.Text())
		cmd, rest, _ := strings.Cut(line, " ")
		rest = strings.TrimSpace(rest)
		switch {
		case line == "":
		case cmd == ":quit" || cmd == ":q" || cmd == ":exit":
			return nil
		case cmd == ":help" || cmd == ":h" || cmd == "?":
			fmt.Println(connectHelp)
		case cmd == ":info":
			show(call("share_info", map[string]any{}))
		case cmd == ":read":
			n := 40
			if v, err := strconv.Atoi(rest); err == nil && v > 0 {
				n = v
			}
			show(call("read_terminal", map[string]any{"lines": n}))
		case cmd == ":run":
			if rest == "" {
				fmt.Println("usage: :run <command>")
				continue
			}
			show(call("run", map[string]any{"command": rest}))
		case cmd == ":key":
			show(call("terminal_keys", map[string]any{"key": rest}))
		case strings.HasPrefix(cmd, ":"):
			fmt.Println("unknown command; :help lists them")
		default:
			fmt.Println(dim("waiting for the terminal (approval may be required on the sharing side)…"))
			show(call("terminal_run", map[string]any{"command": line}))
		}
	}
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}
