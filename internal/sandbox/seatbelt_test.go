package sandbox

import (
	"strings"
	"testing"
)

func TestSeatbeltProfile(t *testing.T) {
	p := SeatbeltProfile(Spec{
		Mode:            "seatbelt",
		WritePaths:      []string{"/work/proj", "/tmp/ts session"},
		ReadPaths:       []string{"/Users/me/.gitconfig"},
		DenyRead:        []string{"/Users/me"},
		UnixSockets:     []string{"/var/run/docker.sock"},
		RestrictNetwork: true,
		ConnectPorts:    []int{443},
	})
	order := []string{
		"(version 1)",
		"(allow default)",
		"(deny file-write*)",
		`(allow file-write* (subpath "/work/proj") (subpath "/tmp/ts session")`,
		`(deny file-read-data file-read-xattr (subpath "/Users/me"))`,
		`(allow file-read-data file-read-xattr (subpath "/Users/me/.gitconfig") (subpath "/work/proj")`,
		"(deny network-outbound)",
		`(allow network-outbound (remote tcp "*:443"))`,
		`(remote unix-socket (path-literal "/private/var/run/mDNSResponder"))`,
		`(remote unix-socket (path-literal "/var/run/docker.sock"))`,
	}
	last := -1
	for _, want := range order {
		i := strings.Index(p, want)
		if i < 0 {
			t.Fatalf("profile lacks %q:\n%s", want, p)
		}
		if i < last {
			t.Errorf("%q is out of order (later rules must override earlier ones):\n%s", want, p)
		}
		last = i
	}
	if strings.Contains(p, `"*:*"`) {
		t.Error("restricted network must not allow every address")
	}
	open := SeatbeltProfile(Spec{Mode: "seatbelt"})
	if !strings.Contains(open, `(allow network-outbound (remote ip "*:*"))`) {
		t.Errorf("open network profile:\n%s", open)
	}
	if q := quote(`a"b\c`); q != `"a\"b\\c"` {
		t.Errorf("quote = %s", q)
	}
}
