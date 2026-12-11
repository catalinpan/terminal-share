//go:build darwin

package sandbox

import (
	"errors"
	"os"
)

func Detect() Caps {
	if fi, err := os.Stat(sandboxExec); err != nil || fi.IsDir() {
		return Caps{Detail: "sandbox-exec not found"}
	}
	return Caps{Mode: "seatbelt", Network: true, UnixSockets: true, Detail: "Seatbelt (sandbox-exec)"}
}

// The Landlock helper is never used on macOS.
func restrict(Spec) error { return errors.New("the Landlock helper only runs on Linux") }

func execProgram(string, []string) {}
