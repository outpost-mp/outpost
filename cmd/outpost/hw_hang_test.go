//go:build linux

package main

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// scriptTool is a hwTool that runs a shell script.
func scriptTool(t *testing.T, limit, quiet time.Duration, body string) (tool *hwTool, runs func() int, dir string) {
	t.Helper()
	dir = t.TempDir()
	p := filepath.Join(dir, "smi")
	if err := os.WriteFile(p, []byte("#!/bin/sh\nd="+dir+"\necho x >> \"$d/runs\"\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return &hwTool{name: p, limit: limit, quiet: quiet}, func() int {
		b, _ := os.ReadFile(filepath.Join(dir, "runs"))
		return strings.Count(string(b), "x")
	}, dir
}

const oneCard = `echo "00000000:01:00.0, 8192, 1024, 37, 54, 120.5"`

// With a driver that hangs, a heartbeat used to wait for two queries for each card, and the node went offline.
func TestHangingNvidiaSMIDoesNotHoldTheHeartbeat(t *testing.T) {
	fakeDRM(t, []map[string]string{{"vendor": "0x10de"}, {"vendor": "0x10de"}, {"vendor": "0x10de"}})
	const limit = 2 * time.Second
	tool, runs, dir := scriptTool(t, limit, time.Hour, `[ -e "$d/well" ] || exec sleep 60; `+oneCard)
	s := newStatSampler()
	s.follow(linuxGPUDevices())
	swap(t, nvidiaSMIRun, func() map[string]nvidiaStat { return querySMI(tool) })

	begin := time.Now()
	if hb := s.sample(); len(hb.GPUUtilPct) != 3 {
		t.Fatalf("readings: %v", hb.GPUUtilPct)
	}
	if took := time.Since(begin); took > 2*limit || runs() != 1 {
		t.Errorf("a heartbeat waited %s for %d runs, want one run of at most %s", took, runs(), limit)
	}
	begin = time.Now()
	for range 5 {
		s.sample()
	}
	if took := time.Since(begin); took > limit || runs() != 1 {
		t.Errorf("the next five heartbeats took %s and started it %d times", took, runs()-1)
	}

	// It is tried again beside the heartbeats, and used once it answers.
	writeBytes(t, filepath.Join(dir, "well"), 1)
	tool.mu.Lock()
	tool.next = time.Now()
	tool.mu.Unlock()
	waitFor(t, func() bool { return s.sample().GPUUtilPct[0] == 37 })
	if runs() > 3+int(time.Since(begin)/(10*time.Millisecond)) {
		t.Errorf("%d runs", runs())
	}
}

// A program that is stuck in the driver does not end when it is killed.
func TestStuckToolIsNotStartedAgain(t *testing.T) {
	tool, runs, _ := scriptTool(t, time.Second, 0, oneCard)
	tool.hung, tool.running = true, 1 // it is still there, and its quiet time is over
	for range 3 {
		if out, hung := tool.ask(); out != "" || !hung {
			t.Fatalf("%q %v", out, hung)
		}
	}
	if tool.mu.Lock(); tool.running != 1 {
		t.Error("another one was started beside it")
	}
	tool.running = 0 // it ended at last
	tool.mu.Unlock()
	waitFor(t, func() bool { _, hung := tool.ask(); return !hung })
	if runs() == 0 {
		t.Error("never asked again")
	}
}

func TestToolThatFailsIsNotOneThatHangs(t *testing.T) {
	tool, runs, _ := scriptTool(t, 20*time.Second, time.Hour, `case "$*" in *power.draw*) echo "Field power.draw is not a valid field"; exit 2;; esac; echo "00000000:01:00.0, 8192, 1024, 37, 54"`)
	if got := querySMI(tool); got["0000:01:00.0"].UtilPct != 37 || runs() != 2 || tool.hangs() {
		t.Errorf("a driver that refuses the power query: %+v after %d runs", got, runs())
	}
	gone := &hwTool{name: filepath.Join(t.TempDir(), "none"), limit: 20 * time.Second, quiet: time.Hour}
	if got := querySMI(gone); got != nil || gone.hangs() {
		t.Errorf("no nvidia-smi: %+v, hangs %v", got, gone.hangs())
	}
}

func TestCardKeepsItsMemoryWhileNvidiaSMIHangs(t *testing.T) {
	const slot = "0000:77:00.0"
	t.Cleanup(func() { smiTotals.Delete(slot) })
	if got := nvidiaVRAMTotal(slot, map[string]nvidiaStat{slot: {TotalB: 8 << 30}}, false); got != 8<<30 {
		t.Fatal(got)
	}
	set := func(hung bool) {
		smiTool.mu.Lock()
		smiTool.hung, smiTool.next = hung, time.Now().Add(time.Hour)
		smiTool.mu.Unlock()
	}
	set(true)
	defer set(false)
	if got := nvidiaVRAMTotal(slot, nil, false); got != 8<<30 {
		t.Errorf("%d bytes while it hangs, want what it said before", got)
	}
	set(false)
	if got := nvidiaVRAMTotal(slot, nil, false); got != 0 {
		t.Errorf("%d bytes for a card nvidia-smi does not list", got)
	}
}

// The heartbeat on Windows never waits for nvidia-smi.
func TestNvidiaPowerIsReadBesideTheHeartbeat(t *testing.T) {
	var p nvidiaPower
	now := time.Now()
	asks, gate := make(chan struct{}, 10), make(chan struct{})
	ask := func() map[string]nvidiaStat {
		asks <- struct{}{}
		<-gate
		return map[string]nvidiaStat{"a": {PowerW: 100.26}, "b": {PowerW: 50}}
	}
	for range 3 {
		if w := p.now(now, ask); w != 0 { // does not wait for the gate
			t.Fatalf("%v W before any answer", w)
		}
	}
	<-asks
	close(gate)
	waitFor(t, func() bool { return p.now(now, ask) == 150.2 })
	if len(asks) != 0 {
		t.Error("asked again at once")
	}
	if w := p.now(now.Add(20*time.Second), ask); w != 150.2 || len(asks) != 0 {
		t.Errorf("20 s later: %v W, asked %d times", w, len(asks))
	}
	stuck := make(chan struct{})
	defer close(stuck)
	hang := func() map[string]nvidiaStat { <-stuck; return nil }
	if w := p.now(now.Add(time.Minute), hang); w != 150.2 {
		t.Errorf("a minute later, while it asks: %v W", w)
	}
	if w := p.now(now.Add(5*time.Minute), hang); w != 0 {
		t.Errorf("no answer for five minutes, and still %v W", w)
	}
}

func TestSkippedGPUCheckRunsOnceItCan(t *testing.T) {
	fakeDRM(t, []map[string]string{{"vendor": "0x1002", "mem_info_vram_total": "17179869184"}})
	s := newStartNode(t)
	sent := recordNodeSends(t, s.Node)
	s.rt.Variant = "linux-x64-vulkan"
	s.script("llama-bench", `echo run >> "$d/benched"; echo '[{"n_gen":32,"avg_ts":20}]'`)
	runs := func() int {
		b, _ := os.ReadFile(filepath.Join(s.dir, "benched"))
		return strings.Count(string(b), "run")
	}
	add := func(name, file string, bytes int64) {
		s.model(name, file)
		s.manifest(name, ModelFile{Path: file, Bytes: bytes})
	}
	add("huge", "huge.gguf", 40<<30)
	add("img-sdxl-turbo", "sd_xl.safetensors", 7<<30)
	add("img-flux", "flux.gguf", 6<<30)
	add("hf", "config.json", 5<<30)
	add("nomic-embed-text-v1.5-q8", "nomic.gguf", 146<<20)
	for range 2 {
		if c := s.ensureGPUCheck(s.rt, "huge", false); c == nil || c.Skipped != gpuCheckNoModel || runs() != 0 {
			t.Fatalf("no model can be timed: %+v, %d runs", c, runs())
		}
	}
	add("little", "little.gguf", 9<<30)
	if c := s.ensureGPUCheck(s.rt, "huge", true); c == nil || c.Skipped == "" || runs() != 0 {
		t.Errorf("a request waits, and yet it is timed: %+v", c)
	}
	for range 2 {
		if c := s.ensureGPUCheck(s.rt, "huge", false); c == nil || c.Skipped != "" || c.GPUTPS != 20 || c.Model != "little" || runs() != 2 {
			t.Errorf("with a small model: %+v, %d runs (one for the CPU, one for the GPU)", c, runs())
		}
	}
	waitUntil(t, "the node to tell of both results, which saves the cards it has", func() bool {
		_, n := lastHello(t, sent())
		return n == 2
	})
}

// Re-check on the node's page promises a new timing at the next load. The timings kept for the choice between Vulkan and CUDA
// answered in its place.
func TestRecheckTimesTheCardAgain(t *testing.T) {
	fakeDRM(t, []map[string]string{{"vendor": "0x1002", "mem_info_vram_total": "17179869184"}})
	s := newStartNode(t)
	sent := recordNodeSends(t, s.Node)
	s.rt.Variant = "linux-x64-vulkan"
	s.script("llama-bench", `echo '[{"n_gen":32,"avg_ts":'$(cat "$d/speed$4")'}]'`) // -m model -ngl N
	s.write("speed0", "20")
	s.write("speed99", "5")
	s.model("little", "little.gguf")
	s.manifest("little", ModelFile{Path: "little.gguf", Bytes: 9 << 30})
	s.recordGPUTrial(detectHardware().checkGPUs(), GPUTrial{Variant: "win-x64-cuda", GPUTPS: 70, CPUTPS: 10})
	if c := s.ensureGPUCheck(s.rt, "little", false); c == nil || !c.Slower || c.GPUTPS != 5 {
		t.Fatalf("the card is slow: %+v", c)
	}
	s.write("speed99", "100") // a better driver
	b, _ := json.Marshal(s.rt)
	if err := os.WriteFile(filepath.Join(s.llamaDir(), "current.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	s.clearGPUCheck()
	if c := s.ensureGPUCheck(s.rt, "little", false); c == nil || c.Slower || c.GPUTPS != 100 {
		t.Errorf("after Re-check: %+v", c)
	}
	if trialFor(s.gpuTrials(detectHardware().checkGPUs()), "win-x64-cuda") == nil {
		t.Error("the timing of the other build is gone: the node would fetch that build again")
	}
	waitUntil(t, "the node to tell of its results", func() bool {
		_, n := lastHello(t, sent())
		return n == 3
	})
}

// A new llama.cpp build was never timed: the figures of the build before it were taken as its own. Until it is timed those
// figures still count, for a load that a request waits for and when the timing cannot be made.
func TestNewBuildTimesTheCardAgain(t *testing.T) {
	fakeDRM(t, []map[string]string{{"vendor": "0x1002", "mem_info_vram_total": "17179869184"}})
	s := newStartNode(t)
	sent := recordNodeSends(t, s.Node)
	s.script("llama-bench", `echo '[{"n_gen":32,"avg_ts":'$(cat "$d/speed$4")'}]'`) // -m model -ngl N
	s.write("speed0", "20")
	s.write("speed99", "100")
	s.model("little", "little.gguf")
	s.manifest("little", ModelFile{Path: "little.gguf", Bytes: 9 << 30})
	gpus := detectHardware().checkGPUs()
	install := func(build, variant string) {
		s.rt.Build, s.rt.Variant = build, variant
		b, _ := json.Marshal(s.rt)
		if err := os.WriteFile(filepath.Join(s.llamaDir(), "current.json"), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	is := func(what string, c *GPUCheck, gpu float64) {
		t.Helper()
		if c == nil || c.Skipped != "" || c.GPUTPS != gpu || c.Slower != (gpu < 20) {
			t.Errorf("%s: %+v, want %v tok/s on the card", what, c, gpu)
		}
	}
	install("b100", "linux-x64-vulkan")
	is("the first build", s.ensureGPUCheck(s.rt, "little", false), 100)

	s.write("speed99", "5") // the next build is slow on this card
	install("b200", "linux-x64-vulkan")
	is("what the node tells before the next load", s.currentGPUCheck(gpus), 100)
	is("a request waits for the load", s.ensureGPUCheck(s.rt, "little", true), 100)
	is("the next ordinary load", s.ensureGPUCheck(s.rt, "little", false), 5)
	is("what the node tells then", s.currentGPUCheck(gpus), 5)

	s.write("speed99", "70") // another kind of the same build, and back
	install("b200", "win-x64-cuda")
	is("the other kind", s.ensureGPUCheck(s.rt, "little", false), 70)
	install("b200", "linux-x64-vulkan")
	is("back on the first kind: it was timed at this build", s.ensureGPUCheck(s.rt, "little", false), 5)

	s.write("speed0", "x") // a build that cannot be timed
	install("b300", "linux-x64-vulkan")
	is("the timing fails", s.ensureGPUCheck(s.rt, "little", false), 5)
	is("and what the node tells", s.currentGPUCheck(gpus), 5)
	is("the next load does not try at once", s.ensureGPUCheck(s.rt, "little", false), 5)
	waitUntil(t, "the node to tell of its results", func() bool {
		_, n := lastHello(t, sent())
		return n == 5
	})

	install("b200", "win-x64-cuda") // back on an earlier build: not timed again
	s.write("speed0", "20")
	s.write("speed99", "999")
	is("an earlier build", s.ensureGPUCheck(s.rt, "little", false), 70)
}

// The card can be taken by a game for the minute in which a new build is timed. That one failure threw the good figures of
// the build before away: models ran on the processor, and a Windows node left CUDA for good.
func TestNewBuildWhoseCardRunFails(t *testing.T) {
	fakeDRM(t, []map[string]string{{"vendor": "0x1002", "mem_info_vram_total": "17179869184"}})
	s := newStartNode(t)
	sent := recordNodeSends(t, s.Node)
	s.script("llama-bench", `echo '[{"n_gen":32,"avg_ts":'$(cat "$d/speed$4")'}]'`) // -m model -ngl N
	s.write("speed0", "20")
	s.write("speed99", "x")
	s.model("little", "little.gguf")
	s.manifest("little", ModelFile{Path: "little.gguf", Bytes: 9 << 30})
	gpus := detectHardware().checkGPUs()
	s.rt.Build, s.rt.Variant = "b200", "win-x64-cuda"
	s.recordGPUTrial(gpus, GPUTrial{Variant: "win-x64-cuda", Build: "b100", GPUTPS: 70, CPUTPS: 10})

	yesterday := func() {
		c := s.savedGPUCheck(gpuCheckKey(s.rt, gpus))
		c.At = c.At.Add(-25 * time.Hour)
		b, _ := json.Marshal(c)
		if err := os.WriteFile(s.gpuCheckFile(), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if c := s.ensureGPUCheck(s.rt, "little", false); c.Slower || c.GPUTPS != 70 {
		t.Errorf("after one failure: %+v", c)
	}
	if tr := trialFor(s.gpuTrials(gpus), "win-x64-cuda"); tr == nil || tr.Failed != "" {
		t.Errorf("the node leaves CUDA after one failure: %+v", tr)
	}
	yesterday()
	if c := s.ensureGPUCheck(s.rt, "little", false); !c.Slower || c.GPUTPS != 0 {
		t.Errorf("it failed again a day later: %+v", c)
	}
	if tr := trialFor(s.gpuTrials(gpus), "win-x64-cuda"); tr == nil || tr.Failed == "" {
		t.Errorf("failed twice, and the picker is not told: %+v", tr)
	}
	// Each check tells the controller in the background, and that hello writes down the cards it found: wait for both.
	for end := time.Now().Add(testPatience); ; time.Sleep(5 * time.Millisecond) {
		hellos := 0
		for _, e := range sent() {
			if e.Type == "node.hello_update" {
				hellos++
			}
		}
		if hellos >= 2 {
			break
		}
		if time.Now().After(end) {
			t.Fatalf("%d hellos went out after two checks", hellos)
		}
	}
	s.helloMu.Lock()   // the last one is done with the node
	s.helloMu.Unlock() //nolint:staticcheck // an empty critical section is the wait
}

// A model without experts that is bigger than the graphics card: a load keeps some layers in RAM, and llama-bench, told to put
// every layer on the card, ended with an error, so such a model could not be tuned at all.
func TestTuneModelBiggerThanTheCard(t *testing.T) {
	fakeDRM(t, []map[string]string{{"vendor": "0x1002", "mem_info_vram_total": "8589934592"}})
	s := tuneNode(t)
	fits := `
echo "$4" >> "$d/layers"
if [ "$4" -gt 20 ]; then echo "failed to load model" >&2; exit 1; fi` // -m model -ngl N
	s.script("llama-bench", fits+`
echo '[{"n_prompt":128,"n_gen":0,"avg_ts":3000},{"n_prompt":0,"n_gen":32,"avg_ts":20}]'`)
	s.script("llama-batched-bench", fits+`
echo '{"pl":1,"speed_tg":30}'
echo '{"pl":2,"speed_tg":50}'`)
	writeDenseGGUF(t, filepath.Join(s.modelsDir(), "m", "m.gguf"), 40)
	s.manifest("m", ModelFile{Path: "m.gguf", Bytes: 13 << 30})
	res, err := s.tuneModel(TuneArgs{Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.SlotsNote, "30 tok/s") || res.Load.GPULayers != "" {
		t.Errorf("slots=%d (%s) load=%+v", res.Slots, res.SlotsNote, res.Load)
	}
	b, _ := os.ReadFile(filepath.Join(s.dir, "layers"))
	if n, _ := strconv.Atoi(strings.Fields(string(b))[0]); n < 15 {
		t.Errorf("%d of 40 layers on the card, and more fit", n)
	}
}

// writeDenseGGUF writes the header of a model without experts.
func writeDenseGGUF(t *testing.T, path string, layers uint32) {
	t.Helper()
	var b bytes.Buffer
	b.WriteString("GGUF")
	str := func(s string) { binary.Write(&b, binary.LittleEndian, uint64(len(s))); b.WriteString(s) }
	num := func(v any) { binary.Write(&b, binary.LittleEndian, v) }
	num(uint32(3))
	num(uint64(0))
	num(uint64(4))
	str("general.architecture")
	num(uint32(8))
	str("llama")
	for _, kv := range []struct {
		k string
		v uint32
	}{{"block_count", layers}, {"embedding_length", 4096}, {"attention.head_count", 32}} {
		str("llama." + kv.k)
		num(uint32(4))
		num(kv.v)
	}
	if err := os.WriteFile(path, b.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}
