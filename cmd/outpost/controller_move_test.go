package main

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"outpost/internal/store"
)

// A node that joins again at its own controller keeps its record; anything less than proof of its key makes a new node.
func TestJoinAgainKeepsTheNode(t *testing.T) {
	c := fuzzNodeController(t)
	c.nodes = map[string]*NodeRec{}
	fp := strings.Repeat("ab", 32)
	c.fingerprint = fp
	join := func(req JoinRequest) JoinResponse {
		t.Helper()
		c.joinCodes[req.Secret] = joinCode{Expires: time.Now().Add(time.Minute)}
		b, _ := json.Marshal(req)
		w := httptest.NewRecorder()
		c.handleJoin(w, httptest.NewRequest("POST", "/node/join", bytes.NewReader(b)))
		var v JoinResponse
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &v) != nil {
			t.Fatalf("join: %d %s", w.Code, w.Body)
		}
		return v
	}
	first := join(JoinRequest{Secret: "one", Hostname: "box"})
	if first.Kept || first.NodeKey == "" || len(c.nodes) != 1 {
		t.Fatalf("first join: %+v, %d nodes", first, len(c.nodes))
	}
	c.nodes[first.NodeID].ExecEnabled, c.nodes[first.NodeID].Pool = true, []string{"nd_helper"}

	again := join(JoinRequest{Secret: "two", Hostname: "box", NodeID: first.NodeID, Proof: rejoinProof(first.NodeKey, "two", first.NodeID, strings.ToUpper(fp))})
	if !again.Kept || again.NodeID != first.NodeID || again.NodeKey != "" || len(c.nodes) != 1 || again.Proof != keptProof(first.NodeKey, "two", first.NodeID, fp) {
		t.Fatalf("joining again: %+v, %d nodes; want the same node and no key sent", again, len(c.nodes))
	}
	if n := c.nodes[first.NodeID]; !n.ExecEnabled || len(n.Pool) != 1 || n.KeyHash != hashSecret("node", first.NodeKey) {
		t.Errorf("the node's record changed: %+v", n)
	}
	if c.joinCodes["two"].good(time.Now()) {
		t.Error("the code can be used a second time")
	}

	for name, req := range map[string]JoinRequest{
		"a proof made for another code":       {Secret: "three", NodeID: first.NodeID, Proof: rejoinProof(first.NodeKey, "two", first.NodeID, fp)},
		"a proof made with another key":       {Secret: "four", NodeID: first.NodeID, Proof: rejoinProof("guess", "four", first.NodeID, fp)},
		"a proof made with the key hash":      {Secret: "five", NodeID: first.NodeID, Proof: rejoinProof(hashSecret("node", first.NodeKey), "five", first.NodeID, fp)},
		"no proof":                            {Secret: "six", NodeID: first.NodeID},
		"a node this controller has not":      {Secret: "seven", NodeID: "nd_other", Proof: rejoinProof(first.NodeKey, "seven", "nd_other", fp)},
		"the proof of another node's id":      {Secret: "eight", NodeID: first.NodeID, Proof: rejoinProof(first.NodeKey, "eight", "nd_other", fp)},
		"a proof that is not one at all":      {Secret: "nine", NodeID: first.NodeID, Proof: strings.Repeat("z", 64)},
		"an empty key hash on the record":     {Secret: "ten", NodeID: "nd_empty", Proof: joinProofOf("outpost-rejoin", "", "ten", "nd_empty", fp)},
		"a proof made for another controller": {Secret: "eleven", NodeID: first.NodeID, Proof: rejoinProof(first.NodeKey, "eleven", first.NodeID, strings.Repeat("cd", 32))},
		"the controller's own kind of proof":  {Secret: "twelve", NodeID: first.NodeID, Proof: keptProof(first.NodeKey, "twelve", first.NodeID, fp)},
		"a code with the separator in it":     {Secret: "thir:teen", NodeID: first.NodeID, Proof: rejoinProof(first.NodeKey, "thir:teen", first.NodeID, fp)},
	} {
		c.nodes["nd_empty"] = &NodeRec{ID: "nd_empty"}
		before := len(c.nodes)
		got := join(req)
		if got.Kept || got.NodeID == first.NodeID || got.NodeID == "nd_empty" || got.NodeKey == "" || len(c.nodes) != before+1 {
			t.Errorf("%s: %+v; want a new node", name, got)
		}
	}
	// While the node is connected, a second machine with its key (a clone) does not take its place.
	c.liveLocked(first.NodeID).conn = &nodeConn{}
	clone := join(JoinRequest{Secret: "clone", NodeID: first.NodeID, Proof: rejoinProof(first.NodeKey, "clone", first.NodeID, fp)})
	if clone.Kept || clone.NodeID == first.NodeID || clone.NodeKey == "" {
		t.Errorf("a join with the identity of a connected node: %+v; want a new node", clone)
	}
}

