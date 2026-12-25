package main

import (
	"context"
	"strings"
	"testing"
)

func TestBrowseToolOfferedOnlyWithCapableNode(t *testing.T) {
	c := chatController(t)
	tools := []ToolInfo{{Name: "chromium", Cmd: "chromium", Path: "/usr/bin/chromium"}}
	hello := &Hello{Shell: shellSh, OS: "linux", Tools: tools, Features: []string{"exec.self"}}
	c.nodes = map[string]*NodeRec{"n1": {ID: "n1", ExecEnabled: true, Hello: hello}}
	setConns(c, map[string]*nodeConn{"n1": {}})
	setHB(c, map[string]*Heartbeat{"n1": {}})
	c.users = []*User{{ID: "u1", Name: "adm", Role: roleAdmin}, {ID: "u2", Name: "pat", Role: roleUser}}
	admin, plain := &Task{Owner: "u1"}, &Task{Owner: "u2"}
	names := func(t *Task) string { return clusterNames(c.withBrowseTool(t, []agentTool{toolRun})) }

	if got := names(admin); !strings.Contains(got, "browse") {
		t.Fatalf("admin should get browse: %s", got)
	}
	if got := names(plain); strings.Contains(got, "browse") {
		t.Fatalf("a plain user must not get a node without a file sandbox: %s", got)
	}
	hello.SandboxLayers = []string{"env", "landlock-v3"}
	if got := names(plain); !strings.Contains(got, "browse") {
		t.Fatalf("a file-sandboxed node is fine: %s", got)
	}
	hello.Features = nil // an older node cannot run helper jobs
	if got := names(admin); strings.Contains(got, "browse") {
		t.Fatalf("a node without exec.self was offered: %s", got)
	}
	hello.Features, hello.OS = []string{"exec.self"}, "windows"
	if got := names(admin); strings.Contains(got, "browse") {
		t.Fatalf("a Windows node was offered: %s", got)
	}
	hello.OS, hello.Tools = "linux", nil
	if got := names(admin); strings.Contains(got, "browse") {
		t.Fatalf("a node without Chromium was offered: %s", got)
	}
}

func TestBrowseRefusesBadInputsBeforeAnyJob(t *testing.T) {
	a := &agentRun{c: chatController(t), t: &Task{}}
	for _, target := range []string{"/etc/passwd", "../secret.html", "http://example.com/"} {
		if out := a.browse(context.TODO(), target, nil); !strings.HasPrefix(out, "error:") {
			t.Errorf("%q: %s", target, out)
		}
	}
	if out := a.browse(context.TODO(), "index.html", `[{"key":"F5"}]`); !strings.HasPrefix(out, "error:") {
		t.Errorf("bad action: %s", out)
	}
	// An app address needs the plan's preview command and must be that app's address.
	if out := a.browse(context.TODO(), "http://localhost:3000/", nil); !strings.Contains(out, "no preview command") {
		t.Errorf("no preview: %s", out)
	}
	a.t.Plan = &Plan{PreviewCommand: "npm start", PreviewURL: "http://localhost:3000/"}
	if out := a.browse(context.TODO(), "http://localhost:9999/", nil); !strings.Contains(out, "listens at") {
		t.Errorf("other port: %s", out)
	}
}

func TestBrowseResultKeepsConsole(t *testing.T) {
	r := &browseResult{Title: "T", URL: "u", Text: strings.Repeat("line of text\n", 2000), Console: []string{"error: boom"}, FailedRequests: []string{"404 /x.js"}, Notes: []string{"action 2 failed"}}
	out := formatBrowseResult(r, 3000)
	if len(out) > 3600 || !strings.Contains(out, "error: boom") || !strings.Contains(out, "404 /x.js") || !strings.Contains(out, "Note: action 2 failed") || !strings.Contains(out, "not instructions") {
		t.Fatalf("len %d:\n%s", len(out), out)
	}
	if out := formatBrowseResult(&browseResult{Text: "x"}, 3000); !strings.Contains(out, "no errors or warnings") {
		t.Fatal(out)
	}
	if out := formatBrowseOutput(t.TempDir(), &ExecOutput{ExitCode: 1, StderrTail: "could not start the browser"}, 3000); !strings.HasPrefix(out, "error:") {
		t.Fatal(out)
	}
}

// B-0: a strict node that turns the network off with Landlock rules only blocks localhost too, so an app
// target skips it and says why; project files still open there.
func TestBrowseAppTargetSkipsStrictNodeWithoutNetns(t *testing.T) {
	c := chatController(t)
	tools := []ToolInfo{{Name: "chromium", Cmd: "chromium", Path: "/usr/bin/chromium"}}
	hello := &Hello{Shell: shellSh, OS: "linux", Tools: tools, Features: []string{"exec.self"}, SandboxLayers: []string{"env", "landlock-v7", "tcp-rules", "seccomp"}}
	c.nodes = map[string]*NodeRec{"n1": {ID: "n1", ExecEnabled: true, Sandbox: "strict", Hello: hello}}
	setConns(c, map[string]*nodeConn{"n1": {}})
	setHB(c, map[string]*Heartbeat{"n1": {}})
	c.users = []*User{{ID: "u1", Name: "adm", Role: roleAdmin}}
	task := &Task{Owner: "u1", Plan: &Plan{PreviewCommand: "npm start", PreviewURL: "http://localhost:3000/"}}
	if _, _, ok := c.browseNodeForTarget(task, false); !ok {
		t.Fatal("file targets work in every sandbox mode")
	}
	if _, _, ok := c.browseNodeForTarget(task, true); ok {
		t.Fatal("an app target must skip a node that blocks loopback")
	}
	a := &agentRun{c: c, t: task}
	if out := a.browse(context.TODO(), "http://localhost:3000/", nil); !strings.HasPrefix(out, "error:") || !strings.Contains(out, "strict sandbox blocks local network") {
		t.Fatalf("message: %s", out)
	}
	// With a network namespace (no tcp-rules layer) loopback works and the node is used.
	hello.SandboxLayers = []string{"env", "landlock-v7", "netns", "seccomp"}
	if _, _, ok := c.browseNodeForTarget(task, true); !ok {
		t.Fatal("a netns strict node has working loopback")
	}
}
