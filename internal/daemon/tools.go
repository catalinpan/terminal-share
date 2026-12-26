package daemon

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/catalinpan/terminal-share/internal/policy"
	"github.com/catalinpan/terminal-share/internal/proto"
	"github.com/catalinpan/terminal-share/internal/sandbox"
	"github.com/catalinpan/terminal-share/internal/termhub"
)

const instructions = `terminal-share: access to a shared terminal and folder on another machine, granted by its owner through a link.

On receiving a link like terminal-share://abc123... (alone or with a request): call share_info with it first, then act on the request with these tools. Every tool takes the link as "share". Several links may be active at once.

Tools:
- run: sandboxed command in the shared folder, no shell. For project work (builds, tests, git, inspection). Only the granted command patterns are accepted.
- terminal_run: types one command line at the prompt of the shared terminal and returns its output. Runs wherever that terminal is, including an ssh session opened in it. Not sandboxed; usually requires the owner's approval, so type purposeful commands one at a time. Passwords and confirmation prompts are left to the owner.
- read_terminal: recent output of the shared terminal (commands, errors, ssh sessions) and whether it is at a prompt. Check it first when asked about something in the terminal.
- terminal_keys: ctrl-c, q or escape.
- read_file, write_file, edit_file, list_files, search: file access in the shared folder; preferred over cat/sed/echo.

Rules for run:
- No shell: pipes, redirects, ";", "&&", $VARS, $(...) and ~ are rejected. One command per call; stdout and stderr are returned separately. Unquoted *, ? and [...] expand against the shared folder.
- Paths are relative to the shared folder (absolute paths inside it also work). Nothing outside it is reachable.
- A refused command is reported to the owner with the permission group it needs; no workarounds.`

type shareArg struct {
	Share string `json:"share" jsonschema:"the terminal-share:// link"`
}

type shareInfoIn struct {
	shareArg
}

type runIn struct {
	shareArg
	Command        string   `json:"command,omitempty" jsonschema:"the command line, e.g. 'ls -la src'. Quoting works like a shell; shell operators do not"`
	Argv           []string `json:"argv,omitempty" jsonschema:"alternative to command: the exact argument list, no parsing or wildcard expansion"`
	Cwd            string   `json:"cwd,omitempty" jsonschema:"working directory relative to the shared folder (default: the shared folder)"`
	Stdin          string   `json:"stdin,omitempty" jsonschema:"text sent to the command's standard input"`
	TimeoutSeconds int      `json:"timeout_seconds,omitempty" jsonschema:"kill the command after this many seconds"`
}

type readIn struct {
	shareArg
	Path   string `json:"path" jsonschema:"file path relative to the shared folder"`
	Offset int    `json:"offset,omitempty" jsonschema:"first line to return, counting from 1"`
	Limit  int    `json:"limit,omitempty" jsonschema:"maximum number of lines (default 2000)"`
}

type writeIn struct {
	shareArg
	Path    string `json:"path" jsonschema:"file path relative to the shared folder; parent directories are created"`
	Content string `json:"content" jsonschema:"the complete new file content"`
}

type editIn struct {
	shareArg
	Path       string `json:"path" jsonschema:"file path relative to the shared folder"`
	OldText    string `json:"old_text" jsonschema:"exact text to replace; must occur exactly once unless replace_all is set"`
	NewText    string `json:"new_text" jsonschema:"replacement text"`
	ReplaceAll bool   `json:"replace_all,omitempty" jsonschema:"replace every occurrence"`
}

type listIn struct {
	shareArg
	Path       string `json:"path,omitempty" jsonschema:"directory relative to the shared folder (default: the shared folder)"`
	Recursive  bool   `json:"recursive,omitempty" jsonschema:"include subdirectories (.git is not descended into)"`
	MaxEntries int    `json:"max_entries,omitempty" jsonschema:"stop after this many entries (default 1000)"`
}

type searchIn struct {
	shareArg
	Pattern    string `json:"pattern" jsonschema:"Go/RE2 regular expression to look for in file contents"`
	Path       string `json:"path,omitempty" jsonschema:"directory or file to search (default: the shared folder)"`
	Glob       string `json:"glob,omitempty" jsonschema:"only files whose name matches, e.g. '*.go'; a pattern with / matches the relative path"`
	IgnoreCase bool   `json:"ignore_case,omitempty"`
	MaxResults int    `json:"max_results,omitempty" jsonschema:"stop after this many matching lines (default 200)"`
}

