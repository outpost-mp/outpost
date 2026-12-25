package main

import (
	"context"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// poolNode is a node with a stored model, a helper, and a llama-server whose fault is what mode says.
func poolNode(t *testing.T, mode string) (*startNode, ModelLoad, func() []string) {
	t.Helper()
	s := newStartNode(t)
	s.model("m", "m.gguf")
	f := filepath.Join(t.TempDir(), "mode")
	if err := os.WriteFile(f, []byte(mode), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OUTPOST_FAKE_POOL", f)
	long, most := poolLongMost, poolTestMost
	t.Cleanup(func() { poolLongMost, poolTestMost = long, most })
	asked := func() []string {
		b, _ := os.ReadFile(f + ".asked")
		return strings.Fields(string(b))
	}
	return s, ModelLoad{Name: "m", GPULayers: "0", RPCPeers: []RPCPeer{fakeHelper(t, "tok")}}, asked
}

// A pool whose server says "ready" and then fails the first real question was reported as loaded, and people's
// questions found out. Now the load fails, says why, and leaves nothing running.
func TestPooledModelThatFailsItsTestIsNotReady(t *testing.T) {
	for mode, want := range map[string]string{
		"say hello|@": "one piece repeated", // signs alone
		"say G|G":     "one piece repeated", // letters, twice
		"hang":        "no answer came",
		"latehang":    "no answer came", // its only step comes when the long question could be cut short
		"fail":        "Compute error",
		"die":         "llama-server exited",
	} {
		t.Run(mode, func(t *testing.T) {
			s, ml, _ := poolNode(t, mode)
			if strings.HasSuffix(mode, "hang") {
				poolTestMost = 3 * time.Second
			}
			poolLongMost = 100 * time.Millisecond // the hang comes after one batch was read: that is no reason to pass it
			sent := recordNodeSends(t, s.Node)
			s.llama.load(ml)
			waitFor(t, func() bool {
				return slices.ContainsFunc(statusesOf(sent(), "model.load"), func(st string) bool {
					return strings.HasPrefix(st, "failed") && strings.Contains(st, poolTestFailed) && strings.Contains(st, want)
				})
			})
			if slices.Contains(statusesOf(sent(), "model.load"), "ready") {
				t.Error("it was reported as ready")
			}
			if m, ready, _, _ := s.llama.status(); m != "" || ready {
				t.Errorf("the node still has %q (ready %v)", m, ready)
			}
		})
	}
}

// A sound pool gets both questions before it is ready, and one that is only slow, or refuses the question, passes.
func TestPooledModelPassesItsTest(t *testing.T) {
	for _, mode := range []string{"", "slow", "refuse", "say OK\n|23 ", "say |la "} {
		t.Run("mode "+mode, func(t *testing.T) {
			s, ml, asked := poolNode(t, mode)
			poolLongMost = 300 * time.Millisecond
			s.llama.load(ml)
			if m, ready, _, e := s.llama.status(); m != "m" || !ready {
				t.Fatalf("not loaded: %s", e)
			}
			if a := asked(); len(a) != 2 {
				t.Fatalf("asked %d questions, want a short and a long one: %v", len(a), a)
			}
			if mode != "" {
				return
			}
			if out, e := s.llama.chatT(context.Background(), InferenceSpec{Messages: []ChatMessage{{Role: "user", Content: "hi"}}}, func(bool, string) {}, nil, nil); e != nil || out.Text != "hello" {
				t.Errorf("a question after the test: %+v %v", out, e)
			}
		})
	}
}

// A model on one node is not tested: it would only make every load slower.
func TestModelOnOneNodeIsNotTested(t *testing.T) {
	s, ml, asked := poolNode(t, "say @|@")
	ml.RPCPeers = nil
	s.llama.load(ml)
	if m, ready, _, e := s.llama.status(); m != "m" || !ready {
		t.Fatalf("not loaded: %s", e)
	}
	if a := asked(); len(a) != 0 {
		t.Errorf("asked %v", a)
	}
}

// While the test runs nobody else gets in, and the node does not say that the model is ready. An unload still works
// at once, and is what the load gives way to.
func TestNobodyAsksAPooledModelDuringItsTest(t *testing.T) {
	s, ml, asked := poolNode(t, "hang")
	sent := recordNodeSends(t, s.Node)
	done := make(chan bool, 1)
	go func() { done <- s.llama.loadAt(ml, s.llama.beginLoad("m")) }()
	waitFor(t, func() bool { return len(asked()) == 2 })
	if m, ready, _, _ := s.llama.status(); m != "m" || ready {
		t.Errorf("during the test the node says %q, ready %v", m, ready)
	}
	_, e := s.llama.chatT(context.Background(), InferenceSpec{Messages: []ChatMessage{{Role: "user", Content: "hi"}}}, func(bool, string) {}, nil, nil)
	if e == nil || !e.Retryable || !strings.Contains(e.Message, "being tested") {
		t.Errorf("a question during the test: %v", e)
	}
	s.llama.stop()
	select {
	case ok := <-done:
		if ok {
			t.Error("the load went on after the unload")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the test did not end with the unload")
	}
	if st := statusesOf(sent(), "model.load"); slices.ContainsFunc(st, func(x string) bool { return strings.HasPrefix(x, "failed") || x == "ready" }) {
		t.Errorf("the controller heard %q", st)
	}
	if n := len(asked()); n != 2 {
		t.Errorf("%d questions reached the server", n)
	}
}

// A pool that is slow with the short question gets a shorter text next: the watchdog's limits are for one batch.
func TestSlowPoolGetsAShorterText(t *testing.T) {
	s, ml, asked := poolNode(t, "")
	was := poolSlow
	t.Cleanup(func() { poolSlow = was })
	size := func() int {
		s.llama.poolProofs = nil
		s.llama.load(ml)
		a := asked()
		n, _ := strconv.Atoi(a[len(a)-1])
		return n
	}
	full := size()
	poolSlow = 0
	if short := size(); short == 0 || short*2 > full {
		t.Errorf("the text went from %d to %d bytes", full, short)
	}
}

// The long question takes a pool of small machines a minute: it is asked again only when something changed, or went wrong.
func TestPoolThatPassedGetsTheShortQuestionAlone(t *testing.T) {
	s, ml, asked := poolNode(t, "")
	load := func(what string, ml ModelLoad, want int, ok bool) {
		t.Helper()
		before := len(asked())
		s.llama.load(ml)
		if _, ready, _, e := s.llama.status(); ready != ok {
			t.Fatalf("%s: ready is %v: %s", what, ready, e)
		}
		if n := len(asked()) - before; n != want {
			t.Errorf("%s: %d questions, want %d", what, n, want)
		}
	}
	load("the first load", ml, 2, true)
	load("the same again", ml, 1, true)
	other := ml
	other.RPCPeers = []RPCPeer{fakeHelper(t, "tok")}
	load("another helper", other, 2, true)
	load("the first helper again", ml, 1, true)
	bigger := ml
	bigger.Ctx = 8192
	load("another context", bigger, 2, true)
	s.llama.mu.Lock()
	for k := range s.llama.poolProofs {
		s.llama.poolProofs[k] = time.Now().Add(-poolProofFor)
	}
	s.llama.mu.Unlock()
	load("a week later", ml, 2, true)
	s.llama.mu.Lock()
	srv := s.llama.srv
	s.llama.mu.Unlock()
	_ = srv.cmd.Process.Kill()
	waitFor(t, func() bool {
		s.llama.mu.Lock()
		defer s.llama.mu.Unlock()
		return s.llama.srv != srv && s.llama.ready
	})
	load("after a crash", ml, 2, true)
	slow := poolSlow
	poolSlow = 0
	other.Ctx = 8192
	load("a slow pool", other, 2, true)
	poolSlow = slow
	load("the slow pool again, which had the shorter text", other, 2, true)
	mode := os.Getenv("OUTPOST_FAKE_POOL")
	if err := os.WriteFile(mode, []byte("say @|@"), 0o644); err != nil {
		t.Fatal(err)
	}
	load("nonsense", ml, 1, false)
	if err := os.WriteFile(mode, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	load("after a failed test", ml, 2, true)
	a, b := &runtimeRecord{Build: "b1"}, &runtimeRecord{Build: "b2"}
	fresh := ml
	fresh.RPCPeers = []RPCPeer{{Addr: "192.0.2.7:8444", Fingerprint: ml.RPCPeers[0].Fingerprint, Token: "new"}}
	if poolProof(a, ml) == poolProof(b, ml) || poolProof(a, ml) != poolProof(a, fresh) || ml.RPCPeers[0].Token != "tok" {
		t.Error("the proof must follow the build and not the token or the address of a helper")
	}
}

// llama.cpp goes on without a helper it cannot reach, or cannot agree with. Such a load counted as a pool that works.
func TestPoolWithoutItsHelperIsNotReady(t *testing.T) {
	gone, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	gone.Close()
	was := helperPatience
	t.Cleanup(func() { helperPatience = was })
	helperPatience = 0
	greets := func(RPCPeer) RPCPeer { return streamHelper(t, "tok", onlyGreets) }
	for what, c := range map[string]struct {
		helper func(good RPCPeer) RPCPeer
		needed bool // the model does not fit without it
		want   string
	}{
		"a port nobody answers": {func(p RPCPeer) RPCPeer { p.Addr = gone.Addr().String(); return p }, false, "cannot reach a-helper"},
		"no RPC server behind it": {func(RPCPeer) RPCPeer {
			return streamHelper(t, "tok", func(c net.Conn) { c.Close() })
		}, false, "does not lend its memory now"},
		"another protocol":                    {greets, false, "a-helper " + helperAbsent},
		"another protocol, and too big alone": {greets, true, "a-helper " + helperAbsent},
	} {
		t.Run(what, func(t *testing.T) {
			if c.needed {
				t.Setenv("OUTPOST_FAKE_NEEDS_HELPERS", "1")
			}
			s, ml, asked := poolNode(t, "")
			bad := c.helper(ml.RPCPeers[0])
			bad.Name = "a-helper"
			ml.RPCPeers = append(ml.RPCPeers, bad)
			s.llama.load(ml)
			m, ready, _, e := s.llama.status()
			if m != "" || ready || !strings.Contains(e, c.want) {
				t.Errorf("the node has %q (ready %v) and says %q", m, ready, e)
			}
			if len(asked()) != 0 {
				t.Error("it was asked something all the same")
			}
		})
	}
}

// A helper whose RPC server is just starting again is waited for, and a restart that meets a helper which is away once
// goes on trying.
func TestPoolWaitsForAHelperThatComesBack(t *testing.T) {
	s, ml, _ := poolNode(t, "")
	var calls, bad atomic.Int32
	ml.RPCPeers = []RPCPeer{streamHelper(t, "tok", func(c net.Conn) {
		defer c.Close()
		switch calls.Add(1) {
		case 1: // the probe of the load comes too early
		case bad.Load():
			onlyGreets(c)
		default:
			_, _ = io.Copy(c, c)
		}
	})}
	s.llama.load(ml)
	if _, ready, _, e := s.llama.status(); !ready {
		t.Fatalf("not loaded: %s", e)
	}
	t.Setenv("OUTPOST_FAKE_NEEDS_HELPERS", "1")
	sent := recordNodeSends(t, s.Node)
	s.llama.mu.Lock()
	srv := s.llama.srv
	s.llama.mu.Unlock()
	bad.Store(calls.Load() + 2) // the probe passes, and the server that follows is turned away
	_ = srv.cmd.Process.Kill()
	waitFor(t, func() bool {
		s.llama.mu.Lock()
		defer s.llama.mu.Unlock()
		return calls.Load() > bad.Load() && s.llama.srv != nil && s.llama.srv != srv && s.llama.ready
	})
	if st := statusesOf(sent(), "model.load"); slices.ContainsFunc(st, func(x string) bool { return strings.HasPrefix(x, "failed") }) {
		t.Errorf("the controller heard %q", st)
	}
}

// onlyGreets is an RPC server that llama-server cannot agree with: it hears the greeting and hangs up.
func onlyGreets(c net.Conn) {
	defer c.Close()
	if n, _ := c.Read(make([]byte, 1024)); n > 0 {
		_, _ = c.Write(make([]byte, 36))
	}
}

// The same when a crashed server is started again, which no load waits for.
func TestPoolRestartedWithoutItsHelperIsNotReady(t *testing.T) {
	was := helperPatience
	t.Cleanup(func() { helperPatience = was })
	for what, c := range map[string]struct {
		then func(net.Conn)
		want string
	}{
		"its RPC server ended":   {func(c net.Conn) { c.Close() }, "does not lend its memory now"},
		"it is on another build": {onlyGreets, helperAbsent},
	} {
		t.Run(what, func(t *testing.T) {
			s, ml, _ := poolNode(t, "")
			var bad atomic.Bool
			ml.RPCPeers = []RPCPeer{streamHelper(t, "tok", func(conn net.Conn) {
				if bad.Load() {
					c.then(conn)
					return
				}
				defer conn.Close()
				_, _ = io.Copy(conn, conn)
			})}
			ml.RPCPeers[0].Name = "a-helper"
			s.llama.load(ml)
			if _, ready, _, e := s.llama.status(); !ready {
				t.Fatalf("not loaded: %s", e)
			}
			sent := recordNodeSends(t, s.Node)
			helperPatience = 0
			bad.Store(true)
			s.llama.mu.Lock()
			srv := s.llama.srv
			s.llama.mu.Unlock()
			_ = srv.cmd.Process.Kill()
			waitFor(t, func() bool {
				return slices.ContainsFunc(statusesOf(sent(), "model.load"), func(st string) bool {
					return strings.HasPrefix(st, "failed") && strings.Contains(st, "a-helper") && strings.Contains(st, c.want)
				})
			})
			if _, ready, _, _ := s.llama.status(); ready {
				t.Error("it is ready without its helper")
			}
		})
	}
}

func TestRepeatedAnswers(t *testing.T) {
	for s, want := range map[string]string{
		"":                             "",
		"OK":                           "",
		"23":                           "",
		"0000":                         "",
		strings.Repeat("@", 48):        "@",
		strings.Repeat("GGGG ", 12):    "GGGG ",
		strings.Repeat("the and ", 10): "the and ",
		"The list says that shelf 3 holds 23 boxes, so 23.": "",
	} {
		if got := repeatedPiece(s); got != want {
			t.Errorf("repeatedPiece(%q) = %q, want %q", s, got, want)
		}
	}
	long := poolLongText(poolLongWords)
	if !strings.Contains(long, "Shelf 3 holds "+poolLongAnswer+" boxes") {
		t.Error("the long text does not hold the answer the test expects")
	}
	if n := len(strings.Fields(long)); n < poolLongWords-50 || n > poolLongWords+50 {
		t.Errorf("the long question has %d words", n)
	}
	if poolLongFor(2048) >= 1000 || poolLongFor(0) != poolLongWords || poolLongFor(1<<20) != poolLongWords {
		t.Error("the long question does not fit a small context")
	}
}
