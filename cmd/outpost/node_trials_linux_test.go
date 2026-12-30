package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// personAsks is a question that the timed stand-in (runTimedLlamaServer) answers slowly, with "hello".
const personAsks = "a person's question"

func askPerson(l *llamaMgr) (string, *ErrInfo) {
	var text strings.Builder
	_, e := l.chatT(context.Background(), InferenceSpec{Model: "m", Messages: []ChatMessage{{Role: "user", Content: personAsks}}},
		func(_ bool, w string) { text.WriteString(w) }, nil, nil)
	return text.String(), e
}

// A question that comes while the node tries another way to run the model is refused for now, or answered to its end.
// It was taken, and cut off when the node stopped that server to go back to the first one.
func TestTrialDoesNotCutAnAnswer(t *testing.T) {
	for _, tc := range []struct {
		name, word string
		node       func(t *testing.T) (*startNode, ModelLoad)
	}{
		{"drafting", specTypeNgram, func(t *testing.T) (*startNode, ModelLoad) {
			s := newCardNode(t, 0, "ubuntu-x64", "--spec-type none|"+specTypeNgram)
			s.model("m", "m.gguf")
			return s, ModelLoad{Name: "m", Ctx: 512, GPULayers: "0"}
		}},
		{"experts", moeCacheFitFlag, func(t *testing.T) (*startNode, ModelLoad) {
			s := newCardNode(t, 1, "ubuntu-vulkan-x64-vulkan", moeCacheFitFlag)
			s.expertModel(t, "m")
			return s, ModelLoad{Name: "m", Ctx: 512}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, ml := tc.node(t)
			sent := recordNodeSends(t, s.Node)
			s.write("speeds", "10 -\n")
			s.write("hold", tc.word)
			loaded := make(chan bool, 1)
			go func() { loaded <- s.llama.load2(ml) }()
			waitFor(t, func() bool { return fileExists(filepath.Join(s.dir, "held")) })
			if m, ready, _, _ := s.llama.status(); m != "m" || ready {
				t.Errorf("during the trial the node says %q, ready %v", m, ready)
			}
			answered := make(chan struct{})
			go func() {
				defer close(answered)
				if text, e := askPerson(s.llama); e == nil && text != "hello" || e != nil && (!e.Retryable || text != "") {
					t.Errorf("the answer was %q, %v", text, e)
				}
			}()
			select {
			case <-answered:
			case <-time.After(300 * time.Millisecond): // it was taken
			}
			os.Remove(filepath.Join(s.dir, "hold"))
			<-answered
			if !<-loaded {
				t.Error("the load says that it was replaced")
			}
			if text, e := askPerson(s.llama); e != nil || text != "hello" {
				t.Errorf("after the load: %q, %v", text, e)
			}
			if _, ready, _, _ := s.llama.status(); !ready {
				t.Error("not ready after the load")
			}
			waitUntil(t, "the controller to hear that the model is ready", func() bool {
				st := statusesOf(sent(), "model.load")
				return len(st) > 0 && st[len(st)-1] == "ready"
			})
		})
	}
}

// A question that was taken before the trial began is answered, and the trial is left for another time.
func TestTrialWaitsForNoAnswerThatHasBegun(t *testing.T) {
	s := newCardNode(t, 0, "ubuntu-x64", "--spec-type none|"+specTypeNgram)
	s.model("m", "m.gguf")
	s.write("speeds", "30 "+specTypeNgram+"\n10 -\n")
	answered := make(chan struct{})
	s.llama.pause = once("load:started", func() {
		taken := make(chan struct{})
		go func() {
			waitFor(t, func() bool { _, _, busy, _ := s.llama.status(); return busy == 1 })
			close(taken)
		}()
		go func() {
			defer close(answered)
			if text, e := askPerson(s.llama); e != nil || text != "hello" {
				t.Errorf("the answer was %q, %v", text, e)
			}
		}()
		<-taken
	})
	if l := s.loads(t, ModelLoad{Name: "m", Ctx: 512, GPULayers: "0"}); len(l) != 1 {
		t.Errorf("starts: %q", l)
	}
	<-answered
	waitFor(t, func() bool { _, _, busy, _ := s.llama.status(); return busy == 0 })
}