func (d *Daemon) newMCPServer() *mcp.Server {
	srv := mcp.NewServer(&mcp.Implementation{Name: "terminal-share", Version: d.version},
		&mcp.ServerOptions{Instructions: instructions})
	ro := &mcp.ToolAnnotations{ReadOnlyHint: true}
	mcp.AddTool(srv, &mcp.Tool{Name: "share_info", Annotations: ro,
		Description: "Call first, with the share link. Returns the shared folder, its access mode, the allowed commands and whether typing into the terminal is allowed."},
		d.toolShareInfo)
	mcp.AddTool(srv, &mcp.Tool{Name: "run",
		Description: "Run one allowed command in the shared folder, without a shell. Returns the exit code, stdout and stderr."},
		d.toolRun)
	mcp.AddTool(srv, &mcp.Tool{Name: "read_terminal", Annotations: ro,
		Description: "Returns the last lines the shared terminal displayed (commands and output, including ssh sessions) and whether it is at a prompt."},
		d.toolReadTerminal)
	mcp.AddTool(srv, &mcp.Tool{Name: "terminal_run",
		Description: "Types one command line at the prompt of the shared terminal (the owner's shell, or an ssh session open in it) and returns its output. Not sandboxed; usually requires the owner's approval. Prefer run for work in the shared folder."},
		d.toolTerminalRun)
	mcp.AddTool(srv, &mcp.Tool{Name: "terminal_keys",
		Description: "Send ctrl-c (interrupt), q (quit a pager) or escape to the shared terminal."},
		d.toolTerminalKeys)
	mcp.AddTool(srv, &mcp.Tool{Name: "read_file", Annotations: ro,
		Description: "Read a text file in the shared folder, with line numbers."},
		d.toolRead)
	mcp.AddTool(srv, &mcp.Tool{Name: "write_file",
		Description: "Create or overwrite a file in the shared folder."},
		d.toolWrite)
	mcp.AddTool(srv, &mcp.Tool{Name: "edit_file",
		Description: "Replace exact text in a file in the shared folder. Fails if the text is not found or is ambiguous, so re-read the file and retry."},
		d.toolEdit)
	mcp.AddTool(srv, &mcp.Tool{Name: "list_files", Annotations: ro,
		Description: "List a directory in the shared folder."},
		d.toolList)
	mcp.AddTool(srv, &mcp.Tool{Name: "search", Annotations: ro,
		Description: "Search file contents in the shared folder with a regular expression."},
		d.toolSearch)
	return srv
}

func text(s string) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: s}}}
}

func (d *Daemon) session(share string) (*Session, error) {
	s := d.lookup(ParseLink(share))
	if s == nil {
		return nil, errors.New("unknown or ended share link; a new link is needed (terminal-share share)")
	}
	return s, nil
}