// The node's side: the key never leaves, and an answer that claims another node is refused.
func TestJoinAgainFromTheNode(t *testing.T) {
	old := joinPause
	joinPause = time.Millisecond
	defer func() { joinPause = old }()
	was := &NodeConfig{Controller: "https://192.0.2.1:8443", Fingerprint: "ff", NodeID: "nd_mine", NodeKey: "the-node-key"}
	var seen JoinRequest
	var raw string
	answer := JoinResponse{NodeID: "nd_mine", Kept: true}
	var fp string
	honest := true // the controller the node belongs to: it holds the hash of the node's key
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b bytes.Buffer
		_, _ = b.ReadFrom(r.Body)
		raw, seen = b.String(), JoinRequest{}
		_ = json.Unmarshal(b.Bytes(), &seen)
		a := answer
		if a.Kept && honest {
			a.Proof = joinProofOf("outpost-kept", hashSecret("node", "the-node-key"), "code", a.NodeID, fp)
		}
		_ = json.NewEncoder(w).Encode(a)
	}))
	defer srv.Close()
	fp = certFingerprint(srv.Certificate().Raw)
	token := encodeJoinToken(srv.URL, fp, "code")

	cfg, err := doJoin(token, "box", was)
	if err != nil || cfg.NodeID != "nd_mine" || cfg.NodeKey != "the-node-key" || cfg.Controller != srv.URL {
		t.Fatalf("joining again: %+v %v", cfg, err)
	}
	if seen.NodeID != "nd_mine" || seen.Proof != rejoinProof("the-node-key", "code", "nd_mine", fp) || strings.Contains(raw, "the-node-key") || strings.Contains(raw, hashSecret("node", "the-node-key")) {
		t.Errorf("what the node sent: %s", raw)
	}
	// A controller that is not the node's says "you are the node you were", to be brought the key: with no proof,
	// with what the node itself sent, with a proof for another certificate.
	honest = false
	for _, proof := range []string{"", rejoinProof("the-node-key", "code", "nd_mine", fp), keptProof("the-node-key", "code", "nd_mine", strings.Repeat("cd", 32)), strings.Repeat("0", 64)} {
		answer = JoinResponse{NodeID: "nd_mine", Kept: true, Proof: proof}
		if cfg, err := doJoin(token, "box", was); err == nil || cfg.NodeKey != "" || !strings.Contains(err.Error(), "cannot prove") {
			t.Errorf("a controller without the node's key hash kept the node (proof %q): %+v %v", proof, cfg, err)
		}
	}
	honest = true
	// A controller that does not know the node (or an older one) answers with a new id and key.
	answer = JoinResponse{NodeID: "nd_new", NodeKey: "new-key"}
	if cfg, err := doJoin(token, "box", was); err != nil || cfg.NodeID != "nd_new" || cfg.NodeKey != "new-key" {
		t.Errorf("a new identity: %+v %v", cfg, err)
	}
	// "Kept" for a node this one is not, or with nothing to keep.
	answer = JoinResponse{NodeID: "nd_other", Kept: true}
	if _, err := doJoin(token, "box", was); err == nil {
		t.Error("an answer that keeps another node's identity was accepted")
	}
	answer = JoinResponse{NodeID: "nd_mine", Kept: true}
	if _, err := doJoin(token, "box", nil); err == nil {
		t.Error("an answer that keeps an identity the node does not have was accepted")
	}
	// A first join says nothing about an earlier one.
	answer = JoinResponse{NodeID: "nd_new", NodeKey: "new-key"}
	if _, err := doJoin(token, "box", nil); err != nil || seen.NodeID != "" || seen.Proof != "" {
		t.Errorf("a first join sent %+v (%v)", seen, err)
	}
}

