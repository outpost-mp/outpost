package main

import (
	"net/http"
	"strings"
	"testing"
)

// The llama-server key travels in the child's environment (not argv, which a
// sandboxed command can read) and the node sends it on its own requests.
func TestLlamaServerKeyInEnvAndRequests(t *testing.T) {
	env := llamaServerEnv("/opt/llama", "abc123")
	found := false
	for _, e := range env {
		if e == "LLAMA_API_KEY=abc123" {
			found = true
		}
	}
	if !found {
		t.Fatal("LLAMA_API_KEY missing from the server environment")
	}
	l := &llamaMgr{key: "abc123"}
	req, _ := http.NewRequest("POST", "http://127.0.0.1:1/v1/chat/completions", nil)
	l.authorize(req)
	if got := req.Header.Get("Authorization"); got != "Bearer abc123" {
		t.Fatalf("Authorization = %q", got)
	}
	none := &llamaMgr{}
	req2, _ := http.NewRequest("GET", "http://127.0.0.1:1/health", nil)
	none.authorize(req2)
	if req2.Header.Get("Authorization") != "" {
		t.Fatal("no key: no header")
	}
}

// Nodes that lend memory, or run a pooled model, take no commands unless strict.
func TestExecNodesSkipPoolingNodes(t *testing.T) {
	c := chatController(t)
	c.nodes = map[string]*NodeRec{
		"plain":   {ID: "plain", ExecEnabled: true},
		"lender":  {ID: "lender", ExecEnabled: true},
		"main":    {ID: "main", ExecEnabled: true, Pool: []string{"lender"}},
		"strict":  {ID: "strict", ExecEnabled: true, Pool: []string{"lender"}, Sandbox: "strict"},
		"lenderS": {ID: "lenderS", ExecEnabled: true, Sandbox: "strict"},
		"pics":    {ID: "pics", ExecEnabled: true},
		"picsS":   {ID: "picsS", ExecEnabled: true, Sandbox: "strict"},
	}
	setConns(c, map[string]*nodeConn{"plain": {}, "lender": {}, "main": {}, "strict": {}, "lenderS": {}, "pics": {}, "picsS": {}})
	setHB(c, map[string]*Heartbeat{"plain": {}, "lender": {RPCEndpoint: "192.0.2.5:50052"}, "main": {}, "strict": {}, "lenderS": {RPCEndpoint: "192.0.2.6:50052"}, "pics": {ImageServer: true}, "picsS": {ImageServer: true}})
	c.settings.Sandbox = "basic"
	got, pooled := c.execNodesSplit()
	if strings.Join(got, ",") != "lenderS,picsS,plain,strict" {
		t.Fatalf("exec nodes: %v", got)
	}
	if strings.Join(pooled, ",") != "lender,main,pics" {
		t.Fatalf("pooled: %v", pooled)
	}
}
