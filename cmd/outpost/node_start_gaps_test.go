package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Tests for starting and timing models on a node that mutation testing (testing/mutate) showed were missing: the
// llama-server command line, which file is given to it, what a failed start falls back to, copies from the
// controller, the answer stream and "Tune this model".

// startNode is a node whose llama.cpp is a folder of shell scripts. llama-server writes its command line to
// "started", refuses to start with any option named in refuse, and otherwise runs the test binary's stand-in.
type startNode struct {
	*Node
	dir string
	rt  *runtimeRecord
}

func newStartNode(t *testing.T) *startNode {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in llama.cpp is a shell script")
	}
	n := testNode(t)
	n.rpc, n.ext, n.vllm = newRPCMgr(n), newExtEngine(n), newVLLMMgr(n)
	s := &startNode{Node: n, dir: t.TempDir()}
	// A hello sent from a goroutine must go out while the test's fake graphics card is still there. Later it finds no
	// card, and the node looks for the one it had for as long as the tests run, inside some other test.
	t.Cleanup(func() {
		waitUntil(t, "the hellos to go out", func() bool {
			for _, stack := range goroutines() {
				if strings.Contains(stack, "node_gpucheck.go") || strings.Contains(stack, "node_moecheck.go") {
					return false
				}
			}
			return true
		})
	})
	s.rt = &runtimeRecord{ServerPath: filepath.Join(s.dir, "llama-server"), Build: "b200"}
	if err := os.Mkdir(filepath.Join(s.dir, "real"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(os.Args[0], filepath.Join(s.dir, "real", "llama-server")); err != nil {
		t.Skip("cannot symlink the test binary:", err)
	}
	s.write("refuse", "")
	s.script("llama-server", `
case "$*" in *--help*|*--version*) exit 0;; esac
echo "$*" >> "$d/started"
while read -r word; do
  case " $* " in *" $word "*) echo "error: cannot use $word" >&2; exit 1;; esac
done < "$d/refuse"
exec "$d/real/llama-server" "$@"`)
	os.MkdirAll(n.llamaDir(), 0o755)
	b, _ := json.Marshal(s.rt)
	if err := os.WriteFile(filepath.Join(n.llamaDir(), "current.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	if n.currentRuntime() == nil {
		t.Fatal("the stand-in llama.cpp is not found by the node")
	}
	t.Cleanup(func() { n.llama.stop() })
	return s
}

func (s *startNode) write(name, text string) {
	if err := os.WriteFile(filepath.Join(s.dir, name), []byte(text), 0o755); err != nil {
		panic(err)
	}
}

func (s *startNode) script(name, body string) {
	s.write(name, "#!/bin/sh\nd=$(dirname \"$0\")\n"+strings.TrimSpace(body)+"\n")
}

// refuse makes llama-server fail when its command line has one of these words.
func (s *startNode) refuse(words ...string) {
	s.write("refuse", strings.Join(words, "\n")+"\n")
}

// startTaken is in the list of starts after one that found its port taken by another program.
const startTaken = "port taken"

// started returns the command lines so far and forgets them, without those that the node made again with another port.
func (s *startNode) started() []string {
	p := filepath.Join(s.dir, "started")
	b, _ := os.ReadFile(p)
	os.Remove(p)
	var out []string
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if l == startTaken && len(out) > 0 {
			out = out[:len(out)-1]
			continue
		}
		out = append(out, l)
	}
	return out
}

// model stores a model of these files on the node.
func (s *startNode) model(name string, files ...string) {
	dir := filepath.Join(s.modelsDir(), name)
	os.MkdirAll(dir, 0o755)
	var stored []ModelFile
	for _, f := range files {
		os.WriteFile(filepath.Join(dir, f), []byte("data"), 0o644)
		stored = append(stored, ModelFile{Path: f, Bytes: 4, SHA256: sumHex([]byte("data"))})
	}
	s.manifest(name, stored...)
}

func (s *startNode) manifest(name string, files ...ModelFile) {
	b, _ := json.Marshal(modelManifest{Name: name, Files: files})
	os.WriteFile(filepath.Join(s.modelsDir(), name, "manifest.json"), b, 0o644)
}

func (s *startNode) lastErr() string {
	_, _, _, e := s.llama.status()
	return e
}

// Every choice in the Load dialog must reach llama-server. A lost one does not fail: the model just runs with
// another context, on the CPU, or without its pool.
func TestStartCommandLine(t *testing.T) {
	s := newStartNode(t)
	start := func(ml ModelLoad) string {
		t.Helper()
		epoch, ok := s.llama.stopIf(s.llama.begin())
		if !ok {
			t.Fatal("superseded")
		}
		if err := s.llama.start(s.rt, ml, "/models/m.gguf", 0, epoch); err != nil {
			t.Fatal(err)
		}
		if err := s.llama.waitReady(epoch, 30*time.Second); err != nil {
			t.Fatal(err)
		}
		lines := s.started()
		port := strconv.Itoa(s.llama.port)
		return strings.Replace(lines[len(lines)-1], "--port "+port+" ", "", 1)
	}
	const first = "-m /models/m.gguf --host 127.0.0.1 --no-webui -a m"
	threads := ""
	if n := vmThreads(); n > 0 {
		threads = " -t " + strconv.Itoa(n)
	}
	for _, tc := range []struct {
		name string
		ml   ModelLoad
		want string
	}{
		{"nothing chosen", ModelLoad{}, " -np 1" + threads + " --jinja"},
		{"each of the parallel calls gets the whole context", ModelLoad{Ctx: 4096, Parallel: 3}, " -c 12288 -np 3" + threads + " --jinja"},
		{"threads, GPU layers and memory to keep free", ModelLoad{Threads: 7, GPULayers: "20", FitTargetMiB: 900}, " -np 1 -t 7 -ngl 20 --fit-target 900 --jinja"},
		{"cache and flash attention", ModelLoad{Threads: 1, CacheType: "q8_0", FlashAttn: "on"}, " -np 1 -ctk q8_0 -ctv q8_0 -fa on -t 1 --jinja"},
		{"picture reader", ModelLoad{Threads: 1, MMProj: "/models/p.gguf"}, " --mmproj /models/p.gguf -np 1 -t 1 --jinja"},
		{"extra arguments come last and replace Outpost's own", ModelLoad{ExtraArgs: []string{"--threads", "3", "--no-jinja"}}, " -np 1 --threads 3 --no-jinja"},
	} {
		tc.ml.Name = "m"
		if got := start(tc.ml); got != first+tc.want {
			t.Errorf("%s:\n got %s\nwant %s", tc.name, got, first+tc.want)
		}
	}

	epoch, _ := s.llama.stopIf(s.llama.begin())
	err := s.llama.start(s.rt, ModelLoad{Name: "m", RPC: []string{"192.0.2.5:50052"}}, "/models/m.gguf", 0, epoch)
	if err == nil || !strings.Contains(err.Error(), "TLS") {
		t.Errorf("a pool without TLS was accepted: %v", err)
	}
	err = s.llama.start(s.rt, ModelLoad{Name: "m", ExtraArgs: []string{"-hf", "org/repo"}}, "/models/m.gguf", 0, epoch)
	if err == nil || !strings.Contains(err.Error(), "-hf") {
		t.Errorf("an argument that downloads was accepted: %v", err)
	}
}

func TestLoadGivesLlamaTheRightFiles(t *testing.T) {
	s := newStartNode(t)
	s.model("big", "big-00002-of-00002.gguf", "big-mmproj.gguf", "big-00001-of-00002.gguf")
	s.model("little", "little.gguf")
	s.model("empty", "only-mmproj.gguf")
	at := func(model, file string) string { return filepath.Join(s.modelsDir(), model, file) }

	s.llama.load(ModelLoad{Name: "big", Draft: "little", MMProj: "/etc/passwd", DraftPath: "/etc/passwd", GPULayers: "0"})
	if name, ready, _, lastErr := s.llama.status(); name != "big" || !ready {
		t.Fatalf("not loaded: %q %v %q", name, ready, lastErr)
	}
	line := s.started()[0]
	for _, want := range []string{"-m " + at("big", "big-00001-of-00002.gguf") + " ", "--mmproj " + at("big", "big-mmproj.gguf") + " ", "-md " + at("little", "little.gguf") + " "} {
		if !strings.Contains(line, want) {
			t.Errorf("no %q in %s", want, line)
		}
	}
	if strings.Contains(line, "/etc/passwd") {
		t.Errorf("a path from the message was used: %s", line)
	}

	// None of these start anything, and each says what to do.
	s.llama.stop()
	for _, tc := range []struct {
		ml   ModelLoad
		want string
	}{
		{ModelLoad{Name: "gone"}, "not on this node"},
		{ModelLoad{Name: "empty"}, "no model file"},
		{ModelLoad{Name: "big", Draft: "gone"}, "draft model gone"},
	} {
		s.llama.load(tc.ml)
		if e := s.lastErr(); !strings.Contains(e, tc.want) {
			t.Errorf("%+v: %q, want %q", tc.ml, e, tc.want)
		}
	}
	if l := s.started(); l[0] != "" {
		t.Errorf("started anyway: %v", l)
	}
}

// A load must not take the model away from someone, and one that is refused leaves what runs alone.
func TestLoadRefusedLeavesTheRunningModel(t *testing.T) {
	impatient(t)
	s := newStartNode(t)
	s.model("m", "m.gguf")
	s.model("other", "other.gguf")
	sent := recordNodeSends(t, s.Node)
	s.llama.load(ModelLoad{Name: "m", GPULayers: "0"})
	refused := func(why, want string) {
		t.Helper()
		s.llama.load(ModelLoad{Name: "other", GPULayers: "0"})
		if name, ready, _, e := s.llama.status(); name != "m" || !ready || e != "" { // the running model has no error
			t.Errorf("%s: %q ready=%v %q", why, name, ready, e)
		}
		waitFor(t, func() bool { // the controller hears the reason
			return slices.ContainsFunc(sent(), func(e Envelope) bool {
				return strings.Contains(string(e.Body), `"failed"`) && strings.Contains(string(e.Body), want)
			})
		})
	}
	s.llama.mu.Lock()
	s.llama.busy = 1
	s.llama.mu.Unlock()
	refused("answering", "answering a request")
	s.llama.mu.Lock()
	s.llama.busy = 0
	s.llama.mu.Unlock()

	s.tune.mu.Lock()
	s.tune.cancel = func() {}
	s.tune.mu.Unlock()
	refused("tuning", "being tuned")
	s.tune.mu.Lock()
	s.tune.cancel = nil
	s.tune.mu.Unlock()

	os.WriteFile(filepath.Join(s.modelsDir(), "other", "other.gguf"), []byte("cut"), 0o644)
	refused("damaged file", "integrity check")

	cur := filepath.Join(s.llamaDir(), "current.json")
	for _, bad := range []string{"{", `{"build":"b200"}`, `{"server_path":"/nowhere/llama-server"}`} {
		os.WriteFile(cur, []byte(bad), 0o644)
		if rt := s.currentRuntime(); rt != nil {
			t.Errorf("%s was taken for an installed llama.cpp: %+v", bad, rt)
		}
	}
	os.Remove(cur)
	refused("no llama.cpp", "not installed on this node")
}

// A draft model Outpost added by itself must never be the reason that a model does not load. One the person
// chose is theirs: the load fails and says so.
func TestLoadWithoutTheAutomaticDraft(t *testing.T) {
	s := newStartNode(t)
	for name, bytes := range map[string]int64{"Qwen3-8B-Q4_K_M": 5 << 30, "Qwen3-0.6B-Q4_K_M": 200 << 20} {
		s.model(name, name+".gguf")
		s.manifest(name, ModelFile{Path: name + ".gguf", Bytes: bytes}) // only the sizes it states decide on a draft
	}
	if autoDraftFor(s.listModels(), "Qwen3-8B-Q4_K_M") == "" {
		t.Fatal("the fixture has no draft model to find")
	}
	s.refuse("-md")
	s.llama.load(ModelLoad{Name: "Qwen3-8B-Q4_K_M"})
	if name, ready, _, e := s.llama.status(); name == "" || !ready {
		t.Fatalf("not loaded without the draft: %q %v %q", name, ready, e)
	}
	if l := s.started(); len(l) != 2 || !strings.Contains(l[0], " -md ") || strings.Contains(l[1], " -md ") {
		t.Errorf("starts: %q", l)
	}

	s.llama.load(ModelLoad{Name: "Qwen3-8B-Q4_K_M", Draft: "Qwen3-0.6B-Q4_K_M"})
	if _, ready, _, e := s.llama.status(); ready || !strings.Contains(e, "cannot use -md") {
		t.Errorf("a chosen draft model was dropped without a word: ready=%v %q", ready, e)
	}
	if l := s.started(); len(l) != 1 {
		t.Errorf("starts: %q", l)
	}
}

// A model server that dies is started again with the same settings; one that keeps dying is reported.
func TestCrashedModelServer(t *testing.T) {
	s := newStartNode(t)
	sent := recordNodeSends(t, s.Node)
	s.model("m", "m.gguf")
	s.llama.load(ModelLoad{Name: "m", GPULayers: "0", Ctx: 2048})
	before := s.started()
	s.llama.mu.Lock()
	pid, proc := s.llama.srv.cmd.Process.Pid, s.llama.srv.cmd.Process
	s.llama.mu.Unlock()
	proc.Kill()
	waitFor(t, func() bool {
		s.llama.mu.Lock()
		defer s.llama.mu.Unlock()
		return s.llama.ready && s.llama.srv != nil && s.llama.srv.cmd.Process.Pid != pid
	})
	noPort := func(l string) string {
		f := strings.Fields(l)
		i := slices.Index(f, "--port")
		return strings.Join(slices.Delete(f, i, i+2), " ")
	}
	if again := s.started(); noPort(again[0]) != noPort(before[0]) {
		t.Errorf("started again with other settings:\n%s\n%s", before[0], again[0])
	}

	// The fourth failure in a row: no more tries, and the controller hears why.
	epoch, _ := s.llama.stopIf(s.llama.begin())
	s.refuse("-m")
	if err := s.llama.start(s.rt, ModelLoad{Name: "m"}, "/models/m.gguf", 3, epoch); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool {
		return slices.ContainsFunc(sent(), func(e Envelope) bool {
			return strings.Contains(string(e.Body), `"failed"`) && strings.Contains(string(e.Body), "cannot use -m")
		})
	})
	if s.llama.loadedModel() != "" {
		t.Error("a dead server counts as loaded")
	}
}