// benchNode has a small model for the speed check of its card and a llama-bench that writes its number into "bench" and
// runs until "go" is there.
func benchNode(t *testing.T) (s *startNode, runs func() []int) {
	t.Helper()
	fakeDRM(t, []map[string]string{{"vendor": "0x1002", "mem_info_vram_total": "17179869184"}})
	s = newStartNode(t)
	s.hello() // the card is noted now: a timing says hello when it ends, and that one must not write after the test
	s.rt.Variant = "linux-x64-vulkan"
	s.script("llama-bench", `echo $$ >> "$d/bench"; while [ ! -e "$d/go" ]; do sleep 0.05; done; echo '[{"n_gen":32,"avg_ts":20}]'`)
	s.model("little", "little.gguf")
	s.manifest("little", ModelFile{Path: "little.gguf", Bytes: 9 << 30})
	t.Cleanup(func() { s.write("go", ""); time.Sleep(100 * time.Millisecond) })
	return s, func() (pids []int) {
		b, _ := os.ReadFile(filepath.Join(s.dir, "bench"))
		for _, f := range strings.Fields(string(b)) {
			pid, _ := strconv.Atoi(f)
			pids = append(pids, pid)
		}
		return pids
	}
}

func alive(pid int) bool { return syscall.Kill(pid, 0) == nil }

// The program that times the card must not outlive the node: after an update the next node found the card full. And a
// timing that was cut off says nothing about the card.
func TestGPUCheckEndsWithTheNode(t *testing.T) {
	s, runs := benchNode(t)
	done := make(chan struct{})
	go func() { defer close(done); s.ensureGPUCheck(s.rt, "little", false, notOver) }()
	waitFor(t, func() bool { return len(runs()) == 1 })
	s.stopServers(false)
	if alive(runs()[0]) {
		t.Error("llama-bench runs on after the node stopped its programs")
	}
	s.write("go", "")
	<-done
	if n := len(runs()); n != 1 {
		t.Errorf("%d runs, want no other after the stop", n)
	}
	if fileExists(s.gpuCheckFile()) || len(s.gpuTrials(detectHardware().checkGPUs())) != 0 {
		t.Error("a timing that was cut off was written down")
	}
}

// Two loads that come one after the other time the card once: two timings at once slow each other down.
func TestGPUCheckRunsOnceForTwoLoads(t *testing.T) {
	s, runs := benchNode(t)
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if c := s.ensureGPUCheck(s.rt, "little", false, notOver); c == nil || c.GPUTPS != 20 {
				t.Errorf("got %+v", c)
			}
		}()
	}
	waitFor(t, func() bool { return len(runs()) > 0 })
	time.Sleep(300 * time.Millisecond) // the other one would have begun by now
	s.write("go", "")
	wg.Wait()
	if n := len(runs()); n != 2 {
		t.Errorf("%d runs, want one for the processor and one for the card", n)
	}
}

// NVIDIA's tool gives nothing: the size of the only NVIDIA card is known from Vulkan, also beside a card of another make.
func TestOnlyNvidiaCardKeepsItsSizeBesideAnother(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "vulkaninfo"), []byte("#!/bin/sh\ncat <<'X'\n"+nvidiaInfo+"\nX\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	swap(t, nvidiaSMIRun, func() map[string]nvidiaStat { return nil })
	fakeDRM(t, []map[string]string{{"vendor": "0x10de"}, {"vendor": "0x1002", "mem_info_vram_total": "8589934592"}})
	hw := detectHardware()
	if len(hw.GPUs) != 2 {
		t.Fatalf("GPUs: %+v, unusable %+v, %q, smi %q", hw.GPUs, hw.Unusable, hw.GPUTrouble, smiSays())
	}
	for _, g := range hw.GPUs {
		if g.Vendor == "nvidia" && g.VRAMBytes == 0 {
			t.Errorf("the card is planned as one without memory: %+v", hw.GPUs)
		}
	}
}

func notOver() bool { return false }

// A newer load does not wait for the timing that an older one began: that one ends, and nothing is written down.
func TestReplacedLoadEndsItsGPUCheck(t *testing.T) {
	s, runs := benchNode(t)
	b, _ := json.Marshal(s.rt)
	if err := os.WriteFile(filepath.Join(s.llamaDir(), "current.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	s.model("m", "m.gguf")
	loaded := make(chan bool, 1)
	go func() { loaded <- s.llama.load2(ModelLoad{Name: "m"}) }()
	waitFor(t, func() bool { return len(runs()) == 1 })
	s.llama.stopIf(s.llama.begin()) // an unload
	select {
	case ok := <-loaded:
		if ok {
			t.Error("the load does not say that it was replaced")
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the load still waits for its timing")
	}
	if alive(runs()[0]) || len(runs()) != 1 || fileExists(s.gpuCheckFile()) {
		t.Errorf("runs %v, or a result was written down", runs())
	}
	if l := s.started(); len(l) != 1 || l[0] != "" {
		t.Errorf("a server was started: %q", l)
	}
}
