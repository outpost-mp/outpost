package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// runFakeUV stands in for uv: `venv` makes the folder, `pip install` puts a vllm program in it
// (this test binary under the name vllm). FAKE_UV_FAIL makes the package install fail.
func runFakeUV(args []string) {
	if out := os.Getenv("FAKE_UV_OUT"); out != "" {
		f, _ := os.OpenFile(out, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		fmt.Fprintf(f, "%s | cache=%s python=%s\n", strings.Join(args, " "), os.Getenv("UV_CACHE_DIR"), os.Getenv("UV_PYTHON_INSTALL_DIR"))
		f.Close()
	}
	switch {
	case len(args) > 0 && args[0] == "--version":
		fmt.Println("uv 0.11.32")
	case len(args) > 0 && args[0] == "venv":
		bin := filepath.Join(args[len(args)-1], "bin")
		_ = os.MkdirAll(bin, 0o755)
		_ = os.WriteFile(filepath.Join(bin, "python"), nil, 0o755)
	case len(args) > 1 && args[0] == "pip" && args[1] == "install":
		if f := os.Getenv("FAKE_UV_HANG"); f != "" { // a long download
			_ = os.WriteFile(f, []byte(strconv.Itoa(os.Getpid())), 0o644)
			time.Sleep(time.Minute)
		}
		if os.Getenv("FAKE_UV_FAIL") != "" {
			fmt.Fprintln(os.Stderr, "error: No solution found when resolving dependencies")
			os.Exit(1)
		}
		py := ""
		for i := range args {
			if args[i] == "--python" && i+1 < len(args) {
				py = args[i+1]
			}
		}
		self, _ := os.Executable()
		if err := os.Symlink(self, filepath.Join(filepath.Dir(py), "vllm")); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	default:
		os.Exit(2)
	}
	os.Exit(0)
}

// runFakeVLLM stands in for vllm. `serve` answers /health and one chat route, and wants the key
// it was given in VLLM_API_KEY. FAKE_VLLM_MODE: "crash" exits at once, "silent" dies without a word, "hang" never becomes ready.
func runFakeVLLM(args []string) {
	if len(args) > 0 && args[0] == "--version" {
		fmt.Println("0.35.0")
		os.Exit(0)
	}
	if len(args) > 0 && args[0] == "download-kernels" {
		os.Exit(1) // not fatal for an install
	}
	if len(args) == 0 || args[0] != "serve" {
		os.Exit(2)
	}
	if out := os.Getenv("FAKE_VLLM_OUT"); out != "" {
		env := map[string]string{}
		for _, k := range []string{"VLLM_NO_USAGE_STATS", "DO_NOT_TRACK", "HF_HUB_OFFLINE", "TRANSFORMERS_OFFLINE", "HF_HOME"} {
			env[k] = os.Getenv(k)
		}
		b, _ := json.Marshal(map[string]any{"args": args, "env": env, "pid": os.Getpid()})
		_ = os.WriteFile(out, b, 0o644)
	}
	if in := os.Getenv("FAKE_VLLM_CRASH_IN"); in != "" {
		if self, _ := os.Getwd(); self == in {
			fmt.Fprintln(os.Stderr, "ImportError: this version does not start")
			os.Exit(1)
		}
	}
	switch os.Getenv("FAKE_VLLM_MODE") {
	case "crash":
		fmt.Fprintln(os.Stderr, "torch.OutOfMemoryError: CUDA out of memory")
		os.Exit(1)
	case "silent": // as a program on a processor that lacks one of its instructions
		_ = syscall.Exec("/bin/sh", []string{"sh", "-c", diesSilently}, os.Environ())
	case "hang":
		select {}
	}
	port := "0"
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "--port" {
			port = args[i+1]
		}
	}
	key := os.Getenv("VLLM_API_KEY")
	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) })
	mux.HandleFunc("GET /v1/models", func(w http.ResponseWriter, r *http.Request) {
		if key == "" || r.Header.Get("Authorization") != "Bearer "+key {
			http.Error(w, "no", 401)
		}
	})
	mux.HandleFunc("POST /v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		if key == "" || r.Header.Get("Authorization") != "Bearer "+key {
			http.Error(w, "no", 401)
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if _, has := body["cache_prompt"]; has {
			http.Error(w, "unknown field cache_prompt", 400)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":\"from %v\"},\"finish_reason\":\"stop\"}]}\n\n", body["model"])
		fmt.Fprint(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":5,\"completion_tokens\":2}}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	})
	term := make(chan os.Signal, 1)
	signal.Notify(term, syscall.SIGTERM)
	go func() {
		<-term
		os.Exit(0)
	}()
	if err := http.ListenAndServe("127.0.0.1:"+port, mux); err != nil {
		fmt.Fprintln(os.Stderr, "OSError: [Errno 98] Address already in use") // the end of Python's traceback
		os.Exit(1)
	}
}

// vllmNode is a node with a stand-in uv among its tools and hardware that passes the check.
// setVLLMEligible stands in for the hardware check.
func setVLLMEligible(ok bool, why string) {
	f := func() (bool, string) { return ok, why }
	vllmEligibleHook.Store(&f)
}

func vllmNode(t *testing.T) *Node {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("vLLM is Linux only; the stand-ins are symlinks to the test binary")
	}
	n := testNode(t)
	n.rpc = newRPCMgr(n)
	n.ext = newExtEngine(n)
	n.vllm = newVLLMMgr(n)
	uvDir := filepath.Join(n.toolchainDir(), "uv", "bin")
	if err := os.MkdirAll(uvDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(os.Args[0], filepath.Join(uvDir, "uv")); err != nil {
		t.Skip("cannot symlink the test binary:", err)
	}
	setVLLMEligible(true, "")
	old, oldDisk := vllmPollEvery, vllmMinDisk
	vllmPollEvery, vllmMinDisk = 20*time.Millisecond, 1<<20
	t.Cleanup(func() {
		n.vllm.stop()
		vllmEligibleHook.Store(nil)
		vllmPollEvery, vllmMinDisk = old, oldDisk
	})
	return n
}

// vload is a vLLM load request as the node's message loop makes it.
func vload(n *Node, ml ModelLoad) {
	n.vllm.load(ml, n.beginBoth())
}

// hfFolder stores a small Hugging Face folder model on the node.
func hfFolder(t *testing.T, n *Node, name string) {
	t.Helper()
	dir := filepath.Join(n.modelsDir(), name)
	os.MkdirAll(dir, 0o755)
	var files []ModelFile
	for _, f := range []string{"config.json", "tokenizer.json", "model.safetensors"} {
		os.WriteFile(filepath.Join(dir, f), []byte("{}"), 0o644)
		files = append(files, ModelFile{Path: f, Bytes: 2})
	}
	b, _ := json.Marshal(modelManifest{Name: name, Files: files})
	os.WriteFile(filepath.Join(dir, "manifest.json"), b, 0o644)
}

func TestVLLMEligibility(t *testing.T) {
	const gb = uint64(1) << 30
	big := []GPUInfo{{Vendor: "nvidia", Name: "RTX 4090", VRAMBytes: 24 * gb}}
	cases := []struct {
		os, arch string
		gpus     []GPUInfo
		driver   string
		ok       bool
		why      string
	}{
		{"linux", "amd64", big, "580.65.06", true, ""},
		{"linux", "arm64", big, "590.10", true, ""},
		{"linux", "amd64", []GPUInfo{{Vendor: "nvidia", VRAMBytes: 16376 << 20}}, "580.1", true, ""}, // a "16 GB" card
		{"windows", "amd64", big, "580.65", false, "Linux only"},
		{"darwin", "arm64", []GPUInfo{{Vendor: "apple", VRAMBytes: 64 * gb}}, "", false, "Linux only"},
		{"linux", "amd64", []GPUInfo{{Vendor: "amd", VRAMBytes: 16 * gb}}, "", false, "NVIDIA"},
		{"linux", "amd64", nil, "", false, "NVIDIA"},
		{"linux", "amd64", []GPUInfo{{Vendor: "nvidia", VRAMBytes: 8 * gb}}, "580.65", false, "16 GB or more"},
		{"linux", "amd64", []GPUInfo{{Vendor: "nvidia", VRAMBytes: 8 * gb}, {Vendor: "nvidia", VRAMBytes: 8 * gb}}, "580.65", false, "16 GB or more"},
		{"linux", "amd64", big, "570.86.15", false, "driver 580 or newer"},
		{"linux", "amd64", big, "", false, "could not be read"},
		{"linux", "386", big, "580.65", false, "64-bit"},
	}
	for _, c := range cases {
		ok, why := vllmEligible(c.os, c.arch, c.gpus, c.driver)
		if ok != c.ok || !strings.Contains(why, c.why) {
			t.Errorf("%s/%s %v driver %q: got %v %q, want %v %q", c.os, c.arch, c.gpus, c.driver, ok, why, c.ok, c.why)
		}
	}
}

func TestVLLMArgsTakeNothingElseFromTheController(t *testing.T) {
	ml := ModelLoad{Name: "qwen3-coder-30b-awq", Engine: engineVLLM, Ctx: 65536, Parallel: 16,
		ExtraArgs: []string{"--trust-remote-code", "--host", "0.0.0.0"}, GPULayers: "all", Threads: 8}
	got := strings.Join(vllmArgs("/data/models/qwen3-coder-30b-awq", ml, 40123, 0.9, 1), " ")
	want := "serve /data/models/qwen3-coder-30b-awq --host 127.0.0.1 --port 40123 --served-model-name qwen3-coder-30b-awq --load-format safetensors --gpu-memory-utilization 0.90 --max-model-len 65536 --max-num-seqs 16"
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	if a := strings.Join(vllmArgs("/m", ModelLoad{Name: "m"}, 1, 0.92, 1), " "); strings.Contains(a, "max-model-len") || strings.Contains(a, "max-num-seqs") || strings.Contains(a, "tensor-parallel") {
		t.Errorf("unset context and parallel must be left to vLLM: %s", a)
	}
}

func TestVLLMSplitsAModelAcrossCardsInOneMachine(t *testing.T) {
	const gb = 1 << 30
	card := func(n uint64) GPUInfo { return GPUInfo{Vendor: "nvidia", VRAMBytes: n * gb} }
	for _, c := range []struct {
		need int64
		gpus []GPUInfo
		want int
	}{
		{20 * gb, []GPUInfo{card(24)}, 1},
		{23 * gb, []GPUInfo{card(24)}, 0},           // 92% of 24 is 22
		{30 * gb, []GPUInfo{card(24), card(24)}, 2}, // two equal shares
		{30 * gb, []GPUInfo{card(24), card(12)}, 0}, // the small card limits each share
		{18 * gb, []GPUInfo{card(12), card(24)}, 2}, // vLLM may land on the small card first: never counted as one 24 GB card
		{10 * gb, []GPUInfo{card(12), card(24)}, 1},
		{40 * gb, []GPUInfo{card(16), card(16), card(16)}, 0},           // three is not a split vLLM takes
		{40 * gb, []GPUInfo{card(16), card(16), card(16), card(16)}, 4}, // four is
		{20 * gb, []GPUInfo{card(48), {Vendor: "amd", VRAMBytes: 24 * gb}}, 1},
		{20 * gb, []GPUInfo{{Vendor: "amd", VRAMBytes: 24 * gb}}, 0},
	} {
		if got := vllmCards(c.need, c.gpus, vllmUsable); got != c.want {
			t.Errorf("need %d GB on %v: %d cards, want %d", c.need/gb, c.gpus, got, c.want)
		}
	}
	a := strings.Join(vllmArgs("/m", ModelLoad{Name: "m"}, 1, 0.92, 2), " ")
	if !strings.HasSuffix(a, "--tensor-parallel-size 2") {
		t.Errorf("args: %s", a)
	}
}

func TestVLLMGPUFractionFollowsKeepFree(t *testing.T) {
	const gb = 1 << 30
	for _, c := range []struct {
		keep  int64
		total uint64
		n     int
		want  float64
	}{
		{0, 24 * gb, 1, 0.92},
		{1 * gb, 24 * gb, 1, 0.92},  // the default already leaves more than that
		{6 * gb, 24 * gb, 1, 0.75},  // a quarter kept free
		{12 * gb, 48 * gb, 2, 0.75}, // spread over two cards
		{23 * gb, 24 * gb, 1, 0.30}, // never below a floor that cannot start anything anyway
		{4 * gb, 0, 0, 0.92},
	} {
		if got := vllmGPUFraction(c.keep, c.total, c.n); got < c.want-0.001 || got > c.want+0.001 {
			t.Errorf("keep %d of %d: got %.3f, want %.3f", c.keep, c.total, got, c.want)
		}
	}
}

func TestVLLMInstallStaysInsideItsFolder(t *testing.T) {
	n := vllmNode(t)
	log := filepath.Join(t.TempDir(), "uv.log")
	t.Setenv("FAKE_UV_OUT", log)
	if rec, _ := n.vllm.installed(); rec != nil {
		t.Fatal("nothing is installed yet")
	}
	if err := n.vllm.doInstall(EngineInstall{Engine: engineVLLM, Version: "0.35.0"}); err != nil {
		t.Fatal(err)
	}
	rec, dir := n.vllm.installed()
	if rec == nil || rec.Version != "0.35.0" || dir != filepath.Join(n.dataDir, "engines", "vllm", "0.35.0") {
		t.Fatalf("installed: %+v %s", rec, dir)
	}
	b, _ := os.ReadFile(log)
	out := string(b)
	root := filepath.Join(n.dataDir, "engines", "vllm")
	for _, want := range []string{
		"venv --managed-python --python 3.12 " + dir + "/venv",
		"pip install --python " + dir + "/venv/bin/python vllm==0.35.0 --torch-backend=auto",
		"cache=" + root + "/.uv-cache",
		"python=" + dir + "/python",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("uv was not run with %q:\n%s", want, out)
		}
	}
	if _, err := os.Stat(filepath.Join(root, ".uv-cache")); err == nil {
		t.Error("the download cache must be removed after the install")
	}
	h := Hello{OS: "linux", Arch: "amd64"}
	if ei := n.vllm.info(&h); ei == nil || ei.Version != "0.35.0" || !ei.Eligible || ei.Installing {
		t.Errorf("hello: %+v", ei)
	}
	// A second request for the same version does nothing.
	os.Remove(log)
	if err := n.vllm.doInstall(EngineInstall{Engine: engineVLLM, Version: "0.35.0"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(log); err == nil {
		t.Error("uv ran again for a version that is installed")
	}
	// Never a version older than the one this Outpost was checked against.
	if err := n.vllm.doInstall(EngineInstall{Engine: engineVLLM, Version: "0.20.0"}); err == nil || !strings.Contains(err.Error(), "or newer") {
		t.Errorf("an older version than the tested one: %v", err)
	}
	// A newer version is installed beside the one in use, becomes the one loads use, and the one
	// before it stays to go back to. Anything older goes.
	kept := func() string {
		var have []string
		entries, _ := os.ReadDir(root)
		for _, e := range entries {
			if e.IsDir() {
				have = append(have, e.Name())
			}
		}
		return strings.Join(have, ",")
	}
	os.MkdirAll(filepath.Join(root, "0.30.0"), 0o755) // an install that never finished
	for _, ver := range []string{"0.36.0", "0.37.1"} {
		if err := n.vllm.doInstall(EngineInstall{Engine: engineVLLM, Version: ver}); err != nil {
			t.Fatal(err)
		}
	}
	if kept() != "0.36.0,0.37.1" {
		t.Errorf("kept %s, want the new version and the one before it", kept())
	}
	if rec, _ := n.vllm.installed(); rec == nil || rec.Version != "0.37.1" {
		t.Errorf("in use: %+v, want the newest", rec)
	}
	if ei := n.vllm.info(&h); ei == nil || ei.Version != "0.37.1" || ei.Previous != "0.36.0" {
		t.Errorf("hello after an update: %+v", ei)
	}
	n.vllm.remove()
	if _, err := os.Stat(root); err == nil {
		t.Error("remove must delete the engine's folder")
	}
	if ei := n.vllm.info(&h); ei == nil || ei.Version != "" {
		t.Errorf("after remove: %+v", ei)
	}
}

func TestVLLMInstallRefusals(t *testing.T) {
	n := vllmNode(t)
	root := filepath.Join(n.dataDir, "engines", "vllm")
	for _, bad := range []EngineInstall{
		{Engine: "strata", Version: "0.35.0"},
		{Engine: engineVLLM, Version: "latest"},
		{Engine: engineVLLM, Version: "0.35.0 --index-url http://192.0.2.9/"},
		{Engine: engineVLLM, Version: "../../x"},
	} {
		if err := n.vllm.doInstall(bad); err == nil || !strings.Contains(err.Error(), "bad engine request") {
			t.Errorf("%+v: %v", bad, err)
		}
	}
	t.Setenv("FAKE_UV_FAIL", "1")
	err := n.vllm.doInstall(EngineInstall{Engine: engineVLLM, Version: "0.35.0"})
	if err == nil || !strings.Contains(err.Error(), "No solution found") {
		t.Errorf("a failed package install must say what uv said: %v", err)
	}
	if entries, _ := os.ReadDir(root); len(entries) != 0 {
		t.Errorf("a failed install must leave nothing behind: %v", entries)
	}
	if rec, _ := n.vllm.installed(); rec != nil {
		t.Errorf("a failed install counts as installed: %+v", rec)
	}
	t.Setenv("FAKE_UV_FAIL", "")
	setVLLMEligible(false, "vLLM needs an NVIDIA graphics card")
	if err := n.vllm.doInstall(EngineInstall{Engine: engineVLLM, Version: "0.35.0"}); err == nil || !strings.Contains(err.Error(), "NVIDIA") {
		t.Errorf("hardware that cannot run it: %v", err)
	}
	// Without uv and without a way to get it, the install says so.
	setVLLMEligible(true, "")
	os.RemoveAll(filepath.Join(n.toolchainDir(), "uv"))
	t.Setenv("PATH", t.TempDir())
	if err := n.vllm.doInstall(EngineInstall{Engine: engineVLLM, Version: "0.35.0"}); err == nil || !strings.Contains(err.Error(), "uv is not on this node") {
		t.Errorf("no uv: %v", err)
	}
}

func TestVLLMServesAFolderModel(t *testing.T) {
	n := vllmNode(t)
	if err := n.vllm.doInstall(EngineInstall{Engine: engineVLLM, Version: vllmVersion}); err != nil {
		t.Fatal(err)
	}
	hfFolder(t, n, "qwen3-coder-30b-awq")
	out := filepath.Join(t.TempDir(), "serve.json")
	t.Setenv("FAKE_VLLM_OUT", out)
	n.keepVRAM.Store(0)
	vload(n, ModelLoad{Name: "qwen3-coder-30b-awq", Engine: engineVLLM, Ctx: 32768, Parallel: 8, ExtraArgs: []string{"--trust-remote-code"}})
	hb := n.buildHeartbeat()
	if hb.LoadedModel != "qwen3-coder-30b-awq" || !hb.InferenceRdy || hb.Engine != "vLLM" || !hb.EngineManaged || hb.LlamaError != "" {
		t.Fatalf("heartbeat: %+v", hb)
	}
	var seen struct {
		Args []string          `json:"args"`
		Env  map[string]string `json:"env"`
		PID  int               `json:"pid"`
	}
	b, _ := os.ReadFile(out)
	json.Unmarshal(b, &seen)
	args := strings.Join(seen.Args, " ")
	if !strings.Contains(args, "--load-format safetensors") {
		t.Errorf("pickle weights must never be read: %s", args)
	}
	if !strings.HasPrefix(args, "serve "+filepath.Join(n.modelsDir(), "qwen3-coder-30b-awq")+" --host 127.0.0.1 ") ||
		!strings.Contains(args, "--max-model-len 32768") || !strings.Contains(args, "--max-num-seqs 8") || strings.Contains(args, "trust-remote-code") {
		t.Errorf("args: %s", args)
	}
	for _, a := range seen.Args {
		if len(a) == 32 && strings.Trim(a, "0123456789abcdef") == "" {
			t.Errorf("the key must not be on the command line: %s", args)
		}
	}
	for k, want := range map[string]string{"VLLM_NO_USAGE_STATS": "1", "DO_NOT_TRACK": "1", "HF_HUB_OFFLINE": "1", "TRANSFORMERS_OFFLINE": "1"} {
		if seen.Env[k] != want {
			t.Errorf("%s=%q, want %q", k, seen.Env[k], want)
		}
	}
	if !strings.HasPrefix(seen.Env["HF_HOME"], filepath.Join(n.dataDir, "engines")) {
		t.Errorf("HF_HOME=%q must be inside the engine's folder", seen.Env["HF_HOME"])
	}
	// An answer goes through vLLM, with the key and without llama-server's own fields.
	var text strings.Builder
	res, e := n.vllm.chat(context.Background(), InferenceSpec{Model: "qwen3-coder-30b-awq", Messages: []ChatMessage{{Role: "user", Content: "hi"}}},
		func(_ bool, s string) { text.WriteString(s) }, nil, nil)
	if e != nil || res == nil || text.String() != "from qwen3-coder-30b-awq" {
		t.Fatalf("chat: %v %+v %q", e, res, text.String())
	}
	if _, e := n.vllm.chat(context.Background(), InferenceSpec{Model: "another"}, func(bool, string) {}, nil, nil); e == nil || e.Code != "model_missing" {
		t.Errorf("another model's request: %+v", e)
	}
	if saved := n.savedAutoload(); saved == nil || saved.Engine != engineVLLM || saved.Name != "qwen3-coder-30b-awq" || len(saved.ExtraArgs) != 0 {
		t.Errorf("the load is not saved for the next start: %+v", saved)
	}
	// Unload: the process and its group are gone, and the node has no model.
	if !n.vllm.stop() {
		t.Error("stop must report that a model was loaded")
	}
	if testPidAlive(seen.PID) {
		t.Errorf("vllm serve (pid %d) is still running after the unload", seen.PID)
	}
	if hb := n.buildHeartbeat(); hb.LoadedModel != "" || hb.Engine != "" || hb.EngineManaged {
		t.Errorf("heartbeat after unload: %+v", hb)
	}
	if n.vllm.stop() {
		t.Error("a second stop has nothing to stop")
	}
}

func TestVLLMLoadFailuresAreReported(t *testing.T) {
	n := vllmNode(t)
	hfFolder(t, n, "folder-model")
	vload(n, ModelLoad{Name: "folder-model", Engine: engineVLLM})
	if hb := n.buildHeartbeat(); hb.LoadedModel != "" || !strings.Contains(hb.LlamaError, "vLLM is not installed") {
		t.Errorf("not installed: %+v", hb)
	}
	if err := n.vllm.doInstall(EngineInstall{Engine: engineVLLM, Version: vllmVersion}); err != nil {
		t.Fatal(err)
	}
	vload(n, ModelLoad{Name: "missing", Engine: engineVLLM})
	if hb := n.buildHeartbeat(); !strings.Contains(hb.LlamaError, "is not on this node") {
		t.Errorf("missing model: %+v", hb)
	}
	// GGUF files are llama.cpp's, whatever the request says.
	dir := filepath.Join(n.modelsDir(), "gguf-model")
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "m.gguf"), []byte("x"), 0o644)
	b, _ := json.Marshal(modelManifest{Name: "gguf-model", Files: []ModelFile{{Path: "m.gguf", Bytes: 1}, {Path: "config.json", Bytes: 1}}})
	os.WriteFile(filepath.Join(dir, "manifest.json"), b, 0o644)
	vload(n, ModelLoad{Name: "gguf-model", Engine: engineVLLM})
	if hb := n.buildHeartbeat(); !strings.Contains(hb.LlamaError, "not a Hugging Face folder model") {
		t.Errorf("gguf: %+v", hb)
	}
	// vLLM exits while starting (out of memory): the reason reaches the heartbeat, nothing is loaded,
	// and it is not started again by itself.
	t.Setenv("FAKE_VLLM_MODE", "crash")
	vload(n, ModelLoad{Name: "folder-model", Engine: engineVLLM})
	hb := n.buildHeartbeat()
	if hb.LoadedModel != "" || hb.Engine != "" || !strings.Contains(hb.LlamaError, "CUDA out of memory") {
		t.Errorf("crash: %+v", hb)
	}
	if n.vllm.active() {
		t.Error("a crashed vLLM still counts as this node's model")
	}
	if n.savedAutoload() != nil {
		t.Error("a load that failed must not be saved for the next start")
	}
	// The next good load clears the error.
	t.Setenv("FAKE_VLLM_MODE", "")
	vload(n, ModelLoad{Name: "folder-model", Engine: engineVLLM})
	if hb := n.buildHeartbeat(); hb.LoadedModel != "folder-model" || !hb.InferenceRdy || hb.LlamaError != "" {
		t.Errorf("after a good load: %+v", hb)
	}
}

