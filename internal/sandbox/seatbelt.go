package sandbox

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// PrivateDirs are the directories whose contents Seatbelt hides from
// commands: the home directory and the per-user temporary directory.
func PrivateDirs() []string {
	var dirs []string
	if home, err := os.UserHomeDir(); err == nil {
		dirs = append(dirs, home)
	}
	tmp := os.TempDir()
	if runtime.GOOS == "darwin" {
		// The server may run without $TMPDIR (launchd); ask the system.
		if out, err := exec.Command("/usr/bin/getconf", "DARWIN_USER_TEMP_DIR").Output(); err == nil {
			if t := strings.TrimSpace(string(out)); t != "" {
				tmp = t
			}
		}
	}
	if tmp != "/tmp" && tmp != "/private/tmp" {
		dirs = append(dirs, tmp)
	}
	return dirs
}

// SeatbeltProfile builds the macOS sandbox profile for a command. It is plain
// string generation (no build tag) so it can be tested anywhere.
//
// In Seatbelt profiles the last matching rule wins, so the profile starts
// permissive and narrows down:
//
//   - writes: denied everywhere except the shared folder, the private
//     temporary directory and the configured write paths;
//   - reads of file contents: denied in the user's home and temp
//     directories, except the folder and configured paths. File metadata
//     stays readable, because realpath/getcwd and most tools stat every
//     directory on the way to the shared folder;
//   - network: outgoing connections only to the allowed TCP ports (or any
//     address when the network is open) and to the listed unix sockets.
func SeatbeltProfile(s Spec) string {
	var b strings.Builder
	b.WriteString("(version 1)\n(allow default)\n")

	b.WriteString("(deny file-write*)\n")
	b.WriteString(`(allow file-write* (literal "/dev/null") (literal "/dev/zero") (literal "/dev/tty") (literal "/dev/dtracehelper") (regex #"^/dev/fd/"))` + "\n")
	if f := filters(s.WritePaths); f != "" {
		b.WriteString("(allow file-write* " + f + ")\n")
	}

	if f := filters(s.DenyRead); f != "" {
		b.WriteString("(deny file-read-data file-read-xattr " + f + ")\n")
	}
	if f := filters(append(append([]string{}, s.ReadPaths...), s.WritePaths...)); f != "" {
		b.WriteString("(allow file-read* " + f + ")\n")
	}

	b.WriteString("(deny network-outbound)\n")
	if s.RestrictNetwork {
		for _, p := range s.ConnectPorts {
			fmt.Fprintf(&b, "(allow network-outbound (remote tcp \"*:%d\"))\n", p)
		}
	} else {
		b.WriteString("(allow network-outbound (remote ip \"*:*\"))\n")
	}
	// Name resolution goes through mDNSResponder's socket.
	seen := map[string]bool{}
	for _, p := range append([]string{"/private/var/run/mDNSResponder"}, s.UnixSockets...) {
		for _, v := range []string{filepath.Clean(p), resolve(p)} {
			if !seen[v] {
				seen[v] = true
				fmt.Fprintf(&b, "(allow network-outbound (remote unix-socket (path-literal %s)))\n", quote(v))
			}
		}
	}
	return b.String()
}

// filters turns paths into (subpath ...) filters, adding the symlink-resolved
// form (Seatbelt matches real paths: /tmp is /private/tmp on macOS).
func filters(paths []string) string {
	seen := map[string]bool{}
	var parts []string
	for _, p := range paths {
		if p == "" {
			continue
		}
		for _, v := range []string{filepath.Clean(p), resolve(p)} {
			if !seen[v] {
				seen[v] = true
				parts = append(parts, "(subpath "+quote(v)+")")
			}
		}
	}
	return strings.Join(parts, " ")
}

func resolve(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return filepath.Clean(p)
}

func quote(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}
