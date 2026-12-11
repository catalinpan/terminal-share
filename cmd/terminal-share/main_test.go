package main

import (
	"flag"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/terminal-share/terminal-share/internal/config"
)

func TestTakeConfigFlag(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "my.toml")
	os.WriteFile(file, []byte(""), 0o644)
	t.Chdir(dir)
	for _, tc := range []struct{ in, out []string }{
		{[]string{"share", "--config", "my.toml", "-g", "git"}, []string{"share", "-g", "git"}},
		{[]string{"--config=my.toml", "status"}, []string{"status"}},
		{[]string{"share", "--", "--config"}, []string{"share", "--", "--config"}},
	} {
		t.Setenv(config.FileEnv, "")
		got, err := takeConfigFlag(tc.in)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, tc.out) {
			t.Errorf("%v: got %v, want %v", tc.in, got, tc.out)
		}
		if len(tc.in) > 0 && tc.in[1] != "--" && os.Getenv(config.FileEnv) != file {
			t.Errorf("%v: %s = %q, want %q", tc.in, config.FileEnv, os.Getenv(config.FileEnv), file)
		}
	}
	for _, bad := range [][]string{{"share", "--config"}, {"--config=missing.toml"}, {"--config", dir}} {
		if _, err := takeConfigFlag(bad); err == nil {
			t.Errorf("%v: expected an error", bad)
		}
	}
}

func TestParseFlags(t *testing.T) {
	for _, args := range [][]string{
		{"LINK", "--url", "U"},
		{"--url", "U", "LINK"},
		{"--url=U", "LINK"},
	} {
		fs := flag.NewFlagSet("t", flag.ContinueOnError)
		url := fs.String("url", "", "")
		parseFlags(fs, args)
		if *url != "U" || fs.NArg() != 1 || fs.Arg(0) != "LINK" {
			t.Errorf("%v: url=%q args=%v", args, *url, fs.Args())
		}
	}
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	v := fs.Bool("v", false, "")
	parseFlags(fs, []string{"a", "--", "-v", "b"})
	if *v || !reflect.DeepEqual(fs.Args(), []string{"a", "-v", "b"}) {
		t.Errorf("after --: v=%v args=%v", *v, fs.Args())
	}
}

func TestGroupNames(t *testing.T) {
	def := []string{"shell-base"}
	for flag, want := range map[string][]string{
		"":                    {"shell-base"},
		"debug":               {"debug"},
		"debug, containers":   {"debug", "containers"},
		"+debug":              {"shell-base", "debug"},
		"+debug,shell-base,,": {"shell-base", "debug"},
		"+":                   {"shell-base"},
		"debug,debug":         {"debug"},
	} {
		if got := groupNames(flag, def); !reflect.DeepEqual(got, want) {
			t.Errorf("groupNames(%q) = %v, want %v", flag, got, want)
		}
	}
	if !reflect.DeepEqual(def, []string{"shell-base"}) {
		t.Error("the default groups must not be modified")
	}
}