// A newer request or an unload does not wait behind a vLLM that is still starting.
func TestVLLMStopInterruptsASlowStart(t *testing.T) {
	n := vllmNode(t)
	if err := n.vllm.doInstall(EngineInstall{Engine: engineVLLM, Version: vllmVersion}); err != nil {
		t.Fatal(err)
	}
	hfFolder(t, n, "folder-model")
	out := filepath.Join(t.TempDir(), "serve.json")
	t.Setenv("FAKE_VLLM_OUT", out)
	t.Setenv("FAKE_VLLM_MODE", "hang")
	done := make(chan struct{})
	go func() {
		vload(n, ModelLoad{Name: "folder-model", Engine: engineVLLM})
		close(done)
	}()
	waitFor(t, func() bool { return n.vllm.active() })
	if hb := n.buildHeartbeat(); hb.LoadedModel != "folder-model" || hb.InferenceRdy || !hb.EngineManaged {
		t.Errorf("while loading: %+v", hb)
	}
	start := time.Now()
	n.vllm.stop()
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("stop waited %s behind the load", d)
	}
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the interrupted load did not return")
	}
	if n.vllm.active() || n.savedAutoload() != nil {
		t.Error("an interrupted load left a model behind")
	}
	var seen struct {
		PID int `json:"pid"`
	}
	b, _ := os.ReadFile(out)
	json.Unmarshal(b, &seen)
	if seen.PID != 0 {
		if testPidAlive(seen.PID) {
			t.Errorf("vllm serve (pid %d) is still running", seen.PID)
		}
	}
}

