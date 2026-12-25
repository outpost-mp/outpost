package main

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// answersOnlyOn makes the node's model server crash over a question unless it runs one of builds, and says so in the
// next report, as a node does.
func (g *loadNode) answersOnlyOn(t *testing.T, crash string, builds ...string) {
	t.Helper()
	c := g.c
	c.waiters, c.jobs = map[string]chan *JobResult{}, map[string]*JobRec{}
	c.nodes[g.id].LoadPrefs = &ModelLoad{Name: "m"}
	was := newBuildSettle
	newBuildSettle = 5 * time.Second
	t.Cleanup(func() { newBuildSettle = was })
	crashes := 3 // from before this load
	report := func(ready bool) {
		hb := Heartbeat{LoadedModel: "m", InferenceRdy: ready, ServerCrashes: crashes}
		if crashes > 3 {
			hb.LastCrash = crash
		}
		b, _ := json.Marshal(hb)
		c.handleNodeMessage(g.id, &Envelope{Type: "node.heartbeat", Body: b})
	}
	report(false)
	g.mu.Lock()
	defer g.mu.Unlock()
	g.answer["model.load"] = func(json.RawMessage) {
		report(true)
		g.report("model.load", "m", "ready", "")
	}
	g.answer["job.dispatch"] = func(b json.RawMessage) {
		var job JobDispatch
		json.Unmarshal(b, &job)
		c.mu.Lock()
		on := c.nodes[g.id].Hello.Runtime.Build
		ch := c.waiters[job.JobID]
		c.mu.Unlock()
		if slices.Contains(builds, on) {
			ch <- &JobResult{Status: "succeeded", Output: json.RawMessage(`{"text":"OK"}`)}
			return
		}
		ch <- &JobResult{Status: "failed", Error: errf("inference_unavailable", true, "connection reset")}
		crashes++
		report(false)
	}
}

func loadsAndInstalls(g *loadNode) []string {
	return slices.DeleteFunc(g.told(), func(s string) bool { return strings.HasPrefix(s, "job.") })
}

// A build that loads the model and crashes over the first question used to stay: every question crashed it again.
func TestNewBuildThatCrashesOnTheFirstQuestionIsTakenBack(t *testing.T) {
	c, g, v := rollbackFixture(t)
	g.answersOnlyOn(t, "m: llama-server exited (signal: aborted)", "b200")
	if err := runLoad(t, c, ModelLoad{Name: "m"}); err != nil {
		t.Fatal(err)
	}
	if got, want := loadsAndInstalls(g), []string{"runtime.install b300", "model.load m", "runtime.install b200", "model.load m"}; !slices.Equal(got, want) {
		t.Errorf("the node was sent %v, want %v", got, want)
	}
	if msg := c.runtimeBlocked("a", v, "b300"); !strings.Contains(msg, "crashed while m was answering") {
		t.Errorf("b300 is not held off: %q", msg)
	}
	waitFor(t, func() bool { return notified(c, "update_failed") == 1 })
}

// When the older build crashes over nothing, but cannot run the model, the person keeps the newer build and the model.
func TestNewBuildThatCrashesStaysWhenTheOldOneCannotLoad(t *testing.T) {
	c, g, v := rollbackFixture(t)
	g.answersOnlyOn(t, "m: llama-server exited (signal: aborted)")
	load := g.answer["model.load"]
	g.answer["model.load"] = func(b json.RawMessage) {
		c.mu.Lock()
		on := c.nodes["a"].Hello.Runtime.Build
		c.mu.Unlock()
		if on == "b200" {
			g.report("model.load", "m", "failed", "llama-server exited (1): unknown model architecture")
			return
		}
		load(b)
	}
	if err := runLoad(t, c, ModelLoad{Name: "m"}); err != nil {
		t.Fatal(err)
	}
	if got, want := loadsAndInstalls(g), []string{"runtime.install b300", "model.load m", "runtime.install b200", "model.load m", "runtime.install b300", "model.load m"}; !slices.Equal(got, want) {
		t.Errorf("the node was sent %v, want %v", got, want)
	}
	if c.runtimeBlocked("a", v, "b300") != "" || notified(c, "update_failed") != 0 {
		t.Error("the newer build is held off although the node runs it")
	}
}