// Copies from the controller: a dropped one goes on where it stopped, and nothing wrong is ever installed.
func TestFetchFileFromTheController(t *testing.T) {
	data := bytes.Repeat([]byte("0123456789abcdef"), 1000)
	sum, size := sumHex(data), int64(len(data))
	var gotRange, gotAuth string
	mode := ""
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotRange, gotAuth = r.Header.Get("Range"), r.Header.Get("Authorization")
		switch mode {
		case "no ranges":
			w.Write(data)
		case "short":
			w.Write(data[:100])
		case "wrong bytes":
			w.Write(bytes.Repeat([]byte("x"), len(data)))
		case "refused":
			http.Error(w, "no", http.StatusForbidden)
		default:
			http.ServeContent(w, r, "f", time.Time{}, bytes.NewReader(data))
		}
	}))
	defer srv.Close()
	n := testNode(t)
	n.cfg.Controller, n.cfg.NodeKey, n.cfg.Fingerprint = srv.URL+"/", "node-key", certFingerprint(srv.Certificate().Raw)
	dst := filepath.Join(t.TempDir(), "f")
	for _, tc := range []struct {
		name, mode string
		part       []byte
		sha        string
		size       int64
		rng        string
		err        string // "" = installed
		left       int    // bytes of the partial copy afterwards, when it failed
	}{
		{"fresh", "", nil, sum, size, "", "", 0},
		{"goes on where it stopped", "", data[:5000], sum, size, "bytes=5000-", "", 0},
		{"a controller that starts over", "no ranges", data[:5000], sum, size, "bytes=5000-", "", 0},
		{"a partial copy that is too long", "", append(slices.Clone(data), 'x'), sum, size, "", "", 0},
		{"size not known", "", data[:5000], sum, 0, "bytes=5000-", "", 0},
		{"checksum not known", "", nil, "", size, "", "", 0},
		{"checksum in capitals", "", nil, strings.ToUpper(sum), size, "", "", 0},
		{"incomplete", "short", nil, sum, size, "", "incomplete (100 of 16000 bytes)", 100},
		{"damaged", "wrong bytes", nil, sum, size, "", "damaged", 0},
		{"damaged at the start", "", bytes.Repeat([]byte("x"), 5000), sum, size, "bytes=5000-", "damaged", 0},
		{"refused", "refused", data[:5000], sum, size, "bytes=5000-", "403", 5000},
	} {
		os.Remove(dst)
		os.Remove(dst + ".part")
		if tc.part != nil {
			os.WriteFile(dst+".part", tc.part, 0o644)
		}
		mode, gotRange, gotAuth = tc.mode, "", ""
		err := n.fetchFile("/v1/f", dst, tc.sha, tc.size, nil)
		if gotRange != tc.rng || gotAuth != "Bearer node-key" {
			t.Errorf("%s: asked for range %q as %q", tc.name, gotRange, gotAuth)
		}
		got, _ := os.ReadFile(dst)
		if tc.err == "" {
			if err != nil || !bytes.Equal(got, data) {
				t.Errorf("%s: %v, %d bytes installed", tc.name, err, len(got))
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), tc.err) || got != nil {
			t.Errorf("%s: err %v, %d bytes installed", tc.name, err, len(got))
		}
		if p, _ := os.ReadFile(dst + ".part"); len(p) != tc.left {
			t.Errorf("%s: %d bytes left for the next try, want %d", tc.name, len(p), tc.left)
		}
	}
}