// One engine holds the GPU: a vLLM load unloads llama-server, and tuning and lending stay away.
func TestVLLMAndLlamaTakeTurns(t *testing.T) {
	n := vllmNode(t)
	if err := n.vllm.doInstall(EngineInstall{Engine: engineVLLM, Version: vllmVersion}); err != nil {
		t.Fatal(err)
	}
	hfFolder(t, n, "folder-model")
	vload(n, ModelLoad{Name: "folder-model", Engine: engineVLLM})
	if !n.vllm.active() {
		t.Fatal("not loaded")
	}
	if _, err := n.tuneModel(TuneArgs{Model: "x"}); err == nil || !strings.Contains(err.Error(), "vLLM") {
		t.Errorf("tuning while vLLM serves: %v", err)
	}
	// GPU yield is llama-server's: it must not mark the vLLM model as not ready.
	for i := 0; i < 20; i++ {
		n.llama.yieldObserve(yieldIn{pct: 99, known: true}, time.Now().Add(time.Duration(i)*time.Minute))
	}
	if hb := n.buildHeartbeat(); !hb.InferenceRdy || hb.GPUYielding {
		t.Errorf("GPU yield reached a vLLM model: %+v", hb)
	}
}

// An update that does not start goes back to the version before it; a model that starts on
// neither is the model's fault and the update stays.
func TestVLLMUpdateThatDoesNotStartGoesBack(t *testing.T) {
	n := vllmNode(t)
	for _, ver := range []string{vllmVersion, "0.36.0"} {
		if err := n.vllm.doInstall(EngineInstall{Engine: engineVLLM, Version: ver}); err != nil {
			t.Fatal(err)
		}
	}
	hfFolder(t, n, "folder-model")
	root := filepath.Join(n.dataDir, "engines", "vllm")
	// Neither version starts this model: nothing is blamed on the update.
	t.Setenv("FAKE_VLLM_MODE", "crash")
	vload(n, ModelLoad{Name: "folder-model", Engine: engineVLLM})
	if rec, _ := n.vllm.installed(); rec == nil || rec.Version != "0.36.0" {
		t.Fatalf("a model that starts on no version must not undo the update: %+v", rec)
	}
	if hb := n.buildHeartbeat(); hb.LoadedModel != "" || !strings.Contains(hb.LlamaError, "CUDA out of memory") {
		t.Errorf("heartbeat: %+v", hb)
	}
	// Only the new version fails: the node goes back, serves the model, and says so.
	t.Setenv("FAKE_VLLM_MODE", "")
	real, err := filepath.EvalSymlinks(filepath.Join(root, "0.36.0")) // the stand-in asks the system where it runs, and the temporary folder can be a link
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_VLLM_CRASH_IN", real)
	vload(n, ModelLoad{Name: "folder-model", Engine: engineVLLM})
	if hb := n.buildHeartbeat(); hb.LoadedModel != "folder-model" || !hb.InferenceRdy {
		t.Fatalf("after going back: %+v", hb)
	}
	rec, _ := n.vllm.installed()
	if rec == nil || rec.Version != vllmVersion || !rec.Proven {
		t.Errorf("in use: %+v, want %s, proven", rec, vllmVersion)
	}
	if _, err := os.Stat(filepath.Join(root, "0.36.0")); err == nil {
		t.Error("the version that did not start is still on the disk")
	}
	h := Hello{OS: "linux", Arch: "amd64"}
	if ei := n.vllm.info(&h); ei == nil || !strings.Contains(ei.Note, "went back to "+vllmVersion) {
		t.Errorf("the node's details must say what happened: %+v", ei)
	}
}

