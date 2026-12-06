package main

import (
	"encoding/json"
	"net"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"outpost/transfer"
)

func linkRig() *Controller {
	node := func(id string) *NodeRec {
		return &NodeRec{ID: id, Hello: &Hello{Features: []string{"link.test"}, Peer: &PeerInfo{Port: 8444, Fingerprint: strings.Repeat("a", 64)}}}
	}
	return &Controller{
		conns: map[string]*nodeConn{"a": {}, "b": {}}, pipelines: map[string]*pipeline{}, reserved: map[string]int{},
		nodes:  map[string]*NodeRec{"a": node("a"), "b": node("b")},
		lastHB: map[string]*Heartbeat{"a": {}, "b": {}}, nodeOps: map[string]*nodeOpView{},
	}
}

func TestLinkBlocked(t *testing.T) {
	if why := linkRig().linkBlockedLocked("a"); why != "" {
		t.Fatalf("a free node: %s", why)
	}
	cases := map[string]func(c *Controller){
		"offline":       func(c *Controller) { delete(c.conns, "a") },
		"not sharing":   func(c *Controller) { c.nodes["a"].Hello.Peer = nil },
		"older Outpost": func(c *Controller) { c.nodes["a"].Hello.Features = nil },
		"serves a pool": func(c *Controller) { c.nodes["a"].Pool = []string{"b"} },
		"pipeline":      func(c *Controller) { c.pipelines["a"] = &pipeline{} },
		"model copy": func(c *Controller) {
			c.nodeOps["a"] = &nodeOpView{OpStatus: OpStatus{Op: "model.push", State: "copying"}, Updated: time.Now()}
		},
	}
	for name, mod := range cases {
		c := linkRig()
		mod(c)
		if c.linkBlockedLocked("a") == "" {
			t.Errorf("%s: should be blocked", name)
		}
	}
	c := linkRig()
	c.nodeOps["a"] = &nodeOpView{OpStatus: OpStatus{Op: "model.push", State: "done"}, Updated: time.Now()}
	if c.linkBlockedLocked("a") != "" {
		t.Error("a finished copy does not block")
	}
}

func TestTestLinkRecordsRefusals(t *testing.T) {
	c := linkRig()
	c.nodes["b"].Pool = []string{"x"}
	rec := c.testLink("a", "b")
	if rec.Error == "" || !strings.Contains(rec.Error, "pooled") {
		t.Fatalf("%+v", rec)
	}
	if got := c.testLink("a", "a"); got.Error != "same node" {
		t.Fatalf("%+v", got)
	}
	c.links.mu.Lock()
	n := len(c.links.recs)
	c.links.mu.Unlock()
	if n != 2 {
		t.Fatalf("both results are kept: %d", n)
	}
}

func TestAllLinkPairsAndHandlers(t *testing.T) {
	c := linkRig()
	c.conns["c"] = &nodeConn{}
	c.nodes["c"] = &NodeRec{ID: "c", Hello: &Hello{Features: []string{"link.test"}, Peer: &PeerInfo{Port: 8444, Fingerprint: strings.Repeat("a", 64)}}}
	c.lastHB["c"] = &Heartbeat{}
	pairs := c.allLinkPairs()
	if len(pairs) != 3 || pairs[0] != (linkPair{"a", "b"}) || pairs[2] != (linkPair{"b", "c"}) {
		t.Fatalf("%+v", pairs)
	}
	// too many pairs
	w := httptest.NewRecorder()
	big := make([]linkPair, linkMaxPairs+1)
	body, _ := json.Marshal(map[string]any{"pairs": big})
	c.handleLinkTest(w, httptest.NewRequest("POST", "/api/links/test", strings.NewReader(string(body))))
	if w.Code != 400 {
		t.Fatalf("HTTP %d", w.Code)
	}
	// one test at a time
	c.links.running = true
	w = httptest.NewRecorder()
	c.handleLinkTest(w, httptest.NewRequest("POST", "/api/links/test", strings.NewReader(`{"pairs":[{"from":"a","to":"b"}]}`)))
	if w.Code != 409 {
		t.Fatalf("HTTP %d", w.Code)
	}
	c.links.running = false
	// old results are not shown
	c.links.recs = map[string]*LinkRec{"a|b": {From: "a", To: "b", Mbps: 900, At: time.Now()}, "a|c": {From: "a", To: "c", At: time.Now().Add(-48 * time.Hour)}}
	w = httptest.NewRecorder()
	c.handleGetLinks(w, httptest.NewRequest("GET", "/api/links", nil))
	var out struct{ Links []LinkRec }
	json.Unmarshal(w.Body.Bytes(), &out)
	if len(out.Links) != 1 || out.Links[0].Mbps != 900 {
		t.Fatalf("%s", w.Body.String())
	}
}

func TestAnswerLinkTest(t *testing.T) {
	cert, fp, err := transfer.LoadOrCreateCert(t.TempDir(), "peer")
	if err != nil {
		t.Fatal(err)
	}
	srv := &transfer.Server{Cert: cert, Resolve: func(string) (string, bool) { return "", false }}
	srv.Grant("tok", time.Minute)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go srv.Serve(l)
	n := testNode(t)
	args, _ := json.Marshal(LinkTestArgs{Addr: l.Addr().String(), Fingerprint: fp, Token: "tok", Bytes: 2 << 20})
	got, err := n.answerLinkTest(args)
	if err != nil {
		t.Fatal(err)
	}
	if r := got.(transfer.LinkResult); r.Mbps <= 0 {
		t.Fatalf("%+v", r)
	}
	for _, bad := range []LinkTestArgs{{Addr: "nonsense", Fingerprint: fp, Token: "t"}, {Addr: l.Addr().String(), Fingerprint: "short", Token: "t"}, {Addr: l.Addr().String(), Fingerprint: fp}} {
		b, _ := json.Marshal(bad)
		if _, err := n.answerLinkTest(b); err == nil {
			t.Errorf("%+v should be refused", bad)
		}
	}
	if _, err := n.answerLinkTest([]byte("x")); err == nil {
		t.Error("garbage should be refused")
	}
}
