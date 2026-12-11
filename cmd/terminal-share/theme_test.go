package main

import (
	"regexp"
	"strings"
	"testing"
)

// tags makes highlighted text readable: <cmd>…</>, <flag>…</> etc.
func tags(s string) string {
	names := map[string]string{themeCommand: "cmd", themeFlag: "flag", themePlaceholder: "ph",
		themeLink: "link", themeComment: "comment", "1": "bold"}
	return regexp.MustCompile("\x1b\\[([0-9;]+)m").ReplaceAllStringFunc(s, func(m string) string {
		code := strings.TrimSuffix(strings.TrimPrefix(m, "\x1b["), "m")
		if code == "0" {
			return "</>"
		}
		return "<" + names[code] + ">"
	})
}

func TestHighlight(t *testing.T) {
	old := colour
	colour = true
	defer func() { colour = old }()
	for in, want := range map[string]string{
		"  terminal-share connect terminal-share://abc --url http://127.0.0.1:7700/mcp   # from this host": "  <cmd>terminal-share</> <cmd>connect</> <link>terminal-share://abc</> <flag>--url</> <link>http://127.0.0.1:7700/mcp</><comment>   # from this host</>",
		"  terminal-share attach [ID]   Reattach to a shared terminal (like screen -r).":                   "  <cmd>terminal-share</> <cmd>attach</> <ph>[ID]</>   Reattach to a shared terminal (like screen -r).",
		"Usage:": "<bold>Usage:</>",
		"terminal-share - shared terminals and folders":            "terminal-share - shared terminals and folders",
		"Keys are handled by terminal-share, so answers also work": "Keys are handled by terminal-share, so answers also work",
		"  <command>       typed into the shared terminal":         "  <ph><command></>       typed into the shared terminal",
		"  terminal-share connect LINK [--url URL]":                "  <cmd>terminal-share</> <cmd>connect</> <ph>LINK</> <ph>[--url URL]</>",
		"                     [--ttl 2h] [-d] [DIR]":               "                     <ph>[--ttl 2h]</> <ph>[-d]</> <ph>[DIR]</>",
		"  --config FILE   (any command) use the defaults":         "  <flag>--config</> <ph>FILE</>   (any command) use the defaults",
		"  topics     share-help <topic>: this share, approvals":   "  topics     <cmd>share-help</> <ph><topic></>: this share, approvals",
	} {
		if got := tags(highlight(in)); got != want {
			t.Errorf("highlight(%q)\n got: %s\nwant: %s", in, got, want)
		}
	}
	colour = false
	if got := highlight("terminal-share share"); got != "terminal-share share" {
		t.Errorf("no colour: %q", got)
	}
}