func TestJoinedBefore(t *testing.T) {
	dir := t.TempDir()
	if joinedBeforeIn(dir) != nil {
		t.Error("an empty folder has a config")
	}
	cfg := NodeConfig{Controller: "https://192.0.2.1:8443", Fingerprint: "ff", NodeID: "nd_1", NodeKey: "k"}
	if err := writeNodeConfig(filepath.Join(dir, "node.json"), cfg); err != nil {
		t.Fatal(err)
	}
	if got := joinedBeforeIn(dir); got == nil || *got != cfg {
		t.Errorf("got %+v", got)
	}
	os.WriteFile(filepath.Join(dir, "node.json"), []byte("{"), 0o600) // damaged: the second copy
	if got := joinedBeforeIn(dir); got == nil || *got != cfg {
		t.Errorf("from the second copy: %+v", got)
	}
	removeNodeConfig(filepath.Join(dir, "node.json")) // removed in the web UI: nothing to keep
	if joinedBeforeIn(dir) != nil {
		t.Error("a removed node still has an identity to keep")
	}
}

func TestControllerAddress(t *testing.T) {
	for in, want := range map[string]string{
		"https://192.0.2.10:8443": "https://192.0.2.10:8443", " https://example.local:8443/ ": "https://example.local:8443", "example.local:9443": "https://example.local:9443",
		"https://example.local": "https://example.local", "https://[2001:db8::1]:8443": "https://[2001:db8::1]:8443",
		"http://example.local:8443": "", "https://example.local:8443/x": "", "https://user:pw@example.local": "", "": "", "https://": "", "wss://example.local": "", "https://example.local?x=1": "",
	} {
		got, err := controllerAddress(in)
		if got != want || (err == nil) != (want != "") {
			t.Errorf("%q: %q %v, want %q", in, got, err, want)
		}
	}
}

