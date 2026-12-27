package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// The node's side of making a picture, against a stand-in sd-server that really starts (docs/roadmap/mutation-testing.md, fourth round).

// runFakeSDServer is the test binary standing in for sd-server. It answers only requests that carry the key it was
// started with. Files next to it change what it does: "old" has no key option and does not
// say that it cannot listen, "crash" ends at once, "loading" keeps it from being ready for as long as it is there.
func runFakeSDServer(args []string) {
	here := func(name string) bool {
		_, err := os.Stat(filepath.Join(filepath.Dir(os.Args[0]), name))
		return err == nil
	}
	arg := func(name string) string {
		for i, a := range args {
			if a == name && i+1 < len(args) {
				return args[i+1]
			}
		}
		return ""
	}
	if arg("--listen-port") == "" { // -h, --version
		fmt.Println("stable-diffusion.cpp version fake")
		if !here("old") {
			fmt.Println("  --api-key-file FILE")
		}
		return
	}
	fmt.Println("[INFO] diffusion compute buffer size: 512.00 MB(VRAM)")
	if here("crash") {
		fmt.Println("[ERROR] not enough graphics memory")
		os.Exit(1)
	}
	key := ""
	if f := arg("--api-key-file"); f != "" {
		b, _ := os.ReadFile(f)
		key = strings.TrimSpace(string(b))
	}
	_ = os.WriteFile(filepath.Join(filepath.Dir(os.Args[0]), "args"), []byte(strings.Join(args, "\n")), 0o600)
	for here("loading") { // it opens its port only once the model is loaded
		time.Sleep(20 * time.Millisecond)
	}
	err := http.ListenAndServe("127.0.0.1:"+arg("--listen-port"), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if (key == "") != here("old") || key != "" && r.Header.Get("Authorization") != "Bearer "+key {
			w.WriteHeader(401)
			return
		}
		switch {
		case r.URL.Path == "/sdcpp/v1/models/status":
		case strings.HasSuffix(r.URL.Path, "_gen"):
			b, _ := io.ReadAll(r.Body)
			_ = os.WriteFile(filepath.Join(filepath.Dir(os.Args[0]), "body"), b, 0o600)
			var size struct{ Width, Height int64 }
			_ = json.Unmarshal(b, &size)
			fmt.Printf("[INFO] vae compute buffer size: %d.00 MB(VRAM)\n", size.Width*size.Height/512) // 512 MB for 512 by 512
			io.WriteString(w, `{"id":"job_1"}`)
		default:
			fmt.Fprintf(w, `{"status":"completed","result":{"images":[{"b64_json":%q}]}}`, base64.StdEncoding.EncodeToString([]byte("a picture")))
		}
	}))
	if err != nil && !here("old") {
		fmt.Println("[ERROR] failed to listen on: http://127.0.0.1:" + arg("--listen-port")) // sd-server's words
		os.Exit(1)
	}
}

// sdTestNode is a node with the picture model "img-flux1-schnell-q8" and, with a build name, a stand-in sd-server.
func sdTestNode(t *testing.T, build string) *Node {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("uses links to the test program")
	}
	n := testNode(t)
	n.embed, n.speech, n.rerank, n.decide, n.sd, n.vllm = newEmbedMgr(n), newSpeechMgr(n), newRerankMgr(n), newDecideMgr(n), newSDMgr(n), newVLLMMgr(n)
	t.Cleanup(func() { n.sd.stop() })
	dir := filepath.Join(n.modelsDir(), "img-flux1-schnell-q8")
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "flux.gguf"), []byte("weights"), 0o644)
	b, _ := json.Marshal(modelManifest{Name: "img-flux1-schnell-q8", Files: []ModelFile{{Path: "flux.gguf", Bytes: 7, SHA256: sumHex([]byte("weights"))}}})
	os.WriteFile(filepath.Join(dir, "manifest.json"), b, 0o644)
	if build != "" {
		putFakeSD(t, n, build)
	}
	return n
}