func (d *Daemon) toolShareInfo(_ context.Context, req *mcp.CallToolRequest, in shareInfoIn) (*mcp.CallToolResult, any, error) {
	who := whoOf(req)
	s, err := d.session(in.Share)
	if err != nil {
		return nil, nil, err
	}
	d.emitSimple(s, who, "info", "share_info", nil, 0)
	var b strings.Builder
	fmt.Fprintf(&b, "Shared folder: %s\n", s.spec().Root)
	if s.spec().ReadOnly {
		b.WriteString("Access: read-only (write_file and edit_file are disabled; commands cannot change files)\n")
	} else {
		b.WriteString("Access: read-write\n")
	}
	if !s.Expires.IsZero() {
		fmt.Fprintf(&b, "Expires: %s (in %s)\n", s.Expires.Format(time.RFC3339), time.Until(s.Expires).Round(time.Minute))
	}
	if s.spec().SandboxMode == "landlock" {
		b.WriteString("Sandbox: commands write only inside the shared folder; HOME is an empty temporary directory\n")
	} else {
		b.WriteString("Sandbox: off\n")
	}
	b.WriteString("\nPermission groups:\n")
	for _, name := range s.spec().Groups {
		g := s.spec().GroupInfo[name]
		fmt.Fprintf(&b, "  %s: %s", name, g.Description)
		if g.ReachesOutside {
			b.WriteString(" (acts outside the folder)")
		}
		b.WriteString("\n")
	}
	b.WriteString("\nAllowed command patterns (prefix match; * = one argument; ... = any arguments; $ = nothing more):\n")
	for _, r := range s.policy().Allow {
		fmt.Fprintf(&b, "  %s\n", r.Source)
	}
	if len(s.askPolicy().Allow) > 0 {
		b.WriteString("\nAllowed after approval of each one (the call waits for the answer):\n")
		for _, r := range s.askPolicy().Allow {
			fmt.Fprintf(&b, "  %s\n", r.Source)
		}
	}
	if len(s.policy().Deny) > 0 {
		b.WriteString("\nAlways refused:\n")
		for _, r := range s.policy().Deny {
			fmt.Fprintf(&b, "  %s\n", r.Source)
		}
	}
	if s.spec().AutoApprove {
		b.WriteString("\nAuto-approve is on: commands that would need approval run without asking. Always refused rules still apply.\n")
	} else if s.spec().Ask {
		b.WriteString("\nOther commands: each requires approval (the call waits for the answer, up to " +
			s.spec().ApprovalTimeout.String() + "). Prefer the allowed commands.\n")
	}
	if s.spec().Network == "restricted" {
		if len(s.spec().ConnectPorts) > 0 {
			fmt.Fprintf(&b, "\nNetwork: commands may only connect to TCP ports %v.\n", s.spec().ConnectPorts)
		} else {
			b.WriteString("\nNetwork: commands cannot open network connections.\n")
		}
	}
	b.WriteString("\nrun: commands run without a shell, one per call, sandboxed to the folder. Use the file tools to read and edit files.\n")
	switch {
	case s.term() == nil:
		b.WriteString("\nNo shared terminal (this share was started with --watch): read_terminal and terminal_run are not available.\n")
	case s.spec().Control == "groups":
		b.WriteString("\nShared terminal: read_terminal shows it. terminal_run types into it (the owner's shell, not sandboxed): commands matching the allowed patterns run directly; others wait for approval.\n")
	case s.spec().Control == "ask":
		b.WriteString("\nShared terminal: read_terminal shows it. terminal_run types into it (the owner's shell, or an ssh session open there); each typed command waits for approval.\n")
	default:
		b.WriteString("\nShared terminal: read_terminal shows it. Typing into it is turned off for this share.\n")
	}
	return text(b.String()), nil, nil
}