// repin --controller saves an address only when the controller the node trusts answers there.
func TestRepinController(t *testing.T) {
	srv := httptest.NewTLSServer(http.NotFoundHandler())
	defer srv.Close()
	other := httptest.NewTLSServer(http.NotFoundHandler())
	defer other.Close()
	// httptest gives both servers the same certificate, so "another certificate" is a pin that is not theirs.
	pin := certFingerprint(srv.Certificate().Raw)
	dir := t.TempDir()
	was := NodeConfig{Controller: "https://192.0.2.1:8443", Fingerprint: pin, NodeID: "nd_1", NodeKey: "k"}
	p := filepath.Join(dir, "node.json")
	write := func(cfg NodeConfig) {
		t.Helper()
		if err := writeNodeConfig(p, cfg); err != nil {
			t.Fatal(err)
		}
	}
	read := func() NodeConfig {
		cfg, _, err := readNodeConfig(p)
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	write(was)
	if err := runRepin([]string{"--data", dir, "--controller", srv.URL}); err != nil {
		t.Fatal(err)
	}
	if got := read(); got.Controller != srv.URL || got.NodeID != was.NodeID || got.NodeKey != was.NodeKey || got.Fingerprint != pin {
		t.Errorf("after repin --controller: %+v", got)
	}
	// Another certificate there: refused, unless the person gives that fingerprint too.
	wrong := was
	wrong.Fingerprint = strings.Repeat("ab", 32)
	write(wrong)
	if err := runRepin([]string{"--data", dir, "--controller", other.URL}); err == nil || !strings.Contains(err.Error(), "another certificate") || read() != wrong {
		t.Errorf("a controller with another certificate: %v, config %+v", err, read())
	}
	if err := runRepin([]string{"--data", dir, "--controller", other.URL, "--fingerprint", pin}); err != nil || read().Controller != other.URL || read().Fingerprint != pin {
		t.Errorf("address and fingerprint together: %v, %+v", err, read())
	}
	// Nothing answers: refused.
	write(was)
	other.Close()
	if err := runRepin([]string{"--data", dir, "--controller", other.URL}); err == nil || !strings.Contains(err.Error(), "nothing was changed") || read() != was {
		t.Errorf("an address where nothing answers: %v, config %+v", err, read())
	}
	if err := runRepin([]string{"--data", dir}); err == nil {
		t.Error("repin with nothing to do did not say how it is used")
	}
	if err := runRepin([]string{"--data", dir, "--fingerprint", strings.Repeat("cd", 32)}); err != nil || read().Fingerprint != strings.Repeat("cd", 32) || read().Controller != was.Controller {
		t.Errorf("the fingerprint alone, as before: %v, %+v", err, read())
	}
}

// A running node takes a new address from node.json, and nothing else.
func TestFollowAddress(t *testing.T) {
	dir := t.TempDir()
	cfg := NodeConfig{Controller: "https://192.0.2.1:8443", Fingerprint: "ff", NodeID: "nd_1", NodeKey: "k"}
	n := &Node{dataDir: dir, cfg: cfg}
	p := filepath.Join(dir, "node.json")
	n.followAddress() // no file
	moved := cfg
	moved.Controller = "https://192.0.2.2:9443"
	writeNodeConfig(p, moved)
	if n.followAddress(); n.config().Controller != moved.Controller {
		t.Errorf("the new address was not taken: %+v", n.config())
	}
	for _, other := range []NodeConfig{{Controller: "https://192.0.2.3:1", Fingerprint: "ff", NodeID: "nd_2", NodeKey: "k"}, {Controller: "https://192.0.2.3:1", Fingerprint: "ff", NodeID: "nd_1", NodeKey: "k2"}} {
		writeNodeConfig(p, other)
		if n.followAddress(); n.config() != moved {
			t.Errorf("the address of another join was taken: %+v", n.config())
		}
	}

	// A connected node hangs up when the file names another address, and not for any other change.
	old := addressWatch
	addressWatch = 5 * time.Millisecond
	defer func() { addressWatch = old }()
	writeNodeConfig(p, moved)
	done, hung := make(chan struct{}), make(chan struct{})
	pinned := moved
	pinned.Fingerprint = "ee" // a new fingerprint in the file, there before the watcher's first look
	writeNodeConfig(p, pinned)
	os.Chtimes(p, time.Now().Add(time.Hour), time.Now().Add(time.Hour))
	go n.watchAddress(done, func() { close(hung) })
	select {
	case <-hung:
		t.Fatal("hung up for a new fingerprint")
	case <-time.After(100 * time.Millisecond):
	}
	pinned.Controller = "https://192.0.2.9:8443"
	writeNodeConfig(p, pinned)
	os.Chtimes(p, time.Now().Add(2*time.Hour), time.Now().Add(2*time.Hour)) // a date that differs for sure, whatever the disk's clock counts in
	select {
	case <-hung:
	case <-time.After(5 * time.Second):
		t.Fatal("did not hang up for a new address")
	}
	close(done)

	// A repin written while the connection was being made is seen at the watcher's first look.
	done, hung = make(chan struct{}), make(chan struct{})
	defer close(done)
	go n.watchAddress(done, func() { close(hung) })
	select {
	case <-hung:
	case <-time.After(5 * time.Second):
		t.Fatal("an address that was already in the file when the watcher started was not seen")
	}

	// A new fingerprint from the controller is saved without undoing an address that repin wrote a moment ago.
	if err := n.setPin("dd"); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := readNodeConfig(p); got.Controller != "https://192.0.2.9:8443" || got.Fingerprint != "dd" {
		t.Errorf("after a new pin: %+v", got)
	}
}

func TestSawLine(t *testing.T) {
	n := &Node{dataDir: t.TempDir(), cfg: NodeConfig{NodeID: "nd_1"}}
	if n.sawLine() != "" {
		t.Error("a line before any welcome")
	}
	n.keepLine("abc123")
	if n.sawLine() != "abc123" {
		t.Errorf("got %q", n.sawLine())
	}
	for _, bad := range []string{"", "two words", "line\nbreak", strings.Repeat("x", 65)} {
		if n.keepLine(bad); n.sawLine() != "abc123" {
			t.Errorf("%q was kept", bad)
		}
	}
	n.cfg.NodeID = "nd_2" // joined as a new node: what the old one saw is not said
	if n.sawLine() != "" {
		t.Error("another node's line is said")
	}
}

func (c *Controller) moveNotes() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.moveNotesLocked()
}

func moveController(t *testing.T) *Controller {
	c := fuzzNodeController(t)
	c.nodes = map[string]*NodeRec{"nd_1": {ID: "nd_1", Name: "one"}}
	c.listen, c.advertise = ":8443", "https://192.0.2.10:8443"
	return c
}

