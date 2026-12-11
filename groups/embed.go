// Package groups holds the ready-made permission groups that are built into
// terminal-share: one group per file (debug, admin, containers, kubernetes,
// terraform, toolchains, lint). They are always available by name
// (`terminal-share share -g debug`) and grant nothing until a share names
// them. Configuration files are read after them and may redefine them.
package groups

import (
	"embed"
	"io/fs"
	"sort"
)

//go:embed *.toml
var files embed.FS

// File is one built-in group file.
type File struct {
	Name string // e.g. "debug.toml"
	TOML string
}

// Files returns the built-in group files in name order.
func Files() []File {
	names, err := fs.Glob(files, "*.toml")
	if err != nil {
		panic(err) // the pattern is constant
	}
	sort.Strings(names)
	out := make([]File, 0, len(names))
	for _, n := range names {
		b, err := files.ReadFile(n)
		if err != nil {
			panic(err) // embedded at build time
		}
		out = append(out, File{Name: n, TOML: string(b)})
	}
	return out
}