func putFakeSD(t *testing.T, n *Node, build string) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(n.sdDir(), build+"-linux-x64-cpu")
	os.MkdirAll(dir, 0o755)
	if err := os.Symlink(exe, filepath.Join(dir, "sd-server")); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(sdRuntimeRecord{RuntimeInfo: RuntimeInfo{Build: build, Variant: "linux-x64-cpu"}, ServerPath: filepath.Join(dir, "sd-server")})
	os.WriteFile(filepath.Join(n.sdDir(), "current.json"), b, 0o644)
	return dir
}

func fluxSpec() GenSpec {
	return GenSpec{Kind: genImage, Model: "flux1-schnell-q8", Dir: "img-flux1-schnell-q8", Files: []GenArg{{Flag: "--diffusion-model", File: "flux.gguf"}},
		Prompt: "a barn", Width: 512, Height: 512, Steps: 4, CFG: 1, Seed: 5}
}

func runGenJob(t *testing.T, n *Node, spec any) (JobResult, string) {
	t.Helper()
	b, _ := json.Marshal(spec)
	dir := t.TempDir()
	var res JobResult
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	n.runGenerate(ctx, JobDispatch{JobID: "job_1", Kind: "generate", Spec: b}, &res, dir)
	return res, dir
}

func TestNodeMakesAPictureAndKeepsTheServer(t *testing.T) {
	for _, old := range []bool{false, true} {
		n := sdTestNode(t, "b1")
		sd := filepath.Join(n.sdDir(), "b1-linux-x64-cpu")
		if old {
			writeAt(t, filepath.Join(sd, "old"), "")
		}
		res, dir := runGenJob(t, n, fluxSpec())
		if res.Status != "succeeded" {
			t.Fatalf("old build %v: %+v %v", old, res, res.Error)
		}
		var out GenOutput
		json.Unmarshal(res.Output, &out)
		if out.Seed != 5 || out.Format != "png" || out.ComputeBytes != 512<<20 || out.Seconds <= 0 {
			t.Errorf("output: %+v", out)
		}
		files, e := n.collectGenerated(dir, "job_1")
		if e != nil || len(files) != 1 || files[0].Path != "out.png" || files[0].InlineB64 != base64.StdEncoding.EncodeToString([]byte("a picture")) {
			t.Errorf("collected: %+v %v", files, e)
		}
		args, _ := os.ReadFile(filepath.Join(sd, "args"))
		if s := string(args); !strings.Contains(s, "--diffusion-model\n"+filepath.Join(n.modelsDir(), "img-flux1-schnell-q8", "flux.gguf")) || strings.Contains(s, "--api-key-file") == old {
			t.Errorf("started with: %s", s)
		}
		if m, _ := filepath.Glob(filepath.Join(n.dataDir, "sd-key-*")); len(m) != 0 {
			t.Errorf("the key file is still there: %v", m)
		}
		n.sd.mu.Lock()
		pid, busy, used := n.sd.srv.cmd.Process.Pid, n.sd.busy, n.sd.lastUsed
		n.sd.mu.Unlock()
		if busy != 0 || time.Since(used) > time.Minute || filepath.Base(n.sd.modelDir()) != "img-flux1-schnell-q8" {
			t.Errorf("afterwards: busy %d, used %v, model %q", busy, used, n.sd.modelDir())
		}
		// The next picture uses the same server; other options start another one.
		if res, _ := runGenJob(t, n, fluxSpec()); res.Status != "succeeded" || n.sd.srv.cmd.Process.Pid != pid {
			t.Errorf("the second picture: %+v", res)
		}
		spec := fluxSpec()
		spec.Offload = true
		if res, _ := runGenJob(t, n, spec); res.Status != "succeeded" || n.sd.srv.cmd.Process.Pid == pid {
			t.Errorf("with other options: %+v", res)
		}
		n.sd.stop()
		if n.sd.running() || n.sd.modelDir() != "" || n.sd.loadedKey() != "" {
			t.Error("still running after the stop")
		}
	}
}