// A question that fails for another reason, and a machine without room, say nothing about the build.
func TestNewBuildStaysWithoutACrashOfItsOwn(t *testing.T) {
	for _, crash := range []string{"m: " + noRAMText, "other: llama-server exited (1)", "m: llama-server exited (signal: killed): ",
		"m: llama-server exited (1): ggml_vulkan: vk::Device::allocateMemory: ErrorOutOfDeviceMemory"} {
		c, g, _ := rollbackFixture(t)
		g.answersOnlyOn(t, crash)
		newBuildSettle = 300 * time.Millisecond
		if err := runLoad(t, c, ModelLoad{Name: "m"}); err != nil {
			t.Fatal(err)
		}
		if got, want := loadsAndInstalls(g), []string{"runtime.install b300", "model.load m"}; !slices.Equal(got, want) {
			t.Errorf("%s: the node was sent %v, want %v", crash, got, want)
		}
	}
}

// After the first answer the build is watched for a few more: people ask harder questions than the check does.
func TestNewBuildIsWatchedForItsFirstAnswers(t *testing.T) {
	setup := func() (*Controller, *loadNode, func(string)) {
		c, g, _ := rollbackFixture(t)
		c.pipelines = map[string]*pipeline{}
		g.answersOnlyOn(t, "", "b200", "b300")
		if err := runLoad(t, c, ModelLoad{Name: "m"}); err != nil {
			t.Fatal(err)
		}
		if w := c.peekLiveLocked("a").newBuild; w == nil || w.answers != 1 || w.asking {
			t.Fatalf("not watched after the first answer: %+v", w)
		}
		return c, g, func(crash string) {
			heartbeat(t, c, "a", Heartbeat{LoadedModel: "m", ServerCrashes: 4, LastCrash: crash})
		}
	}
	stays := func(what string, c *Controller, g *loadNode) {
		t.Helper()
		time.Sleep(200 * time.Millisecond)
		if got := loadsAndInstalls(g); len(got) != 2 {
			t.Errorf("%s: %v", what, got)
		}
	}

	c, g, crash := setup()
	crash("m: llama-server exited (signal: aborted)")
	waitFor(t, func() bool { return notified(c, "update_failed") == 1 })
	if got, want := loadsAndInstalls(g), []string{"runtime.install b300", "model.load m", "runtime.install b200", "model.load m"}; !slices.Equal(got, want) {
		t.Errorf("the node was sent %v, want %v", got, want)
	}
	waitFor(t, func() bool { c.mu.Lock(); defer c.mu.Unlock(); return c.pipelines["a"] == nil })

	c, g, crash = setup()
	for range newBuildAnswers - 1 {
		c.newBuildAnswered("a")
	}
	crash("m: llama-server exited (signal: aborted)")
	stays("a crash after enough answers", c, g)

	c, g, crash = setup()
	c.nodes["a"].LoadPrefs = nil
	crash("m: llama-server exited (signal: aborted)")
	stays("a model that was unloaded", c, g)

	c, g, crash = setup()
	c.pipelines["a"] = newPipeline(func() {})
	crash("m: llama-server exited (signal: aborted)")
	stays("another setup under way", c, g)
	delete(c.pipelines, "a")

	// A copy of files to the node is no setup of a model: the crash after it counts.
	c, g, crash = setup()
	c.pipelines["a"] = &pipeline{release: true}
	crash("m: llama-server exited (signal: aborted)")
	stays("files being copied to it", c, g)
	delete(c.pipelines, "a")
	heartbeat(t, c, "a", Heartbeat{LoadedModel: "m", ServerCrashes: 5, LastCrash: "m: llama-server exited (signal: aborted)"})
	waitFor(t, func() bool { return notified(c, "update_failed") == 1 })
	waitFor(t, func() bool { c.mu.Lock(); defer c.mu.Unlock(); return c.pipelines["a"] == nil })

	// Outpost restarted there: its count starts again, and the next crash counts.
	c, g, _ = setup()
	heartbeat(t, c, "a", Heartbeat{LoadedModel: "m"})
	stays("a lower count", c, g)
	heartbeat(t, c, "a", Heartbeat{LoadedModel: "m", ServerCrashes: 1, LastCrash: "m: llama-server exited (signal: aborted)"})
	waitFor(t, func() bool { return notified(c, "update_failed") == 1 })
	waitFor(t, func() bool { c.mu.Lock(); defer c.mu.Unlock(); return c.pipelines["a"] == nil })

	// Another load on the same build is watched on; one on another build, or pooled, is not.
	c, _, _ = setup()
	if w := c.watchNewBuild("a", ModelLoad{Name: "n"}, nil); w == nil || w.ml.Name != "n" {
		t.Errorf("the next model on the new build is not watched: %+v", w)
	}
	if c.watchNewBuild("a", ModelLoad{Name: "n", RPCPeers: []RPCPeer{{}}}, nil) != nil || c.peekLiveLocked("a").newBuild != nil {
		t.Error("a pooled model is watched")
	}
}