func TestNoteMoves(t *testing.T) {
	c := moveController(t)
	c.noteMoves()
	if n := c.moveNotes(); len(n) != 0 {
		t.Fatalf("a first start: %v", n)
	}
	first := c.startLine()
	var w whereFile
	b, _ := os.ReadFile(c.wherePath())
	if json.Unmarshal(b, &w) != nil || w.Advertise != c.advertise || len(w.Starts) != 1 || w.Starts[0] != first || !w.BlindUntil.After(time.Now()) || w.OS != runtime.GOOS {
		t.Fatalf("where.json: %s", b)
	}
	if fi, _ := os.Stat(c.wherePath()); fi.Mode().Perm() != 0o600 {
		t.Errorf("where.json has mode %v", fi.Mode())
	}

	// The same place again: nothing to say, one more start.
	c2 := moveController(t)
	c2.dataDir = c.dataDir
	c2.noteMoves()
	if n := c2.moveNotes(); len(n) != 0 || c2.startLine() == first || !c2.move.known[first] {
		t.Fatalf("a second start: %v", n)
	}

	// Another address.
	c3 := moveController(t)
	c3.dataDir, c3.advertise = c.dataDir, "https://192.0.2.20:9443"
	c3.noteMoves()
	n := c3.moveNotes()
	if len(n) != 1 || !strings.Contains(n[0], "https://192.0.2.10:8443 to https://192.0.2.20:9443") || !strings.Contains(n[0], "outpost repin --controller https://192.0.2.20:9443") {
		t.Fatalf("a new address: %v", n)
	}
	// Still there after a restart, gone for good once dismissed.
	c4 := moveController(t)
	c4.dataDir, c4.advertise = c.dataDir, c3.advertise
	c4.noteMoves()
	if n := c4.moveNotes(); len(n) != 1 {
		t.Fatalf("after a restart: %v", n)
	}
	c4.dismissMoveNotes()
	c5 := moveController(t)
	c5.dataDir, c5.advertise = c.dataDir, c3.advertise
	c5.noteMoves()
	if n := c5.moveNotes(); len(n) != 0 {
		t.Fatalf("after Dismiss and a restart: %v", n)
	}

	// Another machine, and another kind of machine.
	b, _ = os.ReadFile(c.wherePath())
	_ = json.Unmarshal(b, &w)
	w.Host, w.Machine, w.Arch = "old-box", "0000", "riscv64"
	b, _ = json.Marshal(w)
	os.WriteFile(c.wherePath(), b, 0o600)
	c6 := moveController(t)
	c6.dataDir, c6.advertise = c.dataDir, c3.advertise
	c6.noteMoves()
	n = c6.moveNotes()
	if len(n) != 2 || !strings.Contains(n[0], "old-box") || !strings.Contains(n[0], "uninstall controller") || !strings.Contains(n[0], "riscv64") || !strings.Contains(n[1], "by themselves") {
		t.Fatalf("another machine: %v", n)
	}

	// No nodes: nothing about nodes. A damaged file: a first start.
	c7 := moveController(t)
	c7.dataDir, c7.advertise, c7.nodes = c.dataDir, "https://192.0.2.30:8443", map[string]*NodeRec{}
	c6.dismissMoveNotes()
	c7.noteMoves()
	for _, x := range c7.moveNotes() {
		if strings.Contains(x, "repin") {
			t.Errorf("a controller without nodes: %v", x)
		}
	}
	os.WriteFile(c.wherePath(), []byte("{"), 0o600)
	c8 := moveController(t)
	c8.dataDir = c.dataDir
	c8.noteMoves()
	if n := c8.moveNotes(); len(n) != 0 || !c8.move.blind {
		t.Fatalf("a damaged where.json: %v", n)
	}

	// An address worked out from the network that comes out as the stand-in for "no network" is not a new address,
	// and the one on record stays. A second change replaces the notice of the first.
	c9 := moveController(t)
	c9.dataDir, c9.advertise, c9.advertiseAuto = c.dataDir, "https://127.0.0.1:8443", true
	c9.noteMoves()
	b, _ = os.ReadFile(c.wherePath())
	_ = json.Unmarshal(b, &w)
	if n := c9.moveNotes(); len(n) != 0 || w.Advertise != "https://192.0.2.10:8443" {
		t.Fatalf("a start without a network: %v, on record %s", n, w.Advertise)
	}
	for _, addr := range []string{"https://192.0.2.40:8443", "https://192.0.2.50:8443"} {
		cx := moveController(t)
		cx.dataDir, cx.advertise = c.dataDir, addr
		cx.noteMoves()
		if n := cx.moveNotes(); len(n) != 1 || !strings.Contains(n[0], "to "+addr) {
			t.Fatalf("the address changed to %s: %v", addr, n)
		}
	}
}

func TestSameMachineAddress(t *testing.T) {
	for _, tc := range []struct {
		was, now string
		want     bool
	}{
		{"https://192.0.2.10:8443", "https://127.0.0.1:8443", true},
		{"https://192.0.2.10:8443", "https://127.0.0.1:9443", false},
		{"https://192.0.2.10:8443", "https://192.0.2.11:8443", false}, // 192.0.2.10 is not this machine's
		{"https://127.0.0.1:8443", "https://192.0.2.11:8443", false},
		{"", "https://192.0.2.11:8443", false},
	} {
		if got := sameMachineAddress(tc.was, tc.now); got != tc.want {
			t.Errorf("%s -> %s: %v", tc.was, tc.now, got)
		}
	}
}

