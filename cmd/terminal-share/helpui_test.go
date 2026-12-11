package main

import "testing"

func TestHelpMenu(t *testing.T) {
	m := &helpMenu{
		topics: []helpTopic{{title: "This share"}, {title: "Connect as a person"}, {title: "Approvals"}},
		bodies: []string{"person: terminal-share connect", "client", "y / n"},
	}
	m.key([]byte("\x1b[B"))
	if m.cur != 1 {
		t.Errorf("↓: cur = %d", m.cur)
	}
	m.key([]byte("\x1b[A"))
	m.key([]byte("\x1b[A"))
	if m.cur != 2 {
		t.Errorf("↑ wraps around: cur = %d", m.cur)
	}
	for _, c := range []struct {
		q    string
		want int
	}{{"pers", 1}, {"apv", 2}, {"1", 0}, {"connect", 1}, {"9", -1}, {"zzz", -1}} {
		if got := findTopic(m.topics, m.bodies, c.q); got != c.want {
			t.Errorf("findTopic(%q) = %d, want %d", c.q, got, c.want)
		}
	}
	m.key([]byte("pers"))
	if m.key([]byte("\r")) || m.cur != 1 {
		t.Errorf("name + Enter: cur = %d", m.cur)
	}
	m.key([]byte("zzz"))
	m.key([]byte("\r"))
	if m.note == "" || m.cur != 1 {
		t.Errorf("unknown name: note %q, cur %d", m.note, m.cur)
	}
	m.key([]byte("approvals\r")) // typed fast or pasted: one read
	if m.cur != 2 {
		t.Errorf("name + Enter in one read: cur = %d", m.cur)
	}
	if m.key([]byte("\x1b[B\x1b[B")) || m.cur != 1 {
		t.Errorf("two ↓ in one read: cur = %d", m.cur)
	}
	if !m.key([]byte("\r")) || !m.print {
		t.Error("Enter on an empty line prints the topic and closes")
	}
	if !m.key([]byte("\x1b")) || m.print {
		t.Error("Esc closes without printing")
	}
}