// Idle unload, when the owner turned it on for vLLM: the model stays this node's model and the
// next request starts it again.
func TestVLLMIdleUnloadAndWake(t *testing.T) {
	n := vllmNode(t)
	if err := n.vllm.doInstall(EngineInstall{Engine: engineVLLM, Version: vllmVersion}); err != nil {
		t.Fatal(err)
	}
	hfFolder(t, n, "folder-model")
	vload(n, ModelLoad{Name: "folder-model", Engine: engineVLLM, Ctx: 4096})
	if n.vllm.idleCheck(time.Now().Add(24 * time.Hour)) {
		t.Fatal("idle unload is off for vLLM unless it is turned on")
	}
	n.vllm.setIdle(time.Hour)
	if n.vllm.idleCheck(time.Now().Add(30 * time.Minute)) {
		t.Fatal("unloaded before the idle time")
	}
	if !n.vllm.idleCheck(time.Now().Add(2 * time.Hour)) {
		t.Fatal("not unloaded after the idle time")
	}
	hb := n.buildHeartbeat()
	if hb.LoadedModel != "folder-model" || !hb.InferenceRdy || !hb.IdleUnloaded || hb.Engine != "vLLM" || !hb.EngineManaged {
		t.Fatalf("cold heartbeat: %+v", hb)
	}
	if n.vllm.running() || !n.vllm.active() || !n.protectedModels()["folder-model"] {
		t.Error("a cold model is still this node's model, with no process")
	}
	var text strings.Builder
	if _, e := n.vllm.chat(context.Background(), InferenceSpec{Model: "folder-model", Messages: []ChatMessage{{Role: "user", Content: "hi"}}},
		func(_ bool, s string) { text.WriteString(s) }, nil, nil); e != nil || text.String() != "from folder-model" {
		t.Fatalf("a request must start the model again: %v %q", e, text.String())
	}
	if hb := n.buildHeartbeat(); hb.IdleUnloaded || !hb.InferenceRdy || !n.vllm.running() {
		t.Errorf("after the wake: %+v", hb)
	}
	// A wake that fails (the GPU was taken meanwhile) keeps the model as this node's, to try again.
	n.vllm.idleCheck(time.Now().Add(2 * time.Hour))
	t.Setenv("FAKE_VLLM_MODE", "crash")
	if e := n.vllm.wake(""); e == nil {
		t.Fatal("a wake that cannot start the model must say so")
	}
	if !n.vllm.active() || n.vllm.running() {
		t.Error("after a failed wake the model must still be this node's idle-unloaded model")
	}
	t.Setenv("FAKE_VLLM_MODE", "")
	if e := n.vllm.wake(""); e != nil || !n.vllm.running() {
		t.Fatalf("the next wake: %v", e)
	}
	// An explicit load or unload forgets a cold model at once, so no request starts it in front of the load.
	n.vllm.idleCheck(time.Now().Add(2 * time.Hour))
	n.vllm.forget()
	if n.vllm.active() || n.vllm.wake("") != nil || n.vllm.running() {
		t.Error("a forgotten cold model was started again")
	}
	// An unload of a cold model forgets it.
	vload(n, ModelLoad{Name: "folder-model", Engine: engineVLLM, Ctx: 4096})
	n.vllm.idleCheck(time.Now().Add(2 * time.Hour))
	if !n.vllm.stop() || n.vllm.active() {
		t.Error("unloading a cold model must forget it")
	}
}

