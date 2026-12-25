package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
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
		s.llama.load(ml)
		a := asked()
		n, _ := strconv.Atoi(a[len(a)-1])
		return n
	}
	full := size()
	poolSlow = 0
	if short := size(); short == 0 || short*3 > full {
		t.Errorf("the text went from %d to %d bytes", full, short)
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