func TestMovedMachine(t *testing.T) {
	a := whereFile{Host: "a", Machine: "1", OS: "linux", Arch: "amd64"}
	for name, tc := range map[string]struct {
		now  whereFile
		want bool
	}{
		"the same":                          {a, false},
		"renamed, same machine":             {whereFile{Host: "b", Machine: "1", OS: "linux", Arch: "amd64"}, false},
		"same name, another machine":        {whereFile{Host: "a", Machine: "2", OS: "linux", Arch: "amd64"}, true},
		"no id now, same name":              {whereFile{Host: "a", OS: "linux", Arch: "amd64"}, false},
		"no id now, another name":           {whereFile{Host: "b", OS: "linux", Arch: "amd64"}, true},
		"another processor, same id (qemu)": {whereFile{Host: "a", Machine: "1", OS: "linux", Arch: "arm64"}, true},
		"another system":                    {whereFile{Host: "a", OS: "windows", Arch: "amd64"}, true},
	} {
		if got := movedMachine(a, tc.now); got != tc.want {
			t.Errorf("%s: %v", name, got)
		}
	}
	if movedMachine(whereFile{}, a) {
		t.Error("a first start counts as a move")
	}
}

func TestSawLineNotice(t *testing.T) {
	c := moveController(t)
	c.noteMoves()
	c.sawLine("nd_1", "one", "") // an older node says nothing
	c.sawLine("nd_1", "one", c.startLine())
	if n := c.moveNotes(); len(n) != 0 {
		t.Fatalf("a first start is blind: %v", n)
	}
	c.sawLine("nd_1", "one", "a-start-nobody-knows")
	if n := c.moveNotes(); len(n) != 0 {
		t.Fatalf("with no where.json nothing is known about other starts: %v", n)
	}
	// Later, every start since is on record.
	var w whereFile
	b, _ := os.ReadFile(c.wherePath())
	_ = json.Unmarshal(b, &w)
	w.BlindUntil = time.Now().Add(-time.Minute)
	b, _ = json.Marshal(w)
	os.WriteFile(c.wherePath(), b, 0o600)
	c2 := moveController(t)
	c2.dataDir = c.dataDir
	c2.noteMoves()
	c2.sawLine("nd_1", "one", c.startLine()) // the start before this one
	if n := c2.moveNotes(); len(n) != 0 {
		t.Fatalf("a start this data knows: %v", n)
	}
	c2.sawLine("nd_1", "one", "a-start-nobody-knows")
	c2.sawLine("nd_1", "one", "a-start-nobody-knows")
	c2.sawLine("nd_1", "one", "another")
	if n := c2.moveNotes(); len(n) != 1 || !strings.Contains(n[0], "Node one") || !strings.Contains(n[0], "another copy") {
		t.Fatalf("a start this data does not know: %v", n)
	}
	// The node now knows this start, so the next start would not find it out again: the notice is kept.
	c3 := moveController(t)
	c3.dataDir = c.dataDir
	c3.noteMoves()
	if n := c3.moveNotes(); len(n) != 1 || !strings.Contains(n[0], "another copy") {
		t.Fatalf("after a restart: %v", n)
	}
	// A where.json that was lost: no start before it is known, in this run and in the ones after it.
	os.Remove(c.wherePath())
	for i := 0; i < 2; i++ {
		c4 := moveController(t)
		c4.dataDir = c.dataDir
		c4.noteMoves()
		c4.sawLine("nd_1", "one", "from-before-the-loss")
		if n := c4.moveNotes(); len(n) != 0 {
			t.Fatalf("start %d after where.json was lost: %v", i+1, n)
		}
	}
}