// An update never deletes the vLLM a loaded model was started from, and going back prefers a
// version that has served a model here.
func TestVLLMUpdatesKeepTheRunningAndTheProvenVersion(t *testing.T) {
	n := vllmNode(t)
	if err := n.vllm.doInstall(EngineInstall{Engine: engineVLLM, Version: vllmVersion}); err != nil {
		t.Fatal(err)
	}
	hfFolder(t, n, "folder-model")
	vload(n, ModelLoad{Name: "folder-model", Engine: engineVLLM}) // vllmVersion is running and proven
	for _, ver := range []string{"0.36.0", "0.37.0"} {
		if err := n.vllm.doInstall(EngineInstall{Engine: engineVLLM, Version: ver}); err != nil {
			t.Fatal(err)
		}
	}
	root := filepath.Join(n.dataDir, "engines", "vllm")
	if _, err := os.Stat(filepath.Join(root, vllmVersion, "installed.json")); err != nil {
		t.Fatalf("the version a model is running from was deleted by an update: %v", err)
	}
	if prev := n.vllm.previous("0.37.0"); prev == nil || prev.Version != vllmVersion {
		t.Errorf("going back from 0.37.0 picks %+v, want the proven %s", prev, vllmVersion)
	}
}

// Requests take effect in the order they arrived, whichever goroutine runs first.
func TestVLLMRequestsKeepTheirOrder(t *testing.T) {
	n := vllmNode(t)
	if err := n.vllm.doInstall(EngineInstall{Engine: engineVLLM, Version: vllmVersion}); err != nil {
		t.Fatal(err)
	}
	hfFolder(t, n, "first")
	hfFolder(t, n, "second")
	// An unload arrives, then a load. The load runs first: the older unload must not undo it.
	unload := n.vllm.begin()
	vload(n, ModelLoad{Name: "second", Engine: engineVLLM})
	if n.vllm.stopIf(unload) {
		t.Error("an unload that arrived before the load stopped the model that load started")
	}
	if n.vllm.modelName() != "second" {
		t.Fatalf("loaded: %q", n.vllm.modelName())
	}
	// A load arrives, then an unload. The unload's goroutine runs first; the older load must then
	// start nothing, although the unload found the node as it was.
	older := n.beginBoth()
	later := n.vllm.begin()
	if !n.vllm.stopIf(later) {
		t.Error("the unload had a model to stop")
	}
	n.vllm.load(ModelLoad{Name: "first", Engine: engineVLLM}, older)
	if n.vllm.active() {
		t.Error("a load that arrived before the unload started a model after it")
	}
	// A llama.cpp request that arrived after a vLLM load and already acted wins the same way.
	older = n.beginBoth()
	n.llama.stopIf(n.llama.begin())
	n.vllm.load(ModelLoad{Name: "first", Engine: engineVLLM}, older)
	if n.vllm.active() {
		t.Error("a vLLM load went ahead after a newer llama.cpp request")
	}
	// While vLLM starts, the clean-up must not take the folder it reads.
	vload(n, ModelLoad{Name: "first", Engine: engineVLLM})
	if !n.protectedModels()["first"] {
		t.Error("the model vLLM serves is not protected from clean-up")
	}
	// Names that are not plain model names never reach the command line or the disk.
	for _, bad := range []string{"../first", "-first", "a/b"} {
		n.vllm.mu.Lock()
		n.vllm.lastErr = ""
		n.vllm.mu.Unlock()
		vload(n, ModelLoad{Name: bad, Engine: engineVLLM})
		// The heartbeat shows the error only with no model loaded, so read it where it is kept.
		// Without the name check these are refused one step later as "not on this node" (GC-3).
		n.vllm.mu.Lock()
		got := n.vllm.lastErr
		n.vllm.mu.Unlock()
		if !strings.Contains(got, "bad model name") {
			t.Errorf("%q: refused with %q, want bad model name", bad, got)
		}
		if hb := n.buildHeartbeat(); hb.LoadedModel != "first" {
			t.Errorf("%q: the loaded model changed: %+v", bad, hb)
		}
	}
}

