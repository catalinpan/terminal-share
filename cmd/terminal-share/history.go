package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/terminal-share/terminal-share/internal/proto"
	"github.com/terminal-share/terminal-share/internal/termhub"
)

type transcript struct {
	meta proto.TranscriptMeta
	log  string
	size int64
}

func transcripts() ([]transcript, error) {
	metas, err := filepath.Glob(filepath.Join(proto.TranscriptDir(), "*.json"))
	if err != nil {
		return nil, err
	}
	var out []transcript
	for _, m := range metas {
		b, err := os.ReadFile(m)
		if err != nil {
			continue
		}
		var t transcript
		if json.Unmarshal(b, &t.meta) != nil {
			continue
		}
		t.log = strings.TrimSuffix(m, ".json") + ".log"
		if fi, err := os.Stat(t.log); err == nil {
			t.size = fi.Size()
		}
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].meta.Created.After(out[j].meta.Created) })
	return out, nil
}

// cmdHistory lists the saved transcripts of shared terminals, or prints one.
func cmdHistory(args []string) error {
	fs := flag.NewFlagSet("history", flag.ExitOnError)
	plain := fs.Bool("plain", false, "plain text: no colours, with the terminal's line edits applied (for grep or a file)")
	follow := fs.Bool("f", false, "keep printing as the session goes on, like tail -f")
	fs.BoolVar(follow, "follow", false, "same as -f")
	limit := fs.Int("n", 20, "how many sessions to list")
	parseFlags(fs, args)
	ts, err := transcripts()
	if err != nil {
		return err
	}
	if fs.NArg() == 0 {
		if len(ts) == 0 {
			fmt.Println("No saved sessions yet. Every `terminal-share share` terminal is recorded in", proto.TranscriptDir())
			return nil
		}
		fmt.Println(bold("Saved sessions") + dim(" (newest first; show one with: terminal-share history ID)"))
		for i, t := range ts {
			if i == *limit {
				fmt.Printf(dim("  … %d more (-n %d)\n"), len(ts)-i, len(ts))
				break
			}
			state := green("running")
			if !t.meta.Ended.IsZero() {
				state = dim("ended " + t.meta.Ended.Local().Format("15:04"))
			}
			fmt.Printf("  %s  %s  %-12s %7s  %s\n", bold(t.meta.ID), t.meta.Created.Local().Format("2006-01-02 15:04"),
				state, humanSize(t.size), t.meta.Root)
		}
		return nil
	}
	id := fs.Arg(0)
	var match []transcript
	for _, t := range ts {
		if strings.HasPrefix(t.meta.ID, id) {
			match = append(match, t)
		}
	}
	switch {
	case len(match) == 0:
		return fmt.Errorf("no saved session %q (see `terminal-share history`)", id)
	case len(match) > 1 && match[0].meta.ID != id:
		return fmt.Errorf("%q matches several sessions; use more of the id", id)
	}
	t := match[0] // the newest, if an id was reused
	if *follow {
		return followTranscript(t, *plain)
	}
	f, err := os.Open(t.log)
	if err != nil {
		return err
	}
	defer f.Close()
	var r io.Reader = f
	if *plain {
		pr, pw := io.Pipe()
		go func() { pw.CloseWithError(termhub.RenderPlain(f, pw)) }()
		r = pr
	}
	if isTerminal(os.Stdout) {
		if less, err := exec.LookPath("less"); err == nil {
			cmd := exec.Command(less, "-R", "+G") // start at the end, like a terminal
			cmd.Stdin, cmd.Stdout, cmd.Stderr = r, os.Stdout, os.Stderr
			return cmd.Run()
		}
	}
	_, err = io.Copy(os.Stdout, r)
	return err
}

// followTranscript prints a transcript and then what is added to it, until
// the session ends.
func followTranscript(t transcript, plain bool) error {
	f, err := os.Open(t.log)
	if err != nil {
		return err
	}
	defer f.Close()
	var out io.Writer = os.Stdout
	var pw *io.PipeWriter
	if plain {
		var pr *io.PipeReader
		pr, pw = io.Pipe()
		done := make(chan struct{})
		go func() {
			_ = termhub.RenderPlain(pr, os.Stdout)
			close(done)
		}()
		defer func() { pw.Close(); <-done }()
		out = pw
	}
	metaPath := strings.TrimSuffix(t.log, ".log") + ".json"
	buf := make([]byte, 32<<10)
	for {
		n, err := f.Read(buf)
		if n > 0 {
			if _, werr := out.Write(buf[:n]); werr != nil {
				return werr
			}
			continue
		}
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		var m proto.TranscriptMeta
		if b, err := os.ReadFile(metaPath); err == nil && json.Unmarshal(b, &m) == nil && !m.Ended.IsZero() {
			// Ended: print whatever was written last, then stop.
			_, _ = io.Copy(out, f)
			return nil
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func humanSize(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1fM", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1fK", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%dB", n)
}
