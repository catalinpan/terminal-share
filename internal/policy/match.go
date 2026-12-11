package policy

import (
	"fmt"
	"path"
	"strings"
)

// Rule is a parsed allow or deny pattern.
//
//	"ls"            ls with any arguments
//	"docker ps"     docker ps [anything]
//	"git log $"     exactly `git log`
//	"npm run *"     * matches exactly one argument; "--out=*" is a glob
//	"find ... -exec"  "..." matches any number of arguments
type Rule struct {
	Source string
	Tokens []string // tokens[0] is the program
	Exact  bool     // ended in "$"
}

func ParseRule(s string) (Rule, error) {
	f := strings.Fields(s)
	if len(f) == 0 {
		return Rule{}, fmt.Errorf("empty rule")
	}
	r := Rule{Source: s}
	if f[len(f)-1] == "$" {
		r.Exact = true
		f = f[:len(f)-1]
		if len(f) == 0 {
			return Rule{}, fmt.Errorf("rule %q: no program", s)
		}
	}
	if f[0] == "..." || strings.ContainsAny(f[0], "*?[") {
		return Rule{}, fmt.Errorf("rule %q: the program name must be literal", s)
	}
	// A malformed glob would never match: an allow rule would quietly do
	// nothing and a deny rule would quietly let everything through.
	for _, tok := range f[1:] {
		if strings.ContainsAny(tok, "*?[") && tok != "..." {
			if _, err := path.Match(strings.ReplaceAll(tok, "/", "\x00"), ""); err != nil {
				return Rule{}, fmt.Errorf("rule %q: bad pattern %q (a literal '-' or ']' in [...] needs a backslash, e.g. [^\\-])", s, tok)
			}
		}
	}
	r.Tokens = f
	return r, nil
}

// Matches reports whether argv is covered by the rule. Allow and deny rules
// both match a prefix of the arguments unless the rule ends in "$".
func (r Rule) Matches(argv []string) bool {
	if len(argv) == 0 || !programMatches(r.Tokens[0], argv[0]) {
		return false
	}
	return matchArgs(r.Tokens[1:], argv[1:], r.Exact)
}

func programMatches(rule, prog string) bool {
	if strings.Contains(rule, "/") {
		// "./build.sh" names a file; a bare "build.sh" would be looked up in
		// PATH and could be a different program.
		return strings.Contains(prog, "/") && path.Clean(rule) == path.Clean(prog)
	}
	return rule == prog
}

func matchArgs(pat, args []string, exact bool) bool {
	if len(pat) == 0 {
		return !exact || len(args) == 0
	}
	if pat[0] == "..." {
		for i := 0; i <= len(args); i++ {
			if matchArgs(pat[1:], args[i:], exact) {
				return true
			}
		}
		return false
	}
	if len(args) == 0 || !tokenMatches(pat[0], args[0]) {
		return false
	}
	return matchArgs(pat[1:], args[1:], exact)
}

// tokenMatches is a glob match where * also crosses '/'.
func tokenMatches(pat, s string) bool {
	if !strings.ContainsAny(pat, "*?[") {
		return pat == s
	}
	if pat == "*" {
		return true
	}
	// path.Match treats '/' specially; replace it in both so * spans it.
	const sep = "\x00"
	ok, err := path.Match(strings.ReplaceAll(pat, "/", sep), strings.ReplaceAll(s, "/", sep))
	return err == nil && ok
}

// Policy is a compiled set of allow and deny rules.
type Policy struct {
	Allow []Rule
	Deny  []Rule
}

func Compile(allow, deny []string) (*Policy, error) {
	p := &Policy{}
	for _, s := range allow {
		r, err := ParseRule(s)
		if err != nil {
			return nil, fmt.Errorf("allow: %w", err)
		}
		p.Allow = append(p.Allow, r)
	}
	for _, s := range deny {
		r, err := ParseRule(s)
		if err != nil {
			return nil, fmt.Errorf("deny: %w", err)
		}
		p.Deny = append(p.Deny, r)
	}
	return p, nil
}

// DeniedError: a deny rule matched. Final; not even an approval overrides it.
type DeniedError struct{ Rule string }

func (e *DeniedError) Error() string { return fmt.Sprintf("denied by rule %q", e.Rule) }

// NotAllowedError: no allow rule matched. The user may approve it.
type NotAllowedError struct{ Command string }

func (e *NotAllowedError) Error() string {
	return fmt.Sprintf("%q is not allowed by the granted permission groups (call share_info for the list)", e.Command)
}

// Check returns nil if argv may run, or a *DeniedError / *NotAllowedError.
func (p *Policy) Check(argv []string) error {
	if err := p.CheckDeny(argv); err != nil {
		return err
	}
	for _, r := range p.Allow {
		if r.Matches(argv) {
			return nil
		}
	}
	return &NotAllowedError{Command: strings.Join(argv, " ")}
}

// CheckDeny reports only deny-rule matches.
func (p *Policy) CheckDeny(argv []string) error {
	for _, r := range p.Deny {
		if r.Matches(argv) {
			return &DeniedError{Rule: r.Source}
		}
	}
	return nil
}
