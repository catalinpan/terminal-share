package daemon

import (
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

func TestPromptShell(t *testing.T) {
	argv, env := promptShell([]string{"/bin/bash"}, []string{"A=1"}, "⇄ shared")
	if len(argv) != 4 || argv[1] != "--rcfile" || !slices.Contains(env, "TERMINAL_SHARE_PROMPT=⇄ shared") {
		t.Errorf("bash: %v %v", argv, env)
	}
	argv, env = promptShell([]string{"/usr/bin/zsh"}, []string{"ZDOTDIR=/home/u/.config/zsh"}, "⇄ shared")
	if len(argv) != 1 || !slices.Contains(env, "TERMINAL_SHARE_USER_ZDOTDIR=/home/u/.config/zsh") ||
		slices.Contains(env, "ZDOTDIR=/home/u/.config/zsh") {
		t.Errorf("zsh: %v %v", argv, env)
	}
	if argv, env = promptShell([]string{"/usr/bin/fish"}, nil, "⇄ shared"); len(argv) != 1 || !slices.Contains(env, "TERMINAL_SHARE_PROMPT=⇄ shared") {
		t.Errorf("fish: %v %v", argv, env)
	}
	if argv, env = promptShell([]string{"/bin/bash"}, nil, ""); len(argv) != 1 || len(env) != 0 {
		t.Errorf("no marker: %v %v", argv, env)
	}

	// The bash script really marks the prompt, before the $.
	if _, err := exec.LookPath("bash"); err == nil {
		home := t.TempDir()
		os.WriteFile(home+"/.bashrc", []byte(`PS1='\u@\h:\w\$ '`+"\n"), 0o644)
		rc := home + "/rc"
		os.WriteFile(rc, []byte(bashrc), 0o644)
		cmd := exec.Command("bash", "--rcfile", rc, "-i", "-c", "__terminal_share_prompt; __terminal_share_prompt; printf %s \"$PS1\"")
		cmd.Env = []string{"HOME=" + home, "TERMINAL_SHARE_PROMPT=⇄ shared", "PATH=" + os.Getenv("PATH")}
		out, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		if got := string(out); !strings.HasSuffix(got, `⇄ shared\[\e[0m\]\$ `) || strings.Count(got, "⇄ shared") != 1 {
			t.Errorf("PS1 = %q", got)
		}
	}
}

func TestAtPromptIgnoresMarker(t *testing.T) {
	s := &Session{promptMarker: "⇄ shared"}
	for line, want := range map[string]bool{
		"user@host ~ %                          ⇄ shared": true, // zsh RPROMPT
		"user@host:~ ⇄ shared$ ":                          true, // bash
		"Password: ":                                      false,
		"user@host:~$ make test":                          false,
	} {
		if got := s.atPrompt(line); got != want {
			t.Errorf("atPrompt(%q) = %v", line, got)
		}
	}
}
