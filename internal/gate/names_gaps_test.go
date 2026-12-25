package gate

import (
	"bytes"
	"net/netip"
	"slices"
	"strings"
	"testing"
)

// The reply to a question about a listed name, byte for byte, and the longest names that are still answered.
func TestTheReplyToAQuestion(t *testing.T) {
	g := New(nil, Options{})
	addrs := map[string]netip.Addr{"api.example.com": ip("127.1.0.1")}
	q := query("api.example.com", 1)
	want := slices.Clone(q)
	want[2], want[3], want[7] = 0x85, 0x80, 1
	want = append(want, 0xC0, 12, 0, 1, 0, 1, 0, 0, 0, 60, 0, 4, 127, 1, 0, 1)
	if got := g.answer(q, addrs); !bytes.Equal(got, want) {
		t.Errorf("got  %x\nwant %x", got, want)
	}
	for what, change := range map[string]func(q []byte){
		"a reply":               func(q []byte) { q[2] |= 0x80 },
		"another operation":     func(q []byte) { q[2] |= 0x10 },
		"two questions":         func(q []byte) { q[5] = 2 },
		"no question":           func(q []byte) { q[5] = 0 },
		"with an answer inside": func(q []byte) { q[7] = 1 },
	} {
		q := query("api.example.com", 1)
		if change(q); g.answer(q, addrs) != nil {
			t.Errorf("%s was answered", what)
		}
	}
	other := query("api.example.com", 1)
	other[len(other)-1] = 3 // of another class of networks: the name exists and has no address there
	if r := g.answer(other, addrs); r == nil || r[3]&15 != 0 || r[7] != 0 {
		t.Errorf("another class: %x", r)
	}
	label := strings.Repeat("a", 63)
	long := strings.Join([]string{label, label, label, strings.Repeat("b", 61)}, ".") // 253 characters, the most a name can have
	if g.answer(query(long, 1), addrs) == nil || !slices.Contains(g.Blocked(), long) {
		t.Error("the longest name was not answered and noted")
	}
	if g.answer(query(long+"b", 1), addrs) != nil {
		t.Error("a name that is too long was answered")
	}
	if g.answer(query(label+"a.example", 1), addrs) != nil {
		t.Error("a part of 64 characters was answered")
	}
	was := len(g.Blocked())
	g.block("")
	g.block(".")
	g.block(strings.Repeat("a", 254))
	g.block(strings.ToUpper(long) + ".")
	if len(g.Blocked()) != was {
		t.Errorf("noted: %q", g.Blocked()[was:])
	}
}