func TestNodeRefusesPictureJobs(t *testing.T) {
	n := sdTestNode(t, "")
	check := func(what string, spec any, code, text string) {
		t.Helper()
		res, dir := runGenJob(t, n, spec)
		if res.Status != "failed" || res.Error == nil || res.Error.Code != code || !strings.Contains(res.Error.Message, text) {
			t.Errorf("%s: %+v %v", what, res, res.Error)
		}
		if _, e := n.collectGenerated(dir, "job_1"); e == nil || !strings.Contains(e.Message, "no result") {
			t.Errorf("%s left a file: %v", what, e)
		}
	}
	with := func(f func(*GenSpec)) GenSpec { s := fluxSpec(); f(&s); return s }
	check("half a job", "text", "bad_request", "bad generation spec")
	check("no prompt", with(func(s *GenSpec) { s.Prompt = "" }), "bad_request", "prompt")
	check("another kind", with(func(s *GenSpec) { s.Kind = "music" }), "bad_request", "music")
	check("a chat model's folder", with(func(s *GenSpec) { s.Dir = "coder" }), "bad_request", "folder")
	check("a folder outside", with(func(s *GenSpec) { s.Dir = "img-/../x" }), "bad_request", "folder")
	check("a model that is not there", with(func(s *GenSpec) { s.Dir = "img-other" }), "model_missing", "img-other")
	check("a file that is not there", with(func(s *GenSpec) { s.Files = append(s.Files, GenArg{Flag: "--vae", File: "ae"}) }), "model_missing", "ae is missing")
	check("nothing installed", fluxSpec(), "load_failed", "not installed")

	dir := putFakeSD(t, n, "b1")
	writeAt(t, filepath.Join(dir, "crash"), "")
	check("a server that ends while loading", fluxSpec(), "load_failed", "not enough graphics memory")
	if n.sd.running() {
		t.Error("counted as running after it ended")
	}
	os.Remove(filepath.Join(dir, "crash"))
	n2 := sdTestNode(t, "b1")
	writeAt(t, filepath.Join(n2.modelsDir(), "img-flux1-schnell-q8", "flux.gguf"), "weightz")
	n = n2
	check("a damaged model", fluxSpec(), "model_corrupt", "integrity")
}

func TestNodePictureCancelledOrTooLate(t *testing.T) {
	n := sdTestNode(t, "b1")
	b, _ := json.Marshal(fluxSpec())
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var res JobResult
	if n.runGenerate(ctx, JobDispatch{Spec: b}, &res, t.TempDir()); res.Status != "cancelled" {
		t.Errorf("cancelled: %+v", res)
	}
	ctx, cancel = context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	if n.runGenerate(ctx, JobDispatch{Spec: b}, &res, t.TempDir()); res.Status != "timed_out" {
		t.Errorf("too late: %+v", res)
	}
	if n.sd.busy != 0 {
		t.Errorf("busy %d after both", n.sd.busy)
	}
}

func TestCollectGeneratedClip(t *testing.T) {
	n := testNode(t)
	for _, ext := range []string{"webm", "avi", "webp"} {
		dir := t.TempDir()
		writeAt(t, filepath.Join(dir, "out."+ext), "clip")
		if files, e := n.collectGenerated(dir, "j"); e != nil || len(files) != 1 || files[0].Path != "out."+ext {
			t.Errorf("%s: %+v %v", ext, files, e)
		}
	}
	dir := t.TempDir()
	f, _ := os.Create(filepath.Join(dir, "out.webm"))
	f.Truncate(sdInlineMax + 1)
	f.Close()
	if _, e := n.collectGenerated(dir, "j"); e == nil || !strings.Contains(e.Message, "not sharing files") {
		t.Errorf("a big clip needs the file server: %v", e)
	}
}