func (d *Daemon) toolRun(ctx context.Context, req *mcp.CallToolRequest, in runIn) (*mcp.CallToolResult, any, error) {
	who := whoOf(req)
	s, err := d.session(in.Share)
	if err != nil {
		return nil, nil, err
	}
	cwdRel, err := s.rel(in.Cwd)
	if err != nil {
		return nil, nil, err
	}
	if fi, err := s.Root.Stat(cwdRel); err != nil || !fi.IsDir() {
		return nil, nil, fmt.Errorf("cwd %q is not a directory in the shared folder", in.Cwd)
	}
	cwdAbs := filepath.Join(s.spec().Root, cwdRel)

	var argv []string
	switch {
	case len(in.Argv) > 0:
		argv = in.Argv
	case strings.TrimSpace(in.Command) != "":
		words, err := policy.Split(in.Command)
		if err != nil {
			s.denied.Add(1)
			d.emitSimple(s, who, "denied", in.Command+"  ("+shortErr(err)+")", nil, 0)
			s.showDenied(who, in.Command, err.Error())
			return nil, nil, err
		}
		argv = s.expand(words, cwdRel)
	default:
		return nil, nil, errors.New("give either command or argv")
	}
	shown := strings.Join(argv, " ")
	policyErr := s.policy().Check(argv)
	var notAllowed *policy.NotAllowedError
	askable := s.spec().Ask || s.spec().AutoApprove || s.isApproved(argv) || s.askPolicy().Check(argv) == nil
	if policyErr != nil && !(errors.As(policyErr, &notAllowed) && askable) {
		s.denied.Add(1)
		d.emitSimple(s, who, "denied", shown, nil, 0)
		s.showDenied(who, shown, policyErr.Error())
		return nil, nil, policyErr
	}
	prog, err := s.lookPath(argv[0], cwdAbs)
	if err != nil {
		d.emitSimple(s, who, "error", shown+"  ("+err.Error()+")", nil, 0)
		s.showDenied(who, shown, err.Error())
		return nil, nil, err
	}
	if policyErr != nil && !s.isApproved(argv) {
		// Not covered by the groups: the user decides.
		answer, err := d.ask(ctx, s, who, argv, cwdRel)
		switch {
		case err != nil:
			s.denied.Add(1)
			return nil, nil, fmt.Errorf("%q is not in the granted permission groups and was not approved (%v)", shown, err)
		case answer == "deny":
			s.denied.Add(1)
			return nil, nil, fmt.Errorf("the owner declined %q; do not retry without asking", shown)
		case answer == "always":
			s.approve(argv)
		}
	}

	timeout := s.spec().Limits.Timeout.Duration
	if in.TimeoutSeconds > 0 {
		timeout = time.Duration(in.TimeoutSeconds) * time.Second
	}
	if timeout > s.spec().Limits.MaxTimeout.Duration {
		timeout = s.spec().Limits.MaxTimeout.Duration
	}
	s.commands.Add(1)
	// Stop the command when the share ends, as well as when the call is cancelled.
	runCtx, stop := context.WithCancel(ctx)
	defer stop()
	go func() {
		select {
		case <-s.ctx.Done():
			stop()
		case <-runCtx.Done():
		}
	}()
	sreq := sandbox.Request{
		Program: prog, Argv: argv, Dir: cwdAbs, Env: s.env(), Stdin: in.Stdin,
		Timeout: timeout, MaxBytes: s.spec().Limits.MaxOutputBytes, Spec: s.sandboxSpec(),
	}
	// In a shared terminal the command appears as if typed, output and all.
	var liveOut, liveErr *termhub.LineWriter
	if h := s.term(); h != nil {
		shownAt := shown
		if cwdRel != "." {
			shownAt = "cd " + cwdRel + " && " + shown
		}
		s.showRunStart(who, shownAt)
		liveOut, liveErr = h.NewLineWriters(s.spec().Limits.MaxOutputBytes, sgrDim+"│ "+sgrReset)
		sreq.LiveStdout, sreq.LiveStderr = liveOut, liveErr
	}
	res, err := sandbox.Run(runCtx, sreq)
	if liveOut != nil {
		liveOut.Close()
		liveErr.Close()
	}
	if err != nil {
		d.emitSimple(s, who, "error", shown+"  ("+err.Error()+")", nil, 0)
		s.show(sgrRed + "  ✗ " + clean(err.Error()) + sgrReset + "\n")
		return nil, nil, err
	}
	code := res.ExitCode
	d.emitSimple(s, who, "run", shown, &code, res.Duration)
	s.showRunEnd(res.ExitCode, res.Duration, res.TimedOut, timeout)

	var b strings.Builder
	fmt.Fprintf(&b, "exit code: %d (%.1fs)", res.ExitCode, res.Duration.Seconds())
	if res.TimedOut {
		fmt.Fprintf(&b, " - killed after the %s timeout", timeout)
	}
	b.WriteString("\n")
	section := func(name, out string, dropped int) {
		if out == "" && dropped == 0 {
			return
		}
		fmt.Fprintf(&b, "--- %s ---\n%s", name, out)
		if !strings.HasSuffix(out, "\n") {
			b.WriteString("\n")
		}
		if dropped > 0 {
			fmt.Fprintf(&b, "[%d more bytes not shown]\n", dropped)
		}
	}
	section("stdout", res.Stdout, res.StdoutTruncated)
	section("stderr", res.Stderr, res.StderrTruncated)
	r := text(b.String())
	r.IsError = res.ExitCode != 0
	return r, nil, nil
}

func shortErr(err error) string {
	var se *policy.ErrShellSyntax
	if errors.As(err, &se) {
		return se.What
	}
	return err.Error()
}

// expand performs wildcard expansion on unquoted glob words, relative to
// cwd and confined to the shared folder. Patterns with no match are kept
// as they are, like bash does by default.
func (s *Session) expand(words []policy.Word, cwdRel string) []string {
	argv := make([]string, 0, len(words))
	for i, w := range words {
		if i == 0 || !w.Glob {
			argv = append(argv, w.Text)
			continue
		}
		pat := w.Text
		abs := filepath.IsAbs(pat)
		var rootPat string
		if abs {
			r, err := filepath.Rel(s.spec().Root, pat)
			if err != nil || !filepath.IsLocal(r) {
				argv = append(argv, w.Text)
				continue
			}
			rootPat = r
		} else {
			rootPat = filepath.Join(cwdRel, pat)
			if !filepath.IsLocal(rootPat) {
				argv = append(argv, w.Text)
				continue
			}
		}
		matches, _ := fs.Glob(s.Root.FS(), filepath.ToSlash(rootPat))
		var keep []string
		for _, m := range matches {
			if !strings.HasPrefix(path.Base(m), ".") || strings.HasPrefix(path.Base(pat), ".") {
				keep = append(keep, m)
			}
		}
		if len(keep) == 0 {
			argv = append(argv, w.Text)
			continue
		}
		sort.Strings(keep)
		for _, m := range keep {
			if abs {
				argv = append(argv, filepath.Join(s.spec().Root, m))
			} else if r, err := filepath.Rel(cwdRel, m); err == nil {
				argv = append(argv, r)
			}
		}
	}
	return argv
}