// A llama.cpp load that fails a check has not touched the vLLM model; one that goes ahead unloads it.
func TestLlamaLoadTakesTheGPUFromVLLMOnlyWhenItGoesAhead(t *testing.T) {
	n := vllmNode(t)
	if err := n.vllm.doInstall(EngineInstall{Engine: engineVLLM, Version: vllmVersion}); err != nil {
		t.Fatal(err)
	}
	hfFolder(t, n, "folder-model")
	vload(n, ModelLoad{Name: "folder-model", Engine: engineVLLM})
	n.llama.load(ModelLoad{Name: "no-such-gguf"}) // fails: llama.cpp is not installed, the model is missing
	if n.vllm.modelName() != "folder-model" || n.savedAutoload() == nil {
		t.Fatal("a llama.cpp load that failed early unloaded the vLLM model")
	}
	// One that passes its checks goes ahead: the vLLM model and its saved reload go. The model here has only a
	// vision file, so the load ends right after that point and no llama-server is needed.
	rt, _ := json.Marshal(runtimeRecord{RuntimeInfo: RuntimeInfo{Variant: "test"}, ServerPath: os.Args[0]})
	dir := filepath.Join(n.modelsDir(), "vision-only")
	mf, _ := json.Marshal(modelManifest{Name: "vision-only", Files: []ModelFile{{Path: "mmproj.gguf", Bytes: 2}}})
	for path, b := range map[string][]byte{filepath.Join(n.llamaDir(), "current.json"): rt,
		filepath.Join(dir, "mmproj.gguf"): []byte("{}"), filepath.Join(dir, "manifest.json"): mf} {
		if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o755), os.WriteFile(path, b, 0o644)); err != nil {
			t.Fatal(err)
		}
	}
	n.llama.load(ModelLoad{Name: "vision-only"})
	if _, _, _, msg := n.llama.status(); !strings.Contains(msg, "no model file") {
		t.Fatalf("the load did not get past its checks: %q", msg)
	}
	if n.vllm.active() || n.savedAutoload() != nil {
		t.Error("vLLM still holds the node after a llama.cpp load went ahead")
	}
}

