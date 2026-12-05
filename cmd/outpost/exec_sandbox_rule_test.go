package main

import (
	"strings"
	"testing"
)

// Plain users' commands only run on nodes that confine files; admin tasks, and
// nodes an admin opened, are unaffected (Windows-like nodes have no Landlock layer).
func TestExecNodesPlainUserNeedsFileSandbox(t *testing.T) {
	c := chatController(t)
	linux := &Hello{SandboxLayers: []string{"env", "caps", "landlock-v3"}}
	winlike := &Hello{SandboxLayers: nil}
	c.nodes = map[string]*NodeRec{
		"lin":  {ID: "lin", ExecEnabled: true, Hello: linux},
		"win":  {ID: "win", ExecEnabled: true, Hello: winlike},
		"open": {ID: "open", ExecEnabled: true, Hello: winlike, OpenExec: true},
		"off":  {ID: "off", ExecEnabled: true, Hello: linux, Sandbox: "off"},
	}
	c.conns = map[string]*nodeConn{"lin": {}, "win": {}, "open": {}, "off": {}}
	c.lastHB = map[string]*Heartbeat{"lin": {}, "win": {}, "open": {}, "off": {}}
	c.settings.Sandbox = "basic"
	c.users = []*User{{ID: "u1", Name: "adm", Role: roleAdmin}, {ID: "u2", Name: "pat", Role: roleUser}}
	admin := &Task{Owner: "u1"}
	legacy := &Task{} // no owner: the admin
	plain := &Task{Owner: "u2"}
	if got := strings.Join(c.execNodesFor(admin), ","); got != "lin,off,open,win" {
		t.Fatalf("admin: %s", got)
	}
	if got := strings.Join(c.execNodesFor(legacy), ","); got != "lin,off,open,win" {
		t.Fatalf("legacy: %s", got)
	}
	if got := strings.Join(c.execNodesFor(plain), ","); got != "lin,open" {
		t.Fatalf("plain user: %s", got)
	}
	if got := strings.Join(c.execNodesForOwner("u2"), ","); got != "lin,open" {
		t.Fatalf("owner: %s", got)
	}
	// With only a Windows-like node, the log line names the cause for a plain user.
	delete(c.nodes, "lin")
	delete(c.nodes, "off")
	delete(c.nodes, "open")
	delete(c.conns, "lin")
	delete(c.conns, "off")
	delete(c.conns, "open")
	if got := c.execNodesFor(plain); len(got) != 0 {
		t.Fatalf("plain on win only: %v", got)
	}
	if note := c.noExecNote(plain, "the tests were not run"); !strings.Contains(note, "safely for this account") {
		t.Fatalf("note: %s", note)
	}
	if note := c.noExecNote(admin, "the tests were not run"); !strings.Contains(note, "no node has exec enabled") && !strings.Contains(note, "No node has exec enabled") {
		t.Fatalf("admin note: %s", note)
	}
}