// A trial that this node was given later, and has not installed, is not blamed for a crash of the build before it.
func TestCrashFailsOnlyTheTrialOfItsOwnBuild(t *testing.T) {
	c, g, v := rollbackFixture(t)
	g.answersOnlyOn(t, "", "b200", "b300")
	if err := runLoad(t, c, ModelLoad{Name: "m"}); err != nil {
		t.Fatal(err)
	}
	c.rtCache.stMu.Lock()
	st := c.settledLockedLoad().track(v)
	st.Trial, st.TrialNode = "b310", "a"
	c.rtCache.stMu.Unlock()
	heartbeat(t, c, "a", Heartbeat{LoadedModel: "m", ServerCrashes: 4, LastCrash: "m: llama-server exited (signal: aborted)"})
	waitFor(t, func() bool { return c.runtimeBlocked("a", v, "b300") != "" })
	waitFor(t, func() bool { c.mu.Lock(); defer c.mu.Unlock(); return c.pipelines["a"] == nil })
	if c.settledFailed(v, "b310") {
		t.Error("b310 was given up, and it never ran")
	}
}

// An unload during the first question ends the load: it is not reported as done.
func TestUnloadDuringTheFirstQuestion(t *testing.T) {
	c, g, _ := rollbackFixture(t)
	g.answersOnlyOn(t, "", "b300")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	g.mu.Lock()
	g.answer["job.dispatch"] = func(json.RawMessage) { cancel() }
	g.mu.Unlock()
	if err := c.loadPipeline(ctx, "a", ModelLoad{Name: "m"}); !errors.Is(err, context.Canceled) {
		t.Errorf("the load says %v", err)
	}
}

// The controller reads a crash from what the node really reports about a server that died while it was in use.
func TestNodeReportsACrashAsTheControllerReadsIt(t *testing.T) {
	s := newStartNode(t)
	s.model("m", "m.gguf")
	s.llama.load(ModelLoad{Name: "m", GPULayers: "0"})
	s.llama.mu.Lock()
	cmd := s.llama.cmd
	s.llama.mu.Unlock()
	if cmd == nil {
		t.Fatal("not loaded")
	}
	_ = cmd.Process.Signal(syscall.SIGABRT)
	waitFor(t, func() bool { s.Node.mu.Lock(); defer s.Node.mu.Unlock(); return s.crashes == 1 })
	s.Node.mu.Lock()
	said := s.lastCrash
	s.Node.mu.Unlock()
	if !strings.HasPrefix(said, "m: ") || crashOfNoRoom(said) {
		t.Errorf("the controller would not take %q for a crash of the build", said)
	}
	s.llama.stop()
}

// Going back after a failed load waited for words that no node says before its server is ready, so it never happened.
// This takes them from the real node code with a server that ends at the start.
func TestNodeReportsAFailedLoadAsTheControllerReadsIt(t *testing.T) {
	s := newStartNode(t)
	s.model("m", "m.gguf")
	s.write("refuse", "-m\n") // it says so and ends, whatever the settings
	sent := recordNodeSends(t, s.Node)
	s.llama.load(ModelLoad{Name: "m", GPULayers: "0"})
	var said string
	waitFor(t, func() bool {
		for _, st := range statusesOf(sent(), "model.load") {
			if strings.HasPrefix(st, "failed") {
				said = st
			}
		}
		return said != ""
	})
	if !loadBuildFault(errors.New(said)) {
		t.Errorf("the controller would not go back a build after %q", said)
	}
	for text, want := range map[string]bool{
		loadLimitErr(time.Hour, readyStuck, true).Error():            true,
		loadLimitErr(time.Hour, 0, true).Error():                     false,
		"llama-server stopped while loading: ErrorOutOfDeviceMemory": false,
		noRAMText: false,
	} {
		if loadBuildFault(errors.New(text)) != want {
			t.Errorf("%q: %v", text, !want)
		}
	}
}