func TestControllerLoadsFolderModelsOnlyWhereVLLMIs(t *testing.T) {
	const gb = uint64(1) << 30
	c := bestAllCtl()
	big := []GPUInfo{{Vendor: "nvidia", Name: "RTX 4090", VRAMBytes: 24 * gb}}
	c.nodes["a"].Hello.GPUs = big
	c.nodes["a"].Hello.Engines = []EngineInfo{{Name: engineVLLM, Version: "0.35.0", Eligible: true}}
	c.nodes["b"].Hello.GPUs = big
	c.nodes["b"].Hello.Engines = []EngineInfo{{Name: engineVLLM, Eligible: true}}
	c.nodes["tiny"].Hello.Engines = []EngineInfo{{Name: engineVLLM, Why: "vLLM 0.35.0 needs NVIDIA driver 580 or newer; this node has 570.86"}}
	folder := func(weights int64) *ModelRec {
		return &ModelRec{Name: "folder-model", Status: "ready", Format: modelFormatHF, Storage: "direct",
			Files: []ModelFile{{Path: "config.json", Bytes: 900}, {Path: "model.safetensors", Bytes: weights}}}
	}
	c.models["folder-model"] = folder(18 << 30)
	if err := c.vllmLoadCheck("a", c.models["folder-model"]); err != nil {
		t.Errorf("a has vLLM and room: %v", err)
	}
	for id, want := range map[string]string{"b": "not installed", "tiny": "driver 580", "man": "cannot run vLLM"} {
		if err := c.vllmLoadCheck(id, c.models["folder-model"]); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", id, err, want)
		}
		if err := c.loadPipeline(context.Background(), id, ModelLoad{Name: "folder-model"}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("pipeline on %s: %v, want %q", id, err, want)
		}
	}
	// vLLM cannot use system RAM: a model that almost fits is refused before anything is sent.
	c.models["folder-model"] = folder(21 << 30)
	if err := c.vllmLoadCheck("a", c.models["folder-model"]); err == nil || !strings.Contains(err.Error(), "cannot use system RAM") {
		t.Errorf("too big: %v", err)
	}
	// The load route answers the same and refuses a pool.
	post := func(body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "/api/nodes/a/load", strings.NewReader(body))
		r.SetPathValue("id", "a")
		c.handleLoadModel(w, r)
		return w
	}
	if w := post(`{"name":"folder-model"}`); w.Code != 409 || !strings.Contains(w.Body.String(), "cannot use system RAM") {
		t.Errorf("load route: %d %s", w.Code, w.Body.String())
	}
	c.models["folder-model"] = folder(18 << 30)
	on := true
	c.settings.PoolingEnabled = &on
	if w := post(`{"name":"folder-model","pool":["b"]}`); w.Code != 400 || !strings.Contains(w.Body.String(), "vLLM models cannot use memory pooling") {
		t.Errorf("pool: %d %s", w.Code, w.Body.String())
	}
	// Two equal cards share a model; a big and a small one do not add up.
	c.nodes["a"].Hello.GPUs = []GPUInfo{{Vendor: "nvidia", VRAMBytes: 16 * gb}, {Vendor: "nvidia", VRAMBytes: 16 * gb}}
	c.models["folder-model"] = folder(20 << 30)
	if err := c.vllmLoadCheck("a", c.models["folder-model"]); err != nil {
		t.Errorf("two equal cards: %v", err)
	}
	c.nodes["a"].Hello.GPUs = []GPUInfo{{Vendor: "nvidia", VRAMBytes: 16 * gb}, {Vendor: "nvidia", VRAMBytes: 8 * gb}}
	if err := c.vllmLoadCheck("a", c.models["folder-model"]); err == nil || !strings.Contains(err.Error(), "cannot use system RAM") {
		t.Errorf("a big and a small card: %v", err)
	}
}

func TestControllerTreatsAManagedVLLMNodeAsItsOwn(t *testing.T) {
	c := bestAllCtl()
	c.dataDir = t.TempDir()
	c.liveLocked("a").hb.LoadedModel, c.liveLocked("a").hb.Engine, c.liveLocked("a").hb.EngineManaged = "folder-model", "vLLM", true
	c.mu.Lock()
	if c.attachedLocked("a") {
		t.Error("a vLLM that Outpost runs is not an attached server: loads and unloads are allowed")
	}
	if !c.engineLocked("a") {
		t.Error("it is still not llama-server")
	}
	if why := c.tuneBlockedLocked("a", "x"); !strings.Contains(why, "vLLM") {
		t.Errorf("tune: %q", why)
	}
	if err := c.checkPoolLocked("b", []string{"a"}); err == nil || !strings.Contains(err.Error(), "vLLM") {
		t.Errorf("a node serving vLLM was accepted as a pool helper: %v", err)
	}
	rows := rowsByNode(c.bestAllPlanLocked())
	c.mu.Unlock()
	if r := rows["a"]; r.State != "skip" || !strings.Contains(r.Why, "vLLM") {
		t.Errorf("Pick best for all must leave a vLLM model alone: %+v", r)
	}
	// Unload is not refused with the attached-server message.
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/api/nodes/a/unload", nil)
	r.SetPathValue("id", "a")
	c.handleUnloadModel(w, r)
	if w.Code == 409 || strings.Contains(w.Body.String(), "outpost engine detach") {
		t.Errorf("unload: %d %s", w.Code, w.Body.String())
	}
}

func TestEngineInstallRoute(t *testing.T) {
	c := bestAllCtl()
	c.nodes["a"].Hello.Engines = []EngineInfo{{Name: engineVLLM, Why: "vLLM needs a card with 16 GB or more; the largest here has 8.0 GB"}}
	c.nodes["b"].Hello.Engines = []EngineInfo{{Name: engineVLLM, Version: vllmVersion, Eligible: true}}
	post := func(id, body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "/api/nodes/"+id+"/engine", strings.NewReader(body))
		r.SetPathValue("id", id)
		c.handleInstallEngine(w, r)
		return w
	}
	for _, tc := range []struct {
		id, body string
		code     int
		want     string
	}{
		{"a", `{"engine":"strata"}`, 400, "only engine"},
		{"nope", `{"engine":"vllm"}`, 404, "no such node"},
		{"off", `{"engine":"vllm"}`, 409, "offline"},
		{"tiny", `{"engine":"vllm"}`, 409, "cannot run vLLM"},
		{"a", `{"engine":"vllm"}`, 409, "16 GB or more"},
		{"b", `{"engine":"vllm"}`, 409, "already installed"},
	} {
		if w := post(tc.id, tc.body); w.Code != tc.code || !strings.Contains(w.Body.String(), tc.want) {
			t.Errorf("%s %s: %d %s, want %d %q", tc.id, tc.body, w.Code, w.Body.String(), tc.code, tc.want)
		}
	}
}

