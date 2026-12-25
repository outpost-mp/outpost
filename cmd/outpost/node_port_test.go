package main

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

// Another program takes the port between Outpost choosing it and the server opening it (docs/roadmap/taken-ports.md).
// The chat model's server has the same tests in node_timing_test.go.

// portHolders are the programs that may have the port: one that answers nothing, and one that says yes to everything,
// so that it also looks like a server that is ready.
var portHolders = map[string]http.HandlerFunc{
	"silent": func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNotFound) },
	"yes":    func(w http.ResponseWriter, r *http.Request) {},
}

// takePorts makes the node choose the port of a running program the first few times. It returns the count of choices.
func takePorts(t *testing.T, n *Node, h http.HandlerFunc, times int32) *atomic.Int32 {
	t.Helper()
	other := httptest.NewServer(h)
	t.Cleanup(other.Close)
	asked := new(atomic.Int32)
	n.pickPort = func() (int, error) {
		if asked.Add(1) <= times {
			return other.Listener.Addr().(*net.TCPAddr).Port, nil
		}
		return freePort()
	}
	return asked
}

func TestSmallServersGoOnWhenTheirPortIsTaken(t *testing.T) {
	for name, h := range portHolders {
		s := newStartNode(t)
		s.model("small", "small.gguf")
		s.embed = newEmbedMgr(s.Node)
		t.Cleanup(s.embed.stop)
		if name == "yes" { // slow to open its port: the other program is asked first
			s.script("llama-server", `sleep 1; exec "$d/real/llama-server" "$@"`)
		}
		asked := takePorts(t, s.Node, h, 2)
		port, ei := s.embed.ensure(context.Background(), "small")
		if ei != nil || asked.Load() != 3 {
			t.Fatalf("%s: after %d ports: %v", name, asked.Load(), ei)
		}
		if again, ei := s.embed.ensure(context.Background(), "small"); ei != nil || again != port || asked.Load() != 3 {
			t.Errorf("%s: the running server was not used again: port %d then %d, %v", name, port, again, ei)
		}
		s.embed.stop()
		asked = takePorts(t, s.Node, h, 99) // not for ever
		if _, ei := s.embed.ensure(context.Background(), "small"); ei == nil || !ei.Retryable || !strings.Contains(ei.Message, portTaken) || asked.Load() != maxPorts {
			t.Errorf("%s: after %d ports: %v", name, asked.Load(), ei)
		}
	}
}

func TestPictureServerGoesOnWhenItsPortIsTaken(t *testing.T) {
	for _, old := range []bool{false, true} { // an older build ends without a word about the port
		n := sdTestNode(t, "b1")
		if old {
			writeAt(t, filepath.Join(n.sdDir(), "b1-linux-x64-cpu", "old"), "")
		}
		asked := takePorts(t, n, portHolders["silent"], 2)
		if res, _ := runGenJob(t, n, fluxSpec()); res.Status != "succeeded" || asked.Load() != 3 {
			t.Fatalf("old build %v: after %d ports: %+v %v", old, asked.Load(), res, res.Error)
		}
		n.sd.stop()
		asked = takePorts(t, n, portHolders["silent"], 99)
		if res, _ := runGenJob(t, n, fluxSpec()); res.Status != "failed" || res.Error == nil || !res.Error.Retryable ||
			!strings.Contains(res.Error.Message, errPortTaken.Error()) || asked.Load() != maxPorts {
			t.Errorf("old build %v: after %d ports: %+v %v", old, asked.Load(), res, res.Error)
		}
	}
	// A server that ends for another reason is started once.
	n := sdTestNode(t, "b1")
	writeAt(t, filepath.Join(n.sdDir(), "b1-linux-x64-cpu", "crash"), "")
	asked := takePorts(t, n, nil, 0)
	if res, _ := runGenJob(t, n, fluxSpec()); res.Status != "failed" || asked.Load() != 1 {
		t.Errorf("a crash: %d starts, %+v", asked.Load(), res)
	}
}

func TestVLLMGoesOnWhenItsPortIsTaken(t *testing.T) {
	n := vllmNode(t)
	for _, v := range []string{"0.35.0", "0.36.0"} {
		if err := n.vllm.doInstall(EngineInstall{Engine: engineVLLM, Version: v}); err != nil {
			t.Fatal(err)
		}
	}
	hfFolder(t, n, "m")
	ml := ModelLoad{Name: "m", Engine: engineVLLM}
	// Not for ever, and not held against a version that has not served a model yet: that one would be deleted.
	asked := takePorts(t, n, portHolders["silent"], maxPorts)
	vload(n, ml)
	if hb := n.buildHeartbeat(); hb.InferenceRdy || asked.Load() != maxPorts || !vllmPortTaken(hb.LlamaError) {
		t.Errorf("after %d ports: %+v", asked.Load(), hb)
	}
	if rec, _ := n.vllm.installed(); rec == nil || rec.Version != "0.36.0" {
		t.Errorf("in use after a taken port: %+v, want the version that was", rec)
	}
	for name, h := range portHolders {
		asked = takePorts(t, n, h, 2)
		vload(n, ml)
		if hb := n.buildHeartbeat(); hb.LoadedModel != "m" || !hb.InferenceRdy || hb.LlamaError != "" || asked.Load() != 3 {
			t.Errorf("%s: after %d ports: %+v", name, asked.Load(), hb)
		}
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.crashes != 0 {
		t.Errorf("counted as a crash: %s", n.lastCrash)
	}
}

func TestRPCServerGoesOnWhenItsPortIsTaken(t *testing.T) {
	n, bin := fakeRPCNode(t)
	r := n.rpc
	look, looks, held := rpcPortFree, 0, net.Listener(nil)
	rpcPortFree = func(host string, p int) bool {
		if !look(host, p) {
			return false
		}
		if looks++; looks == 1 { // free when Outpost looked, taken right after
			var err error
			if held, err = net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(p))); err != nil {
				t.Error(err)
			}
		}
		return true
	}
	defer func() {
		rpcPortFree = look
		if held != nil {
			held.Close()
		}
	}()
	if err := r.launch(bin, rpcConfig{Host: "127.0.0.1", Threads: 1, TLS: true}, 0, r.gen); err != nil {
		t.Fatal(err)
	}
	defer r.stop(false)
	r.mu.Lock()
	target := r.target
	r.mu.Unlock()
	if looks != 2 || target == "" || target == held.Addr().String() {
		t.Errorf("after %d looks it lends at %q; the other program has %s", looks, target, held.Addr())
	}
	// The error of a port that stays taken says so.
	r.stop(false)
	port := held.Addr().(*net.TCPAddr).Port
	rpcPortFree = func(_ string, p int) bool { return p == port }
	if err := r.launch(bin, rpcConfig{Host: "127.0.0.1", Threads: 1, TLS: true}, 0, r.gen); !errors.Is(err, errPortTaken) {
		t.Errorf("a port that stays taken: %v", err)
	}
}
