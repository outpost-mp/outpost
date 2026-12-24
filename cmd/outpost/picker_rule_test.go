package main

import (
	"strings"
	"testing"
)

// Screenshot and 3D render nodes follow the plain-user sandbox rule: a node with the
// tool but no Landlock layer is for admins only.
func TestToolPickersFollowPlainUserRule(t *testing.T) {
	c := chatController(t)
	tools := []ToolInfo{{Name: "chromium", Cmd: "chromium", Path: "/usr/bin/chromium"}, {Name: "openscad", Cmd: "openscad", Path: "/usr/bin/openscad"}}
	c.nodes = map[string]*NodeRec{
		"win": {ID: "win", ExecEnabled: true, Hello: &Hello{Shell: shellSh, Tools: tools}},
	}
	setConns(c, map[string]*nodeConn{"win": {}})
	setHB(c, map[string]*Heartbeat{"win": {}})
	c.users = []*User{{ID: "u1", Name: "adm", Role: roleAdmin}, {ID: "u2", Name: "pat", Role: roleUser}}
	admin, plain := &Task{Owner: "u1"}, &Task{Owner: "u2"}

	if _, _, ok := c.chromiumNodeFor(admin); !ok {
		t.Fatal("admin should get the Chromium node")
	}
	if _, _, ok := c.chromiumNodeFor(plain); ok {
		t.Fatal("a plain user must not get a node without a file sandbox")
	}
	if _, _, ok := c.openscadNodeFor("u1"); !ok {
		t.Fatal("admin should get the OpenSCAD node")
	}
	if _, _, ok := c.openscadNodeFor("u2"); ok {
		t.Fatal("a plain user must not get a node without a file sandbox")
	}
	if got := c.cadRenderNames("u2"); len(got) != 0 {
		t.Fatalf("the page offered %v to a plain user", got)
	}
	if got := c.cadRenderNames("u1"); len(got) != 1 {
		t.Fatalf("admin render nodes: %v", got)
	}
	if msg := c.noOpenSCADFor("u2"); !strings.Contains(msg, "safely for this account") {
		t.Fatalf("message: %s", msg)
	}

	// With a Landlock layer reported, the plain user gets it too.
	c.nodes["win"].Hello.SandboxLayers = []string{"env", "landlock-v3"}
	if _, _, ok := c.chromiumNodeFor(plain); !ok {
		t.Fatal("a file-sandboxed node is fine for a plain user")
	}
	if _, _, ok := c.openscadNodeFor("u2"); !ok {
		t.Fatal("a file-sandboxed node is fine for a plain user")
	}
}