func readStream(t *testing.T, o chatStreamOpts, chunks ...string) (out *InferenceOutput, e *ErrInfo, said, thought string, tools []ToolDelta) {
	t.Helper()
	o.model, o.start = "m", time.Now().Add(-time.Second)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	body := ": a comment\n\ndata: not json\n\n"
	for _, c := range chunks {
		body += "data: " + c + "\n\n"
	}
	out, e = readChatStream(context.Background(), ctx, cancel, strings.NewReader(body), o, func(reasoning bool, text string) {
		if reasoning {
			thought += text
		} else {
			said += text
		}
	}, nil, func(d ToolDelta) { tools = append(tools, d) })
	return
}

// What a model says must arrive whole: the answer, the thinking (under both names servers use) and tool calls,
// which come in pieces.
func TestAnswerStreamIsPutTogether(t *testing.T) {
	out, e, said, thought, tools := readStream(t, chatStreamOpts{},
		`{"choices":[{"delta":{"reasoning_content":"Let me "}}]}`,
		`{"choices":[{"delta":{"reasoning":"look."}}]}`,
		`{"choices":[{"delta":{"content":"Two "}}]}`,
		`{"choices":[{"delta":{"content":"files."}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"c1","function":{"name":"read","arguments":"{\"p\":"}}]}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"index":1,"id":"c2","function":{"name":"list","arguments":"{}"}}]}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"a\"}"}}]}}]}`,
		`{"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
		`{"choices":[],"usage":{"prompt_tokens":900,"completion_tokens":40,"prompt_tokens_details":{"cached_tokens":700}}}`,
		`[DONE]`,
		`{"choices":[{"delta":{"content":"after the end"}}]}`)
	if e != nil {
		t.Fatal(e)
	}
	if out.Text != "Two files." || said != out.Text || out.Reasoning != "Let me look." || thought != out.Reasoning {
		t.Errorf("text %q (live %q), thinking %q (live %q)", out.Text, said, out.Reasoning, thought)
	}
	want := []WireToolCall{{ID: "c1", Type: "function"}, {ID: "c2", Type: "function"}}
	want[0].Function.Name, want[0].Function.Arguments = "read", `{"p":"a"}`
	want[1].Function.Name, want[1].Function.Arguments = "list", "{}"
	if !reflect.DeepEqual(out.ToolCalls, want) || len(tools) != 3 || tools[2].Args != `"a"}` {
		t.Errorf("tool calls %+v, live %+v", out.ToolCalls, tools)
	}
	if out.FinishReason != "tool_calls" || out.PromptTokens != 900 || out.OutputTokens != 40 || out.CachedTokens != 700 || out.TokensPerSec != 0 /* it came in one go */ || out.FirstTokenMS < 900 {
		t.Errorf("%+v", out)
	}

	// llama-server's own counts, for a build that sends no usage.
	out, _, _, _, _ = readStream(t, chatStreamOpts{}, `{"choices":[{"delta":{"content":"x"},"finish_reason":"stop"}],"timings":{"cache_n":300,"prompt_n":100,"prompt_per_second":250.04}}`)
	if out == nil || out.PromptTokens != 400 || out.CachedTokens != 300 || out.PromptTPS != 250 {
		t.Errorf("timings: %+v", out)
	}
}

func TestAnswerStreamThinkLimit(t *testing.T) {
	think := `{"choices":[{"delta":{"reasoning_content":"hm "}}]}`
	end := `{"choices":[{"delta":{},"finish_reason":"stop"}]}`
	say := `{"choices":[{"delta":{"content":"Yes."}}]}`
	if out, e, _, _, _ := readStream(t, chatStreamOpts{thinkBudget: 2}, think, think, think, say, end); e != nil || out.FinishReason != "think_limit" {
		t.Errorf("over the limit: %+v %v", out, e)
	}
	if out, e, _, _, _ := readStream(t, chatStreamOpts{thinkBudget: 2}, think, think, say, end); e != nil || out.FinishReason != "stop" || out.Text != "Yes." {
		t.Errorf("at the limit: %+v %v", out, e)
	}
	if out, e, _, _, _ := readStream(t, chatStreamOpts{thinkBudget: 2}, say, think, think, think, end); e != nil || out.FinishReason != "stop" {
		t.Errorf("an answer has started, so it is not cut: %+v %v", out, e)
	}
	if out, e, _, _, _ := readStream(t, chatStreamOpts{}, think, think, think, say, end); e != nil || out.Text != "Yes." {
		t.Errorf("no limit: %+v %v", out, e)
	}
}

// tuneNode has a stand-in llama-bench: 20 tok/s, 30 with a batch of 2048, and a failure for the 8-bit cache.
func tuneNode(t *testing.T) *startNode {
	s := newStartNode(t)
	s.model("m", "m.gguf")
	s.script("llama-bench", `
echo "$*" >> "$d/timed"
tg=20
case " $* " in
  *" -ctk "*) echo "no such cache" >&2; exit 1;;
  *" -ub 2048 "*) tg=30;;
