//go:build darwin

package sandbox

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestSeatbeltShareInPrivateDir runs real commands under sandbox-exec with the
// profile a share gets: the user's home and temp directories hidden, the
// shared folder (here inside the temp directory, like a share under ~) opened
// again. On failure it prints the profile and the kernel's sandbox log, which
// names the rule that denied the operation.
func TestSeatbeltShareInPrivateDir(t *testing.T) {
	if Detect().Mode != "seatbelt" {
		t.Skip("sandbox-exec not available")
	}
	base, err := filepath.EvalSymlinks(t.TempDir()) // under $TMPDIR, which DenyRead hides
	if err != nil {
		t.Fatal(err)
	}
	shared := filepath.Join(base, "shared")
	if err := os.Mkdir(shared, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(shared, "in.txt"), []byte("inside\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "out.txt"), []byte("outside\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	spec := Spec{Mode: "seatbelt", DenyRead: PrivateDirs(), WritePaths: []string{shared}}

	run := func(argv ...string) *Result {
		t.Helper()
		res, err := Run(context.Background(), Request{
			Program: argv[0], Argv: argv, Dir: shared,
			Env:     []string{"PATH=/usr/bin:/bin"},
			Timeout: 10 * time.Second, MaxBytes: 1 << 16, Spec: spec,
		})
		if err != nil {
			t.Fatalf("%v: %v", argv, err)
		}
		return res
	}
	failed := false
	expect := func(ok bool, argv ...string) {
		t.Helper()
		res := run(argv...)
		if (res.ExitCode == 0) != ok {
			failed = true
			t.Errorf("%v: exit %d, want success=%v; stdout %q, stderr %q", argv, res.ExitCode, ok, res.Stdout, res.Stderr)
		}
	}

	expect(true, "/bin/ls", ".")
	expect(true, "/bin/cat", "in.txt")
	expect(true, "/bin/cat", filepath.Join(shared, "in.txt"))
	expect(true, "/usr/bin/touch", "new.txt")
	expect(false, "/bin/cat", "../out.txt")
	expect(false, "/usr/bin/touch", "../new.txt")

	if failed {
		t.Logf("private dirs: %q", spec.DenyRead)
		t.Logf("profile:\n%s", SeatbeltProfile(spec))
		t.Logf("sandbox log:\n%s", sandboxLog())
	}
}

// sandboxLog returns the last sandbox denials from the unified log.
func sandboxLog() string {
	out, err := exec.Command("/usr/bin/log", "show", "--last", "2m", "--style", "compact",
		"--predicate", `sender == "Sandbox" OR eventMessage CONTAINS "deny("`).CombinedOutput()
	if err != nil {
		return "log show: " + err.Error() + "\n" + string(out)
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) > 40 {
		lines = lines[len(lines)-40:]
	}
	return strings.Join(lines, "\n")
}