// The controller looks for a newer vLLM itself and installs only what it found or the tested version.
func TestNewestVLLMFromPyPI(t *testing.T) {
	body := `{"releases":{"0.34.0":[{"yanked":false}],"0.35.0":[{"yanked":false}],"0.36.0":[{"yanked":false}],
		"0.36.1":[{"yanked":true}],"0.37.0rc1":[{"yanked":false}],"0.4.0.post1":[{"yanked":false}],"0.10.0":[{"yanked":false}],"0.38.0":[]}}`
	if got := newestVLLM([]byte(body)); got != "0.36.0" {
		t.Errorf("got %q, want 0.36.0 (no pre-releases, no withdrawn or empty releases)", got)
	}
	if got := newestVLLM([]byte("not json")); got != "" {
		t.Errorf("got %q", got)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/pypi/vllm/json" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, body)
	}))
	defer srv.Close()
	t.Setenv("OUTPOST_PYPI_URL", srv.URL)
	c := bestAllCtl()
	if _, latest := c.vllmVersions(); latest != "" {
		t.Errorf("nothing was looked up yet: %q", latest)
	}
	c.refreshVLLM(true)
	if tested, latest := c.vllmVersions(); tested != vllmVersion || latest != "0.36.0" {
		t.Errorf("tested %q latest %q", tested, latest)
	}
	c.nodes["a"].Hello.Engines = []EngineInfo{{Name: engineVLLM, Version: vllmVersion, Eligible: true}}
	c.nodes["a"].Hello.Tools = []ToolInfo{{Name: "uv"}} // nothing to fetch for the node
	clearOps(c)
	post := func(body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "/api/nodes/a/engine", strings.NewReader(body))
		r.SetPathValue("id", "a")
		c.handleInstallEngine(w, r)
		return w
	}
	if w := post(`{"engine":"vllm","version":"0.34.0"}`); w.Code != 400 {
		t.Errorf("a version the controller did not find itself: %d %s", w.Code, w.Body.String())
	}
	if w := post(`{"engine":"vllm","version":"0.36.0"}`); w.Code != 202 {
		t.Errorf("the update it found: %d %s", w.Code, w.Body.String())
	}
	if vllmAccepts("0.34.9") || !vllmAccepts(vllmVersion) || !vllmAccepts("0.36.0") || !vllmAccepts("1.0.0") || vllmAccepts("0.36.0rc1") {
		t.Error("the node takes the tested version or a newer final one, nothing older")
	}
}

// Attach from the web UI: this machine only, the server is asked before anything is written, and
// the key stays in a file only the node reads.
func TestAttachFromTheController(t *testing.T) {
	f := &fakeOpenAI{key: "sk-test", models: []string{"org/big-model"}}
	srv := f.serve(t)
	n := testNode(t)
	n.rpc = newRPCMgr(n)
	n.ext = newExtEngine(n)
	for _, bad := range []string{"http://192.0.2.10:8000", "http://example.local:8000", "ftp://127.0.0.1"} {
		if err := n.doAttach(EngineAttach{URL: bad, Key: "sk-test"}); err == nil {
			t.Errorf("%s was accepted from the controller", bad)
		}
	}
	if err := n.doAttach(EngineAttach{URL: srv.URL, Key: "wrong", Label: "vLLM"}); err == nil || !strings.Contains(err.Error(), "nothing was changed") {
		t.Errorf("a wrong key: %v", err)
	}
	if _, err := os.Stat(engineConfigPath(n.dataDir)); err == nil {
		t.Fatal("a failed attach wrote engine.json")
	}
	if _, err := os.Stat(engineKeyPath(n.dataDir)); err == nil {
		t.Fatal("a failed attach left the key on the disk")
	}
	if err := n.doAttach(EngineAttach{URL: srv.URL + "/v1/", Key: "sk-test", Label: "vLLM"}); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(engineKeyPath(n.dataDir))
	if err != nil || (unixModes() && st.Mode().Perm() != 0o600) {
		t.Fatalf("key file: %v %v", st, err)
	}
	n.ext.probe(context.Background())
	hb := n.buildHeartbeat()
	if hb.LoadedModel != "org/big-model" || hb.Engine != "vLLM" || hb.EngineManaged {
		t.Errorf("heartbeat: %+v", hb)
	}
	info := n.ext.info()
	b, _ := json.Marshal(info)
	if info == nil || info.URL != srv.URL || !info.HasKey || info.Remote || strings.Contains(string(b), "sk-test") {
		t.Errorf("what the controller is told: %s", b)
	}
	// A new label without typing the key again keeps the key.
	if err := n.doAttach(EngineAttach{URL: srv.URL, Label: "My server"}); err != nil {
		t.Fatalf("relabel without the key: %v", err)
	}
	if got := n.ext.info(); got == nil {
		n.ext.reload()
	}
	n.ext.reload()
	if got := n.ext.info(); got == nil || got.Label != "My server" || !got.HasKey {
		t.Errorf("after relabel: %+v", got)
	}
	// A server set up on the node for another machine is not the controller's to change or detach.
	cfg, _ := loadEngineConfig(n.dataDir)
	cfg.AllowRemote = true
	b, _ = json.Marshal(cfg)
	os.WriteFile(engineConfigPath(n.dataDir), b, 0o600)
	if err := n.doAttach(EngineAttach{}); err == nil || !strings.Contains(err.Error(), "--allow-remote") {
		t.Errorf("detach of a remote setup from the controller: %v", err)
	}
	if err := n.doAttach(EngineAttach{URL: srv.URL, Key: "sk-test"}); err == nil {
		t.Error("a remote setup was overwritten from the controller")
	}
	cfg.AllowRemote = false
	b, _ = json.Marshal(cfg)
	os.WriteFile(engineConfigPath(n.dataDir), b, 0o600)
	// A key file the owner named on the node's command line is kept for the same address.
	own := filepath.Join(t.TempDir(), "own.key")
	os.WriteFile(own, []byte("sk-test\n"), 0o600)
	cfg.KeyFile = own
	b, _ = json.Marshal(cfg)
	os.WriteFile(engineConfigPath(n.dataDir), b, 0o600)
	if err := n.doAttach(EngineAttach{URL: srv.URL, Label: "Renamed"}); err != nil {
		t.Fatalf("relabel of a server attached on the node with its own key file: %v", err)
	}
	if cfg2, _ := loadEngineConfig(n.dataDir); cfg2 == nil || cfg2.KeyFile != own || cfg2.Label != "Renamed" {
		t.Errorf("after relabel: %+v", cfg2)
	}
	if err := n.doAttach(EngineAttach{}); err != nil {
		t.Fatal(err)
	}
	n.ext.reload()
	if n.ext.attached() {
		t.Error("still attached after detach")
	}
	if _, err := os.Stat(engineKeyPath(n.dataDir)); err == nil {
		t.Error("detach left the key on the disk")
	}
	// The controller refuses another machine's address before it asks the node.
	c := bestAllCtl()
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/api/nodes/a/attach", strings.NewReader(`{"url":"http://192.0.2.10:8000","key":"k"}`))
	r.SetPathValue("id", "a")
	c.handleAttachEngine(w, r)
	if w.Code != 400 || !strings.Contains(w.Body.String(), "on the node") {
		t.Errorf("remote address: %d %s", w.Code, w.Body.String())
	}
}
