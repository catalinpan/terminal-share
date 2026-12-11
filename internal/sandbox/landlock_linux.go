//go:build linux

package sandbox

import (
	"errors"
	"fmt"
	"os"
	"syscall"

	"github.com/landlock-lsm/go-landlock/landlock"
	llsys "github.com/landlock-lsm/go-landlock/landlock/syscall"
)

// ABI returns the kernel's Landlock ABI version, or 0 if unavailable.
func ABI() int {
	v, err := llsys.LandlockGetABIVersion()
	if err != nil {
		return 0
	}
	return v
}

func Detect() Caps {
	abi := ABI()
	if abi < 1 {
		return Caps{Detail: "Landlock unavailable"}
	}
	return Caps{
		Mode:        "landlock",
		Network:     abi >= 4, // TCP connect rules
		UnixSockets: abi >= 9, // resolve-unix right
		Detail:      fmt.Sprintf("Landlock ABI %d", abi),
	}
}

func restrict(spec Spec) error {
	if ABI() < 1 {
		return errors.New("Landlock is not available in this kernel (needs Linux 5.13+ with Landlock enabled)")
	}
	var rules []landlock.Rule
	add := func(paths []string, write bool) {
		for _, p := range paths {
			fi, err := os.Stat(p)
			if err != nil {
				continue // missing or unreadable: nothing to grant
			}
			switch {
			case fi.IsDir() && write:
				rules = append(rules, landlock.RWDirs(p).WithRefer().IgnoreIfMissing())
			case fi.IsDir():
				rules = append(rules, landlock.RODirs(p).IgnoreIfMissing())
			case write:
				rules = append(rules, landlock.RWFiles(p).IgnoreIfMissing())
			default:
				rules = append(rules, landlock.ROFiles(p).IgnoreIfMissing())
			}
		}
	}
	add(spec.ReadPaths, false)
	add(spec.WritePaths, true)
	for _, s := range spec.UnixSockets {
		if fi, err := os.Stat(s); err == nil && fi.Mode()&os.ModeSocket != 0 {
			// Allows connecting to exactly this socket (kernels whose Landlock
			// predates this right do not restrict unix sockets at all).
			rules = append(rules, landlock.PathAccess(llsys.AccessFSResolveUnix, s).IgnoreIfMissing())
		}
	}
	// Handle every filesystem right and IPC scope the kernel knows about, so
	// anything not granted above is denied.
	args := []any{landlock.V11.HandledAccessFS, landlock.V11.Scoped}
	if spec.RestrictNetwork {
		args = append(args, landlock.AccessNetSet(llsys.AccessNetConnectTCP))
		for _, p := range spec.ConnectPorts {
			rules = append(rules, landlock.ConnectTCP(uint16(p)))
		}
	}
	cfg := landlock.MustConfig(args...).BestEffort()
	if err := cfg.Restrict(rules...); err != nil {
		return fmt.Errorf("landlock: %w", err)
	}
	return nil
}

func execProgram(prog string, argv []string) {
	err := syscall.Exec(prog, argv, os.Environ())
	if errors.Is(err, syscall.ENOENT) {
		fail(127, "%s: command not found", argv[0])
	}
	fail(126, "%s: %v", argv[0], err)
}