// What sd-server says when a job goes wrong reaches the person.
func TestSDServerAnswersThatAreNoPicture(t *testing.T) {
	type step struct {
		submit int
		id     string
		status int
		job    string
	}
	run := func(kind string, s step) *ErrInfo {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "_gen") {
				w.WriteHeader(s.submit)
				io.WriteString(w, s.id)
				return
			}
			w.WriteHeader(s.status)
			io.WriteString(w, s.job)
		}))
		defer srv.Close()
		n := &Node{}
		n.sd = &sdMgr{n: n, testURL: srv.URL}
		img, _, e := n.sd.generateExt(context.Background(), "j", n, GenSpec{Kind: kind, Prompt: "x", Width: 512, Height: 512, Steps: 1})
		if e == nil {
			t.Errorf("%s %+v gave %q", kind, s, img)
			return &ErrInfo{}
		}
		return e
	}
	ok := `{"id":"j1"}`
	for _, k := range []struct {
		kind  string
		s     step
		text  string
		again bool
	}{
		{genImage, step{400, "bad size", 200, ""}, "bad size", false},
		{genImage, step{500, "oops", 200, ""}, "oops", true},
		{genImage, step{202, "<html>", 200, ""}, "no answer Outpost can use", true},
		{genImage, step{202, `{}`, 200, ""}, "no answer Outpost can use", true},
		{genImage, step{202, ok, 404, "{}"}, "job status 404", true},
		{genImage, step{202, ok, 200, "{"}, "cannot be read", true},
		{genImage, step{202, ok, 200, `{"status":"failed","error":{"message":"out of memory"}}`}, "out of memory", false},
		{genImage, step{202, ok, 200, `{"status":"cancelled"}`}, "cancelled", false},
		{genImage, step{202, ok, 200, `{"status":"completed"}`}, "no image", true},
		{genImage, step{202, ok, 200, `{"status":"completed","result":{"images":[]}}`}, "no image", true},
		{genImage, step{202, ok, 200, `{"status":"completed","result":{"images":[{"b64_json":""}]}}`}, "cannot be read", true},
		{genImage, step{202, ok, 200, `{"status":"completed","result":{"images":[{"b64_json":"%%"}]}}`}, "cannot be read", true},
		{genVideo, step{202, ok, 200, `{"status":"completed"}`}, "no video", true},
		{genVideo, step{202, ok, 200, `{"status":"completed","result":{}}`}, "no video", true},
		{genVideo, step{202, ok, 200, `{"status":"completed","result":{"b64_json":"%%"}}`}, "cannot be read", true},
	} {
		if e := run(k.kind, k.s); !strings.Contains(e.Message, k.text) || e.Retryable != k.again {
			t.Errorf("%s %+v: %q, try again %v", k.kind, k.s, e.Message, e.Retryable)
		}
	}
	n := &Node{}
	n.sd = &sdMgr{n: n, testURL: "http://127.0.0.1:1"}
	if _, _, e := n.sd.generateExt(context.Background(), "j", n, GenSpec{Prompt: "x"}); e == nil || !e.Retryable {
		t.Errorf("nobody answers: %v", e)
	}
}

func TestSDRequestBodyKinds(t *testing.T) {
	s := fluxSpec()
	s.Negative, s.CFG, s.Steps = "people", 3, 9
	b := sdRequestBody(s)
	sp := b["sample_params"].(map[string]any)
	if b["output_format"] != "png" || b["width"] != 512 || b["negative_prompt"] != "people" || sp["sample_steps"] != 9 || sp["guidance"].(map[string]any)["txt_cfg"] != 3.0 || sp["sample_method"] != nil {
		t.Errorf("picture: %v", b)
	}
	s.Kind, s.Frames, s.FPS, s.Sampler = genVideo, 33, 16, "euler"
	b = sdRequestBody(s)
	if b["output_format"] != "webm" || b["video_frames"] != 33 || b["fps"] != 16 || b["batch_count"] != nil || b["sample_params"].(map[string]any)["sample_method"] != "euler" {
		t.Errorf("clip: %v", b)
	}
}

// ---------- installing the program ----------