func (d *Daemon) toolRead(_ context.Context, req *mcp.CallToolRequest, in readIn) (*mcp.CallToolResult, any, error) {
	who := whoOf(req)
	s, err := d.session(in.Share)
	if err != nil {
		return nil, nil, err
	}
	rel, err := s.rel(in.Path)
	if err != nil {
		return nil, nil, err
	}
	f, err := s.Root.Open(rel)
	if err != nil {
		return nil, nil, cleanFSErr(err, in.Path)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, nil, err
	}
	if fi.IsDir() {
		return nil, nil, fmt.Errorf("%s is a directory; use list_files", in.Path)
	}
	s.fileOps.Add(1)
	d.emitSimple(s, who, "read", rel, nil, 0)

	br := bufio.NewReaderSize(f, 64<<10)
	head, _ := br.Peek(8000)
	if bytes.IndexByte(head, 0) >= 0 {
		return text(fmt.Sprintf("%s is a binary file (%d bytes)", in.Path, fi.Size())), nil, nil
	}
	offset, limit := max(in.Offset, 1), in.Limit
	if limit <= 0 {
		limit = 2000
	}
	maxOut := s.spec().Limits.MaxOutputBytes
	var b strings.Builder
	n, shown, more := 0, 0, false
	for {
		line, err := br.ReadString('\n')
		if line == "" && err != nil {
			break
		}
		n++
		if n >= offset {
			if shown >= limit {
				more = true
				break
			}
			line = strings.TrimRight(line, "\r\n")
			if len(line) > 2000 {
				line = line[:2000] + " [line truncated]"
			}
			if b.Len()+len(line) > maxOut {
				more = true
				break
			}
			fmt.Fprintf(&b, "%6d\t%s\n", n, line)
			shown++
		}
		if err != nil {
			break
		}
	}
	if shown == 0 {
		if n == 0 {
			return text(fmt.Sprintf("%s is empty", in.Path)), nil, nil
		}
		return text(fmt.Sprintf("%s has %d lines; offset %d is past the end", in.Path, n, offset)), nil, nil
	}
	if more {
		fmt.Fprintf(&b, "[showing lines %d-%d; the file continues, read more with offset=%d]\n", offset, offset+shown-1, offset+shown)
	}
	return text(b.String()), nil, nil
}

func (d *Daemon) writable(s *Session) error {
	if s.spec().ReadOnly {
		return errors.New("this share is read-only")
	}
	return nil
}

func (d *Daemon) toolWrite(_ context.Context, req *mcp.CallToolRequest, in writeIn) (*mcp.CallToolResult, any, error) {
	who := whoOf(req)
	s, err := d.session(in.Share)
	if err != nil {
		return nil, nil, err
	}
	if err := d.writable(s); err != nil {
		return nil, nil, err
	}
	rel, err := s.rel(in.Path)
	if err != nil {
		return nil, nil, err
	}
	if rel == "." {
		return nil, nil, errors.New("path must name a file")
	}
	if len(in.Content) > s.spec().Limits.MaxFileBytes {
		return nil, nil, fmt.Errorf("content is %d bytes; the limit is %d", len(in.Content), s.spec().Limits.MaxFileBytes)
	}
	mode := os.FileMode(0o644)
	verb := "created"
	if fi, err := s.Root.Stat(rel); err == nil {
		if fi.IsDir() {
			return nil, nil, fmt.Errorf("%s is a directory", in.Path)
		}
		mode, verb = fi.Mode().Perm(), "replaced"
	}
	if dir := filepath.Dir(rel); dir != "." {
		if err := s.Root.MkdirAll(dir, 0o755); err != nil {
			return nil, nil, cleanFSErr(err, in.Path)
		}
	}
	if err := s.Root.WriteFile(rel, []byte(in.Content), mode); err != nil {
		return nil, nil, cleanFSErr(err, in.Path)
	}
	s.fileOps.Add(1)
	d.emitSimple(s, who, "write", fmt.Sprintf("%s (%s, %d bytes)", rel, verb, len(in.Content)), nil, 0)
	return text(fmt.Sprintf("%s %s (%d bytes)", verb, rel, len(in.Content))), nil, nil
}

