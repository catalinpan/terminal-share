// Command mcp-client calls terminal-share's MCP tools the way the Agent
// would, so a share can be tested without the Agent. For local testing only.
//
//	go run ./local-test/mcp-client tools
//	go run ./local-test/mcp-client run command='ls -la'
//	go run ./local-test/mcp-client read_file path=README.md
//	go run ./local-test/mcp-client list_files recursive:=true
//
// key=value sends a string; key:=value sends JSON (numbers, true/false, lists).
// The share link comes from --share or $TERMINAL_SHARE_LINK, which is set
// inside the shell that `terminal-share share` opens.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func main() {
	url := flag.String("url", "http://127.0.0.1:7700/mcp", "terminal-share MCP endpoint")
	share := flag.String("share", os.Getenv("TERMINAL_SHARE_LINK"), "share link (default: $TERMINAL_SHARE_LINK)")
	timeout := flag.Duration("timeout", 5*time.Minute, "give up after this long (approvals can take a while)")
	flag.Usage = func() {
		fmt.Fprintf(os.Stderr, "usage: mcp-client [--url URL] [--share LINK] TOOL [key=value | key:=json ...]\n"+
			"       mcp-client tools\n\nTools: share_info, run, read_file, write_file, edit_file, list_files, search\n\n")
		flag.PrintDefaults()
	}
	flag.Parse()
	if flag.NArg() < 1 {
		flag.Usage()
		os.Exit(2)
	}
	if err := run(*url, *share, *timeout, flag.Arg(0), flag.Args()[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "mcp-client:", err)
		os.Exit(1)
	}
}

func run(url, share string, timeout time.Duration, tool string, kv []string) error {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	client := mcp.NewClient(&mcp.Implementation{Name: "mcp-client", Version: "dev"}, nil)
	cs, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: url, MaxRetries: -1}, nil)
	if err != nil {
		return fmt.Errorf("connecting to %s: %w (is a share open?)", url, err)
	}
	defer cs.Close()

	if tool == "tools" {
		res, err := cs.ListTools(ctx, nil)
		if err != nil {
			return err
		}
		for _, t := range res.Tools {
			desc, _, _ := strings.Cut(t.Description, "\n")
			fmt.Printf("%-12s %s\n", t.Name, desc)
		}
		return nil
	}

	args := map[string]any{}
	for _, a := range kv {
		if k, v, ok := strings.Cut(a, ":="); ok && !strings.Contains(k, "=") {
			var j any
			if err := json.Unmarshal([]byte(v), &j); err != nil {
				return fmt.Errorf("%s: not valid JSON: %w", a, err)
			}
			args[k] = j
		} else if k, v, ok := strings.Cut(a, "="); ok {
			args[k] = v
		} else {
			return fmt.Errorf("%q: expected key=value or key:=json", a)
		}
	}
	if _, ok := args["share"]; !ok {
		if share == "" {
			return fmt.Errorf("no share link: pass --share or run this inside a `terminal-share share` shell")
		}
		args["share"] = share
	}

	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		return err
	}
	for _, c := range res.Content {
		if t, ok := c.(*mcp.TextContent); ok {
			fmt.Println(t.Text)
		}
	}
	if res.IsError {
		os.Exit(1)
	}
	return nil
}