func TestNodeInstallsThePictureProgram(t *testing.T) {
	n := sdTestNode(t, "")
	exe, _ := os.Executable()
	real := filepath.Join(t.TempDir(), "sd-server")
	if err := os.Symlink(exe, real); err != nil {
		t.Fatal(err)
	}
	pack := func(name, script string) []byte {
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		w, _ := zw.Create(name)
		io.WriteString(w, script)
		zw.Close()
		return buf.Bytes()
	}
	serve := map[string][]byte{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, ok := serve[r.URL.Path]
		if !ok {
			w.WriteHeader(404)
			return
		}
		w.Write(b)
	}))
	defer srv.Close()
	n.cfg.Controller = srv.URL
	install := func(build string, zip []byte) {
		serve["/v1/runtime/sd-linux-x64-cpu"] = zip
		n.installSDRuntime(RuntimeInstall{Runtime: "sd", Build: build, Variant: "linux-x64-cpu", Archive: "sd.zip", SHA256: sumHex(zip), Bytes: int64(len(zip))})
	}
	current := func() string {
		if r := n.currentSD(); r != nil {
			return r.Build
		}
		return ""
	}
	dirs := func() string {
		var out []string
		ents, _ := os.ReadDir(n.sdDir())
		for _, e := range ents {
			out = append(out, e.Name())
		}
		return strings.Join(out, " ")
	}
	good := pack("build/bin/sd-server", "#!/bin/sh\nexec "+real+" \"$@\"\n")
	install("b1", good)
	if current() != "b1" || dirs() != "b1-linux-x64-cpu current.json current.json.bak" {
		t.Fatalf("first install: %q, on disk %s", current(), dirs())
	}
	for what, zip := range map[string][]byte{"no server in it": pack("readme", "x"), "no zip": []byte("junk"), "does not run": pack("sd-server", "#!/bin/sh\necho broken\nexit 3\n")} {
		install("b2", zip)
		if current() != "b1" || dirs() != "b1-linux-x64-cpu current.json current.json.bak" {
			t.Errorf("%s: %q, on disk %s", what, current(), dirs())
		}
	}
	delete(serve, "/v1/runtime/sd-linux-x64-cpu")
	n.installSDRuntime(RuntimeInstall{Build: "b2", Variant: "linux-x64-cpu", Archive: "sd.zip", Bytes: 3})
	n.installSDRuntime(RuntimeInstall{Build: "../b2", Variant: "linux-x64-cpu", Archive: "sd.zip"})
	n.installSDRuntime(RuntimeInstall{Build: "b2", Variant: "a/b", Archive: "sd.zip"})
	n.installSDRuntime(RuntimeInstall{Build: "b2", Variant: "linux-x64-cpu", Archive: "../sd.zip"})
	n.installSDRuntime(RuntimeInstall{Build: "b1", Variant: "linux-x64-cpu", Archive: "sd.zip"}) // has it: nothing to fetch
	if current() != "b1" {
		t.Errorf("after refused installs: %q", current())
	}
	// A newer build takes the place of the old one.
	install("b3", good)
	if current() != "b3" || dirs() != "b3-linux-x64-cpu current.json current.json.bak" {
		t.Errorf("update: %q, on disk %s", current(), dirs())
	}
	if res, _ := runGenJob(t, n, fluxSpec()); res.Status != "succeeded" {
		t.Errorf("a picture with it: %+v %v", res, res.Error)
	}
	n.sd.stop()
	// A record that cannot be used counts as nothing installed.
	for _, rec := range []string{`{`, `{"build":"b3"}`, `{"build":"b3","server_path":"/nowhere/sd-server"}`} {
		writeAt(t, filepath.Join(n.sdDir(), "current.json"), rec)
		writeAt(t, filepath.Join(n.sdDir(), "current.json.bak"), rec)
		if current() != "" {
			t.Errorf("%s counts as installed", rec)
		}
	}
}

// A vLLM load comes in after a picture asked for the graphics card and before its server runs: the load has stopped
// all other servers by then, so the picture has to give way by itself, and leaves no server beside vLLM.
func TestPictureGivesWayToAVLLMLoadThatIsTakingTheCard(t *testing.T) {
	n, spec := sdTestNode(t, "b1"), fluxSpec()
	n.vllm.setTaking(true)
	if _, err := n.takeGPU(gpuPicture, 0); !errors.Is(err, errVLLMHolds) {
		t.Errorf("a picture got the card: %v", err)
	}
	if err := n.sd.ensure(context.Background(), spec, filepath.Join(n.modelsDir(), spec.Dir)); !errors.Is(err, errVLLMHolds) || n.sd.running() {
		t.Errorf("the picture server: %v, running %v", err, n.sd.running())
	}
	if _, err := n.tuneModel(TuneArgs{Model: "m"}); err == nil || !strings.Contains(err.Error(), "vLLM") {
		t.Errorf("a tuning run beside the load: %v", err)
	}
	n.vllm.setTaking(false)
	if err := n.sd.ensure(context.Background(), spec, filepath.Join(n.modelsDir(), spec.Dir)); err != nil {
		t.Errorf("once the load is over: %v", err)
	}
}