func (d *Daemon) toolEdit(_ context.Context, req *mcp.CallToolRequest, in editIn) (*mcp.CallToolResult, any, error) {
	who := whoOf(req)
	s, err := d.session(in.Share)
	if err != nil {
		return nil, nil, err
	}
	if err := d.writable(s); err != nil {
		return nil, nil, err
	}
	rel, err := s.rel(in.Path)
	if err != nil {
		return nil, nil, err
	}
	if in.OldText == "" {
		return nil, nil, errors.New("old_text is empty; use write_file to create a file")
	}
	fi, err := s.Root.Stat(rel)
	if err != nil {
		return nil, nil, cleanFSErr(err, in.Path)
	}
	if fi.Size() > int64(s.spec().Limits.MaxFileBytes) {
		return nil, nil, fmt.Errorf("%s is %d bytes; the limit is %d", in.Path, fi.Size(), s.spec().Limits.MaxFileBytes)
	}
	data, err := s.Root.ReadFile(rel)
	if err != nil {
		return nil, nil, cleanFSErr(err, in.Path)
	}
	content := string(data)
	n := strings.Count(content, in.OldText)
	switch {
	case n == 0:
		return nil, nil, fmt.Errorf("old_text was not found in %s (it may have changed; read it again)", in.Path)
	case n > 1 && !in.ReplaceAll:
		return nil, nil, fmt.Errorf("old_text occurs %d times in %s; include more surrounding text or set replace_all", n, in.Path)
	}
	if in.ReplaceAll {
		content = strings.ReplaceAll(content, in.OldText, in.NewText)
	} else {
		content = strings.Replace(content, in.OldText, in.NewText, 1)
	}
	if err := s.Root.WriteFile(rel, []byte(content), fi.Mode().Perm()); err != nil {
		return nil, nil, cleanFSErr(err, in.Path)
	}
	s.fileOps.Add(1)
	d.emitSimple(s, who, "edit", fmt.Sprintf("%s (%d replacement(s))", rel, n), nil, 0)
	if !in.ReplaceAll {
		n = 1
	}
	return text(fmt.Sprintf("edited %s: %d replacement(s)", rel, n)), nil, nil
}