func TestUnknownNodeNotice(t *testing.T) {
	c := moveController(t)
	c.noteMoves()
	for i := 0; i < 3; i++ {
		c.noteUnknownNode("192.0.2.7:5000" + string(rune('0'+i)))
	}
	n := c.moveNotes()
	if len(n) != 1 || !strings.Contains(n[0], "192.0.2.7") || strings.Contains(n[0], "5000") || !strings.Contains(n[0], "Add node") {
		t.Fatalf("one address: %v", n)
	}
	for i := 0; i < 40; i++ {
		c.noteUnknownNode("192.0.2." + string(rune('0'+i%10)) + string(rune('0'+i/10)) + ":1")
	}
	if n := c.moveNotes(); len(n) != 5 {
		t.Errorf("a stranger can fill the list: %d notices", len(n))
	}
	// Read and dismissed: a node that turns up afterwards is said again, and the list still cannot be filled.
	c.dismissMoveNotes()
	for i := 0; i < 40; i++ {
		c.noteUnknownNode("198.51.100." + string(rune('1'+i%9)) + string(rune('0'+i/10)) + ":1")
	}
	if n := c.moveNotes(); len(n) != 5 || !strings.Contains(n[0], "198.51.100.") {
		t.Errorf("after the notices were dismissed: %v", n)
	}
	// Only something that came with a key counts.
	c2 := moveController(t)
	c2.noteMoves()
	w := httptest.NewRecorder()
	c2.handleNodeWS(w, httptest.NewRequest("GET", "/v1/node/ws", nil))
	if w.Code != 401 || len(c2.moveNotes()) != 0 {
		t.Errorf("a request without a key: %d, %v", w.Code, c2.moveNotes())
	}
	r := httptest.NewRequest("GET", "/v1/node/ws", nil)
	r.Header.Set("Authorization", "Bearer nobody-knows-this")
	r.RemoteAddr = "192.0.2.9:1234"
	w = httptest.NewRecorder()
	c2.handleNodeWS(w, r)
	if n := c2.moveNotes(); w.Code != 401 || len(n) != 1 || !strings.Contains(n[0], "192.0.2.9") {
		t.Errorf("a request with an unknown key: %d, %v", w.Code, n)
	}
}

func TestCertExpiryNote(t *testing.T) {
	now := time.Date(2027, 1, 10, 12, 0, 0, 0, time.UTC)
	cert := func(self bool, end time.Time) *x509.Certificate {
		x := &x509.Certificate{NotAfter: end, Subject: pkix.Name{CommonName: "outpost.example.local"}, Issuer: pkix.Name{CommonName: "An authority"}}
		if self {
			x.Issuer = x.Subject
		}
		return x
	}
	for name, tc := range map[string]struct {
		x    *x509.Certificate
		want string
	}{
		"own, far off":         {cert(false, now.AddDate(0, 3, 0)), ""},
		"own, 20 days":         {cert(false, now.AddDate(0, 0, 20)), "(in 20 days)"},
		"own, ended":           {cert(false, now.Add(-time.Hour)), "expired on 10 January 2027"},
		"self-signed, 20 days": {cert(true, now.AddDate(0, 0, 20)), ""},
		"self-signed, ended":   {cert(true, now.Add(-time.Hour)), "own HTTPS certificate expired"},
	} {
		got := certExpiryNote(tc.x, now)
		if (tc.want == "") != (got == "") || !strings.Contains(got, tc.want) {
			t.Errorf("%s: %q", name, got)
		}
		if got != "" && !strings.Contains(got, "odes keep working") {
			t.Errorf("%s does not say what nodes do: %q", name, got)
		}
	}

	// The notice follows the certificate in use and is not dismissed for the next one.
	c := moveController(t)
	c.noteMoves()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	make := func(days int) []byte {
		tmpl := &x509.Certificate{SerialNumber: big.NewInt(int64(days) + 100), Subject: pkix.Name{CommonName: "leaf"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().AddDate(0, 0, days)}
		der, err := x509.CreateCertificate(rand.Reader, tmpl, &x509.Certificate{Subject: pkix.Name{CommonName: "An authority"}}, &key.PublicKey, key)
		if err != nil {
			t.Fatal(err)
		}
		return der
	}
	use := func(der []byte) {
		c.mu.Lock()
		c.cert.Certificate, c.fingerprint = [][]byte{der}, certFingerprint(der)
		c.mu.Unlock()
	}
	use(make(10))
	if n := c.moveNotes(); len(n) != 1 || !strings.Contains(n[0], "expires on") {
		t.Fatalf("ten days left: %v", n)
	}
	c.dismissMoveNotes()
	if n := c.moveNotes(); len(n) != 0 {
		t.Fatalf("after Dismiss: %v", n)
	}
	use(make(5))
	if n := c.moveNotes(); len(n) != 1 {
		t.Fatalf("the next certificate: %v", n)
	}
	// Dismissed while it is ending, it is said again once it has ended; and a Dismiss of something else, while the
	// certificate has time left, hides nothing later.
	c.dismissMoveNotes()
	use(make(-1))
	if n := c.moveNotes(); len(n) != 1 || !strings.Contains(n[0], "expired on") {
		t.Fatalf("ended after its warning was dismissed: %v", n)
	}
	far := make(300)
	use(far)
	c.dismissMoveNotes()
	c.mu.Lock()
	x, _ := x509.ParseCertificate(far)
	note := certExpiryNote(x, time.Now().AddDate(0, 0, 290))
	seen := c.move.certSeen == certSeenKey(c.fingerprint, note)
	c.mu.Unlock()
	if note == "" || seen {
		t.Fatalf("a Dismiss months before hides the warning: %q", note)
	}
	use(make(300))
	if n := c.moveNotes(); len(n) != 0 {
		t.Fatalf("a certificate with time left: %v", n)
	}
}

// A backup keeps whether a file may be run, and nothing else of its permissions.
func TestBackupKeepsRunPermission(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no run permission on Windows")
	}
	src, dst := t.TempDir(), filepath.Join(t.TempDir(), "restored")
	os.MkdirAll(filepath.Join(src, "projects", "p", "repo"), 0o755)
	os.WriteFile(filepath.Join(src, "projects", "p", "repo", "run.sh"), []byte("#!/bin/sh\n"), 0o755)
	os.WriteFile(filepath.Join(src, "projects", "p", "repo", "open.txt"), []byte("x"), 0o666)
	os.WriteFile(filepath.Join(src, "settings.json"), []byte("{}"), 0o600)
	var buf bytes.Buffer
	if err := store.WriteBackup(&buf, src, "a passphrase", false); err != nil {
		t.Fatal(err)
	}
	if _, err := store.RestoreBackup(bytes.NewReader(buf.Bytes()), dst, "a passphrase"); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]os.FileMode{"projects/p/repo/run.sh": 0o700, "projects/p/repo/open.txt": 0o600, "settings.json": 0o600} {
		fi, err := os.Stat(filepath.Join(dst, name))
		if err != nil || fi.Mode().Perm() != want {
			t.Errorf("%s: %v %v, want %v", name, fi, err, want)
		}
	}
}