esac
echo "[{\"n_prompt\":128,\"n_gen\":0,\"avg_ts\":3000},{\"n_prompt\":0,\"n_gen\":32,\"avg_ts\":$tg}]"`)
	s.script("llama-batched-bench", `
echo "$*" > "$d/slots"
echo '{"pl":1,"speed_tg":30}'
echo '{"pl":2,"speed_tg":50}'
echo '{"pl":4,"speed_tg":52}'`)
	return s
}

// A whole tuning run: the settings it keeps, and the model that ran before is back afterwards as it was.
func TestTuneModel(t *testing.T) {
	s := tuneNode(t)
	sent := recordNodeSends(t, s.Node)
	s.llama.load(ModelLoad{Name: "m", GPULayers: "0", Ctx: 2048})
	before := s.started()[0]
	raw, _ := json.Marshal(TuneArgs{Model: "m", Ctx: 4096})
	got, err := s.answerTune(raw)
	if err != nil {
		t.Fatal(err)
	}
	res := got.(*TuneResult)
	want := ModelLoad{Name: "m", Ctx: 4096, Parallel: 2, ExtraArgs: []string{"-ub", "2048"}}
	if !res.Improved || res.Slots != 2 || !reflect.DeepEqual(res.Load, want) {
		t.Errorf("improved=%v slots=%d load=%+v", res.Improved, res.Slots, res.Load)
	}
	if res.Rows[0].UBatch != 2048 || res.Rows[0].TG != 30 || res.Rows[0].Failed != "" {
		t.Errorf("the settings kept do not come first: %+v", res.Rows)
	}
	last := res.Rows[len(res.Rows)-1]
	if last.CacheType != "q8_0" || !strings.Contains(last.Failed, "no such cache") {
		t.Errorf("a failed try belongs at the end, with its reason: %+v", last)
	}
	if b, _ := os.ReadFile(filepath.Join(s.dir, "slots")); !strings.Contains(string(b), "-ub 2048") {
		t.Errorf("calls at once were not timed with the settings kept: %s", b)
	}
	waitFor(t, func() bool { _, ready, _, _ := s.llama.status(); return ready })
	cut := func(l string) string { _, after, _ := strings.Cut(l, "--no-webui"); return after }
	if after := s.started(); len(after) != 1 || cut(after[0]) != cut(before) {
		t.Errorf("not back as it was:\n%q\n%q", before, after)
	}
	if s.tuning() {
		t.Error("the node still counts as tuning")
	}
	if !slices.ContainsFunc(sent(), func(e Envelope) bool {
		return strings.Contains(string(e.Body), `"model.tune"`) && strings.Contains(string(e.Body), `"done"`)
	}) {
		t.Error("the end was not reported")
	}
}

func TestTuneModelKeepsTheDefaults(t *testing.T) {
	s := tuneNode(t)
	os.Remove(filepath.Join(s.dir, "llama-batched-bench"))
	s.script("llama-bench", `echo '[{"n_prompt":128,"n_gen":0,"avg_ts":3000},{"n_prompt":0,"n_gen":32,"avg_ts":20}]'`)
	res, err := s.tuneModel(TuneArgs{Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Improved || res.Slots != 1 || res.Rows[0].Label != "Defaults" || !reflect.DeepEqual(res.Load, ModelLoad{Name: "m", Parallel: 1}) {
		t.Errorf("%+v", res)
	}
	if !strings.Contains(res.SlotsNote, "llama-batched-bench") {
		t.Errorf("no word on why one call: %q", res.SlotsNote)
	}
}

func TestTuneModelRefusals(t *testing.T) {
	s := tuneNode(t)
	refused := func(why, model, want string) {
		t.Helper()
		if _, err := s.tuneModel(TuneArgs{Model: model}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", why, err, want)
		}
		if s.tuning() {
			t.Errorf("%s: the node counts as tuning", why)
		}
	}
	refused("no such model", "gone", "not on this node")

	s.llama.load(ModelLoad{Name: "m", GPULayers: "0"})
	setBusy := func(n int) {
		s.llama.mu.Lock()
		s.llama.busy = n
		s.llama.mu.Unlock()
	}
	setBusy(1)
	refused("answering", "m", "answering a request")
	setBusy(0)
	if name, ready, _, _ := s.llama.status(); name != "m" || !ready {
		t.Error("a refused run took the model away")
	}

	// A model that cannot be timed at all: say why, and bring back what ran.
	s.script("llama-bench", `echo "failed to load model" >&2; exit 1`)
	refused("cannot be timed", "m", "failed to load model")
	waitFor(t, func() bool { _, ready, _, _ := s.llama.status(); return ready })

	os.Remove(filepath.Join(s.dir, "llama-bench"))
	refused("no llama-bench", "m", "no llama-bench")
	for _, raw := range []string{`{`, `{}`, `{"model":"../m"}`} {
		if _, err := s.answerTune(json.RawMessage(raw)); err == nil {
			t.Errorf("%s was accepted", raw)
		}
	}
}

// Stop ends a run at once, keeps nothing and gives the node back.
func TestTuneModelStop(t *testing.T) {
	s := tuneNode(t)
	s.script("llama-bench", `
echo x >> "$d/timed"
if [ "$(wc -l < "$d/timed")" -ge 3 ]; then exec sleep 60; fi
echo '[{"n_prompt":128,"n_gen":0,"avg_ts":3000},{"n_prompt":0,"n_gen":32,"avg_ts":20}]'`)
	errc := make(chan error, 1)
	go func() { _, err := s.tuneModel(TuneArgs{Model: "m"}); errc <- err }()
	waitFor(t, func() bool {
		b, _ := os.ReadFile(filepath.Join(s.dir, "timed"))
		return bytes.Count(b, []byte("x")) >= 3
	})
	if _, err := s.tuneModel(TuneArgs{Model: "m"}); err == nil || !strings.Contains(err.Error(), "already going") {
		t.Errorf("a second run: %v", err)
	}
	s.cancelTune()
	select {
	case err := <-errc:
		if err == nil || err.Error() != "stopped" {
			t.Errorf("%v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("Stop did not end the run")
	}
	if s.tuning() {
		t.Error("the node still counts as tuning")
	}
}
