//go:build linux

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// serversLeft are the model servers this node (the test) runs right now, by pid.
func serversLeft(root string) []string {
	var out []string
	ents, _ := os.ReadDir("/proc")
	for _, e := range ents {
		if _, err := strconv.Atoi(e.Name()); err != nil {
			continue
		}
		b, _ := os.ReadFile("/proc/" + e.Name() + "/cmdline") // empty for one that has ended and waits to be reaped
		if s := strings.ReplaceAll(string(b), "\x00", " "); strings.HasPrefix(s, root) && strings.Contains(s, "--port") {
			out = append(out, e.Name()+" "+s)
		}
	}
	return out
}

// TestRandomRequestsForTheCard sends a node lists of random requests for its graphics card, close together: loads for
// both engines, unloads, chats, pictures, lending, idle unloads. However they fall, at the end no more than one engine
// has a model, no program runs that nobody knows, and the last load or unload is what counts. OUTPOST_SEED plays one
// list, OUTPOST_ROUNDS more of them.
func TestRandomRequestsForTheCard(t *testing.T) {
	n := vllmNode(t)
	n.sd = &sdMgr{n: n}
	rt := filepath.Join(n.dataDir, "fake", "llama-server")
	os.MkdirAll(filepath.Dir(rt), 0o755)
	if err := os.Symlink(os.Args[0], rt); err != nil {
		t.Skip(err)
	}
	os.MkdirAll(n.llamaDir(), 0o755)
	b, _ := json.Marshal(runtimeRecord{ServerPath: rt, RuntimeInfo: RuntimeInfo{Build: "b200"}})
	os.WriteFile(filepath.Join(n.llamaDir(), "current.json"), b, 0o644)
	s := &startNode{Node: n}
	s.model("a", "a.gguf")
	s.model("b", "b.gguf")
	hfFolder(t, n, "v")
	hfFolder(t, n, "w")
	if err := n.vllm.doInstall(EngineInstall{Engine: engineVLLM, Version: vllmVersion}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { n.llama.stop() })

	seed, rounds := time.Now().UnixNano()%1e6, 12
	if v, err := strconv.ParseInt(os.Getenv("OUTPOST_SEED"), 10, 64); err == nil {
		seed, rounds = v, 1
	}
	if v, err := strconv.Atoi(os.Getenv("OUTPOST_ROUNDS")); err == nil {
		rounds = v
	}
	for i := range int64(rounds) {
		rnd := rand.New(rand.NewSource(seed + i))
		var log []string
		var wg sync.WaitGroup
		run := func(what string, f func()) {
			log = append(log, what)
			wg.Add(1)
			go func() { defer wg.Done(); f() }()
		}
		// As the reader of the connection does it: the ticket at once, the work beside it.
		load := func(name string) {
			n.vllm.forget()
			if ml := (ModelLoad{Name: name, Ctx: 2048}); name == "v" || name == "w" {
				ml.Engine = engineVLLM
				ticket := n.beginBoth()
				run("load "+name, func() { n.vllm.load(ml, ticket) })
			} else {
				ml.GPULayers = "0"
				ticket := n.llama.beginLoad(name)
				run("load "+name, func() { n.loadAsked(ml, ticket) })
			}
		}
		unload := func() {
			n.vllm.forget()
			ticket := n.beginBoth()
			run("unload", func() { n.unloadAsked(ticket) })
		}
		models := []string{"a", "b", "v", "w"}
		ask := InferenceSpec{Messages: []ChatMessage{{Role: "user", Content: "hi"}}}
		others := rnd.Intn(2) == 0 // also requests that can refuse a load, or come back to a model by themselves
		for range 2 + rnd.Intn(6) {
			switch k := rnd.Intn(12); {
			case k < 5 || !others && k < 9:
				load(models[rnd.Intn(4)])
			case k < 6 || !others:
				unload()
			case k < 8:
				run("chat", func() { _, _ = n.llama.chatT(context.Background(), ask, func(bool, string) {}, nil, nil) })
			case k < 9:
				run("vLLM chat", func() {
					_, _ = n.vllm.chat(context.Background(), ask, func(bool, string) {}, nil, nil)
				})
			case k < 10:
				run("picture", func() { _, _ = n.takeGPU(gpuPicture, 0) })
			case k < 11:
				run("lend", func() { _, _ = n.takeGPU(gpuLend, 0) })
			default:
				run("idle", func() {
					n.llama.setIdleAfter(time.Second)
					n.vllm.setIdle(time.Second)
					n.llama.idleCheck(time.Now().Add(time.Hour))
					n.vllm.idleCheck(time.Now().Add(time.Hour))
				})
			}
			if rnd.Intn(3) > 0 {
				time.Sleep(time.Duration(rnd.Intn(150)) * time.Millisecond)
			}
		}
		last := ""
		if !others {
			if last = models[rnd.Intn(4)]; rnd.Intn(4) == 0 {
				last = ""
				unload()
			} else {
				load(last)
			}
		}
		done := make(chan struct{})
		go func() { wg.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(60 * time.Second):
			t.Fatalf("OUTPOST_SEED=%d (%s): not finished after a minute", seed+i, strings.Join(log, ", "))
		}
		var wrong []string
		chat, v := n.llama.look(), n.vllm.modelName()
		if chat.model != "" && v != "" {
			wrong = append(wrong, fmt.Sprintf("both engines have a model: %s and %s", chat.model, v))
		}
		want := 0
		if chat.state.running() || n.vllm.running() {
			want = 1
		}
		if left := serversLeft(n.dataDir); len(left) != want {
			wrong = append(wrong, fmt.Sprintf("%d servers run, %d known: %s", len(left), want, strings.Join(left, " | ")))
		}
		if !others {
			auto := ""
			if ml := n.savedAutoload(); ml != nil {
				auto = ml.Name
			}
			if got := firstNonEmpty(chat.model, v); got != last || auto != last {
				wrong = append(wrong, fmt.Sprintf("the last request asked for %q; the node has %q and loads %q at its next start (%s %s)", last, got, auto, chat.lastErr, n.vllm.lastError()))
			}
		}
		if len(wrong) > 0 {
			t.Errorf("OUTPOST_SEED=%d (%s):\n%s", seed+i, strings.Join(log, ", "), strings.Join(wrong, "\n"))
		}
	}
}