func (d *Daemon) toolList(_ context.Context, req *mcp.CallToolRequest, in listIn) (*mcp.CallToolResult, any, error) {
	who := whoOf(req)
	s, err := d.session(in.Share)
	if err != nil {
		return nil, nil, err
	}
	rel, err := s.rel(in.Path)
	if err != nil {
		return nil, nil, err
	}
	limit := in.MaxEntries
	if limit <= 0 {
		limit = 1000
	}
	fsys := s.Root.FS()
	start := filepath.ToSlash(rel)
	if fi, err := fs.Stat(fsys, start); err != nil {
		return nil, nil, cleanFSErr(err, in.Path)
	} else if !fi.IsDir() {
		return nil, nil, fmt.Errorf("%s is not a directory", in.Path)
	}
	s.fileOps.Add(1)
	d.emitSimple(s, who, "list", rel, nil, 0)
	var lines []string
	full := false
	err = fs.WalkDir(fsys, start, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			lines = append(lines, fmt.Sprintf("?  %s (%v)", p, err))
			return nil
		}
		if p == start {
			return nil
		}
		if len(lines) >= limit {
			full = true
			return fs.SkipAll
		}
		show := p
		if start != "." {
			show = strings.TrimPrefix(p, start+"/")
		}
		switch {
		case e.IsDir():
			lines = append(lines, fmt.Sprintf("d         %s/", show))
			if !in.Recursive || e.Name() == ".git" {
				return fs.SkipDir
			}
		case e.Type()&fs.ModeSymlink != 0:
			target, _ := s.Root.Readlink(p)
			lines = append(lines, fmt.Sprintf("l         %s -> %s", show, target))
		default:
			var size int64
			if fi, err := e.Info(); err == nil {
				size = fi.Size()
			}
			lines = append(lines, fmt.Sprintf("f %7s %s", humanSize(size), show))
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	out := strings.Join(lines, "\n")
	if len(lines) == 0 {
		out = "(empty directory)"
	}
	if full {
		out += fmt.Sprintf("\n[stopped after %d entries; list a subdirectory or raise max_entries]", limit)
	}
	return text(out + "\n"), nil, nil
}

func humanSize(n int64) string {
	switch {
	case n < 1024:
		return fmt.Sprintf("%dB", n)
	case n < 1<<20:
		return fmt.Sprintf("%.1fK", float64(n)/1024)
	case n < 1<<30:
		return fmt.Sprintf("%.1fM", float64(n)/(1<<20))
	default:
		return fmt.Sprintf("%.1fG", float64(n)/(1<<30))
	}
}

func (d *Daemon) toolSearch(_ context.Context, req *mcp.CallToolRequest, in searchIn) (*mcp.CallToolResult, any, error) {
	who := whoOf(req)
	s, err := d.session(in.Share)
	if err != nil {
		return nil, nil, err
	}
	pat := in.Pattern
	if in.IgnoreCase {
		pat = "(?i)" + pat
	}
	re, err := regexp.Compile(pat)
	if err != nil {
		return nil, nil, fmt.Errorf("invalid pattern: %w", err)
	}
	rel, err := s.rel(in.Path)
	if err != nil {
		return nil, nil, err
	}
	limit := in.MaxResults
	if limit <= 0 {
		limit = 200
	}
	s.fileOps.Add(1)
	d.emitSimple(s, who, "search", fmt.Sprintf("%q in %s", in.Pattern, rel), nil, 0)
	fsys := s.Root.FS()
	var out strings.Builder
	count, files := 0, 0
	maxFile := int64(s.spec().Limits.MaxFileBytes)
	err = fs.WalkDir(fsys, filepath.ToSlash(rel), func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if e.IsDir() {
			if e.Name() == ".git" || e.Name() == "node_modules" {
				return fs.SkipDir
			}
			return nil
		}
		if !e.Type().IsRegular() {
			return nil
		}
		if in.Glob != "" {
			target := e.Name()
			if strings.Contains(in.Glob, "/") {
				target = p
			}
			if ok, _ := path.Match(in.Glob, target); !ok {
				return nil
			}
		}
		if fi, err := e.Info(); err != nil || fi.Size() > maxFile {
			return nil
		}
		data, err := fs.ReadFile(fsys, p)
		if err != nil || bytes.IndexByte(data[:min(len(data), 8000)], 0) >= 0 {
			return nil
		}
		files++
		sc := bufio.NewScanner(bytes.NewReader(data))
		sc.Buffer(make([]byte, 64<<10), len(data)+1)
		ln := 0
		for sc.Scan() {
			ln++
			line := sc.Text()
			if !re.MatchString(line) {
				continue
			}
			if len(line) > 300 {
				line = line[:300] + "…"
			}
			if !utf8.ValidString(line) {
				line = strings.ToValidUTF8(line, "?")
			}
			fmt.Fprintf(&out, "%s:%d: %s\n", p, ln, line)
			count++
			if count >= limit {
				return fs.SkipAll
			}
		}
		return nil
	})
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, nil, err
	}
	if count == 0 {
		return text(fmt.Sprintf("no matches (searched %d files; .git and node_modules are skipped)", files)), nil, nil
	}
	if count >= limit {
		fmt.Fprintf(&out, "[stopped after %d matches; narrow the search or raise max_results]\n", limit)
	}
	return text(out.String()), nil, nil
}

// cleanFSErr turns os.Root errors into messages that do not leak host paths.
func cleanFSErr(err error, p string) error {
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("%s does not exist", p)
	case errors.Is(err, fs.ErrPermission):
		return fmt.Errorf("%s: permission denied", p)
	case strings.Contains(err.Error(), "escapes from parent"), strings.Contains(err.Error(), "path escapes"):
		return fmt.Errorf("%s points outside the shared folder", p)
	}
	return err
}

// whoOf tells an agent (🤖) from a person using terminal-share connect (👤),
// for the shared terminal's display. It is a label only, not a permission.
func whoOf(req *mcp.CallToolRequest) string {
	if req != nil && req.Session != nil {
		if p := req.Session.InitializeParams(); p != nil && p.ClientInfo != nil && p.ClientInfo.Name == proto.ConnectClientName {
			return "👤"
		}
	}
	return "🤖"
}
