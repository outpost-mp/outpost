package main

import (
	"strings"
	"testing"
	"time"
)

func TestControllerHostFromURL(t *testing.T) {
	for in, want := range map[string]string{
		"https://192.0.2.10:8443": "192.0.2.10",
		"https://example.local":   "example.local",
		"":                        "",
		"::bad":                   "",
	} {
		if got := controllerHostFromURL(in); got != want {
			t.Errorf("controllerHostFromURL(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestBuildNotes(t *testing.T) {
	builds := map[string]string{"a": "b6789", "b": "b6789", "c": "b6700"}
	got := buildNotes(builds, "")
	if len(got) != 1 || got["c"] == "" {
		t.Fatalf("majority: %v", got)
	}
	if got := buildNotes(builds, "b6700"); len(got) != 2 || got["c"] != "" {
		t.Fatalf("pinned: %v", got)
	}
	if got := buildNotes(map[string]string{"a": "b1", "b": "b2"}, ""); len(got) != 1 || got["a"] == "" {
		t.Fatalf("tie keeps the newest: %v", got)
	}
	if got := buildNotes(nil, ""); len(got) != 0 {
		t.Fatalf("empty: %v", got)
	}
}

// The built-in node refuses commands when no sandbox keeps them out of the controller's files. The check
// used to send one anyway and then advised "try Sandbox: basic", which cannot help there.
func TestClusterCheckSkipsCommandOnOpenBuiltinNode(t *testing.T) {
	c := &Controller{
		nodes: map[string]*NodeRec{"l": {ID: "l", Name: "built-in", Local: true, ExecEnabled: true,
			Hello: &Hello{AgentVersion: Version, ModelsFreeBytes: 1 << 40, OS: "darwin"}}},
		conns:    map[string]*nodeConn{"l": {}},
		lastSeen: map[string]time.Time{},
		lastHB:   map[string]*Heartbeat{},
		lives:    map[string]*nodeLive{},
	}
	rows := c.checkRowsInit()
	c.check.Rows = rows
	c.checkNode(rows[0])
	if st := rows[0].Steps["command"]; st.State != "skip" || !strings.Contains(st.Text, "built-in") {
		t.Fatalf("command step = %+v, want a skip that names the built-in node", st)
	}
	var notes string
	for _, n := range rows[0].Notes {
		notes += n.Text + "\n"
	}
	if !strings.Contains(notes, "runs commands only when its sandbox") || strings.Contains(notes, "Sandbox: basic") {
		t.Fatalf("notes = %q", notes)
	}
}
