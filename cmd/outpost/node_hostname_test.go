package main

import "testing"

func TestFollowHostname(t *testing.T) {
	cases := []struct {
		name        string
		rec         NodeRec
		prev, next  string
		want        string
		wantRenamed bool
	}{
		{"host renamed", NodeRec{Name: "DESKTOP-OLD"}, "DESKTOP-OLD", "gamer", "gamer", true},
		{"case differs only in record", NodeRec{Name: "desktop-old"}, "DESKTOP-OLD", "gamer", "gamer", true},
		{"owner's own name kept", NodeRec{Name: "Big GPU box"}, "DESKTOP-OLD", "gamer", "Big GPU box", false},
		{"joined with --name kept", NodeRec{Name: "office"}, "DESKTOP-OLD", "DESKTOP-OLD", "office", false},
		{"same host", NodeRec{Name: "box"}, "box", "box", "box", false},
		{"no earlier hello", NodeRec{Name: "box"}, "", "other", "box", false},
		{"empty new host", NodeRec{Name: "box"}, "box", "", "box", false},
		{"empty name falls back already", NodeRec{}, "box", "other", "", false},
		{"built-in node", NodeRec{Name: "ctl (controller)", Local: true}, "ctl", "ctl2", "ctl2 (controller)", true},
		{"built-in node renamed by owner", NodeRec{Name: "brain", Local: true}, "ctl", "ctl2", "brain", false},
	}
	for _, tc := range cases {
		n := tc.rec
		_, _, ok := followHostname(&n, tc.prev, tc.next)
		if ok != tc.wantRenamed || n.Name != tc.want {
			t.Errorf("%s: got name %q renamed %v, want %q %v", tc.name, n.Name, ok, tc.want, tc.wantRenamed)
		}
	}
}
