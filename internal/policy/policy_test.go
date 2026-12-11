package policy

import (
	"errors"
	"reflect"
	"testing"
)

func texts(ws []Word) []string {
	var out []string
	for _, w := range ws {
		out = append(out, w.Text)
	}
	return out
}

func TestSplit(t *testing.T) {
	cases := []struct {
		in   string
		want []string
	}{
		{"ls -la", []string{"ls", "-la"}},
		{`grep -rn 'a b|c' src`, []string{"grep", "-rn", "a b|c", "src"}},
		{`echo "say \"hi\""`, []string{"echo", `say "hi"`}},
		{`echo a\ b`, []string{"echo", "a b"}},
		{`echo ''`, []string{"echo", ""}},
		{`curl -H 'Authorization: x' https://e.com/?a=1&b=2'`, nil},
	}
	for _, c := range cases {
		got, err := Split(c.in)
		if c.want == nil {
			if err == nil {
				t.Errorf("Split(%q) = %v, want error", c.in, texts(got))
			}
			continue
		}
		if err != nil {
			t.Errorf("Split(%q): %v", c.in, err)
			continue
		}
		if !reflect.DeepEqual(texts(got), c.want) {
			t.Errorf("Split(%q) = %q, want %q", c.in, texts(got), c.want)
		}
	}
}

func TestSplitRejectsShell(t *testing.T) {
	for _, in := range []string{
		"ls | grep x", "ls; rm -rf /", "ls && pwd", "cat $HOME/.ssh/id", "echo `id`",
		"echo $(id)", "ls > out", "ls 2>&1", `echo "$HOME"`, "cat ~/.bashrc", "FOO=1 ls",
		"ls\nrm x",
	} {
		_, err := Split(in)
		var se *ErrShellSyntax
		if !errors.As(err, &se) {
			t.Errorf("Split(%q) err = %v, want ErrShellSyntax", in, err)
		}
	}
}

func TestSplitGlob(t *testing.T) {
	ws, err := Split(`ls *.go 'x*' "y*" z\*`)
	if err != nil {
		t.Fatal(err)
	}
	got := []bool{ws[1].Glob, ws[2].Glob, ws[3].Glob, ws[4].Glob}
	if !reflect.DeepEqual(got, []bool{true, false, false, false}) {
		t.Errorf("glob flags = %v", got)
	}
}

func TestPolicy(t *testing.T) {
	p, err := Compile(
		[]string{"ls", "docker ps", "git log $", "npm run *", "docker compose up", "./build.sh", "find"},
		[]string{"find ... -exec", "docker ... --privileged"},
	)
	if err != nil {
		t.Fatal(err)
	}
	allowed := [][]string{
		{"ls"}, {"ls", "-la", "/x"}, {"docker", "ps"}, {"docker", "ps", "-a"},
		{"git", "log"}, {"npm", "run", "test"}, {"npm", "run", "test", "--", "-x"},
		{"docker", "compose", "up", "-d"}, {"./build.sh"}, {"find", ".", "-name", "*.go"},
	}
	denied := [][]string{
		{"rm", "-rf", "x"}, {"docker", "run", "x"}, {"docker"}, {"git", "log", "-p"},
		{"npm", "run"}, {"npm", "install"}, {"/bin/ls"}, {"lsx"},
		{"find", ".", "-exec", "rm", "{}", ";"}, {"docker", "compose", "up", "--privileged"},
		{"build.sh"},
	}
	for _, a := range allowed {
		if err := p.Check(a); err != nil {
			t.Errorf("Check(%q) = %v, want allowed", a, err)
		}
	}
	for _, d := range denied {
		if err := p.Check(d); err == nil {
			t.Errorf("Check(%q) allowed, want denied", d)
		}
	}
}

func TestTokenGlob(t *testing.T) {
	if !tokenMatches("--out=*", "--out=a/b/c") {
		t.Error("--out=* should match across /")
	}
	if !tokenMatches("-H*", "-Htcp://x") {
		t.Error("-H* should match")
	}
	if tokenMatches("-H*", "--host") {
		t.Error("-H* should not match --host")
	}
	// Option clusters: an escaped '-' in a negated class.
	for tok, want := range map[string]bool{"-ro": true, "-sSLo": true, "-o": false, "--output": false} {
		if got := tokenMatches(`-[^\-]*o*`, tok); got != want {
			t.Errorf("-[^\\-]*o* vs %q = %v, want %v", tok, got, want)
		}
	}
}

func TestParseRuleErrors(t *testing.T) {
	// "-[^-]*o*": an unescaped '-' in [...] is malformed and would never match.
	for _, s := range []string{"", "$", "* x", "... ls", "sort ... -[^-]*o*", "x [", "x a["} {
		if _, err := ParseRule(s); err == nil {
			t.Errorf("ParseRule(%q) should fail", s)
		}
	}
}

func TestTypedErrors(t *testing.T) {
	p, _ := Compile([]string{"git status"}, []string{"git ... --exec*"})
	var de *DeniedError
	if err := p.Check([]string{"git", "status", "--exec=x"}); !errors.As(err, &de) {
		t.Errorf("want DeniedError, got %v", err)
	}
	var na *NotAllowedError
	if err := p.Check([]string{"rm", "x"}); !errors.As(err, &na) {
		t.Errorf("want NotAllowedError, got %v", err)
	}
}