// A repository in a data folder that another account copied here is still opened: the call names it as safe.
func TestGitEnvNamesItsFolderSafe(t *testing.T) {
	dir := t.TempDir()
	env := strings.Join(gitEnv(nil, dir, "", "", "", filepath.Join(dir, "repo")), "\n")
	if !strings.Contains(env, "=safe.directory\n") || !strings.Contains(env, "="+filepath.ToSlash(filepath.Join(dir, "repo"))+"\n") {
		t.Fatalf("no safe.directory for the folder: %s", env)
	}
	if strings.Contains(strings.Join(gitEnv(nil, dir, "", "", ""), "\n"), "safe.directory") || strings.Contains(env, "=*\n") {
		t.Error("a folder is called safe that the call does not work in")
	}
	if os.Geteuid() != 0 {
		return // only root can give a folder to another account
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	repo := filepath.Join(dir, "repo")
	os.MkdirAll(repo, 0o755)
	run := func(safe bool, args ...string) (string, error) {
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		if safe {
			cmd.Env = gitEnv(os.Environ(), dir, "", "", "", repo)
		} else {
			cmd.Env = gitEnv(os.Environ(), dir, "", "", "")
		}
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	if out, err := run(true, "init", "-q"); err != nil {
		t.Fatal(out)
	}
	filepath.Walk(repo, func(p string, _ os.FileInfo, _ error) error { return os.Chown(p, 65534, 65534) })
	if out, err := run(false, "status"); err == nil || (!strings.Contains(out, "dubious") && !strings.Contains(out, "unsafe repository")) {
		t.Skipf("this git does not refuse a folder of another account: %s", out)
	}
	if out, err := run(true, "status"); err != nil {
		t.Errorf("git still refuses the copied folder: %s", out)
	}
}

func TestRestoreOnly(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want bool
	}{
		{[]string{"--restore", "x.opb", "--no-service"}, true}, {[]string{"-no-service", "--restore", "x"}, true}, {[]string{"--no-service=true"}, true},
		{[]string{"--no-service=false", "--restore", "x"}, false}, {[]string{"--restore", "x.opb"}, false}, {[]string{"--", "--no-service"}, false}, {nil, false},
	} {
		if got := restoreOnly(tc.args); got != tc.want {
			t.Errorf("%v: %v", tc.args, got)
		}
	}
}
