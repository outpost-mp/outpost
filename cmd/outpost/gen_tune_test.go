package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

// Every model in the list can be sent to a node: its arguments are known, its files have names of their own, and a
// picture with its own settings is valid.
func TestImageCatalogIsSound(t *testing.T) {
	ids := map[string]bool{}
	for i := range imageCatalog {
		d := &imageCatalog[i]
		if ids[d.ID] || !validName(d.Dir()) {
			t.Errorf("%s: a second one, or no folder name", d.ID)
		}
		ids[d.ID] = true
		spec := GenSpec{Kind: d.Kind, Model: d.ID, Dir: d.Dir(), Prompt: "x", Width: d.Size, Height: d.DefaultHeight(), Steps: d.Steps, CFG: d.CFG,
			Sampler: d.Sampler, Frames: d.Frames, FPS: d.FPS, Tune: d.tuneFor(d.Steps)}
		var stored []string
		needsNew := !reflect.DeepEqual(d.Tune, GenTune{})
		for _, f := range d.Files {
			name := f.Match[strings.LastIndex(f.Match, "/")+1:]
			stored = append(stored, name)
			spec.Files = append(spec.Files, GenArg{Flag: f.Flag, File: name})
			needsNew = needsNew || f.Flag == highNoiseFlag || f.Flag == "--llm_vision" || f.Flag == "--tokenizer" || f.Flag == "--audio-vae"
			if f.Bytes <= 0 || !hfRepoRe.MatchString(f.Repo) {
				t.Errorf("%s: %+v", d.ID, f)
			}
		}
		if err := spec.validate(); err != nil {
			t.Errorf("%s: %v", d.ID, err)
		}
		if needsNew && d.MinBuild == 0 {
			t.Errorf("%s would go to nodes that do not know its settings: give it a MinBuild", d.ID)
		}
		if n := len(d.Tune.Sigmas); n > 0 && n != d.Steps+1 {
			t.Errorf("%s: %d sigmas for %d steps", d.ID, n, d.Steps)
		}
		if d.License == "" || !strings.HasPrefix(d.LicenseURL, "https://") || d.About == "" {
			t.Errorf("%s: no license or no description", d.ID)
		}
		if i < 4 { // the first models are matched by part of a name
			continue
		}
		if args := genArgsFrom(stored, d); !reflect.DeepEqual(args, spec.Files) {
			t.Errorf("%s: a node stores %v, found %v", d.ID, stored, args)
		}
	}
}

func TestPickRepoFileByWholePath(t *testing.T) {
	repo := []string{"README.md", "text/tokenizer.json", "other/tokenizer.json", "a/Model-Q4.gguf", "b/Model-Q4.gguf"}
	for match, want := range map[string]string{"text/tokenizer.json": "text/tokenizer.json", "b/Model-Q4.gguf": "b/Model-Q4.gguf", "Model-Q4.gguf": "", "tokenizer.json": ""} {
		if got, err := pickRepoFile(repo, match); got != want || (err == nil) != (want != "") {
			t.Errorf("%s: %q, %v", match, got, err)
		}
	}
	if got, err := pickRepoFile([]string{"Model-Q4.gguf", "tokenizer.json"}, "text/tokenizer.json"); got != "tokenizer.json" || err != nil {
		t.Errorf("among the files of a node: %q, %v", got, err)
	}
}

func TestSDBuildNumbers(t *testing.T) {
	for b, want := range map[string]int{"master-1352-400a530": 1352, "master-abc": 0, "b1": 0, "": 0, "master-x-1": 0, "master--1-a": 0} {
		if got := sdBuildNumber(b); got != want {
			t.Errorf("%q: %d", b, got)
		}
	}
	d := &ImageModelDef{MinBuild: 900}
	if !sdTooOld("master-899-a", d) || sdTooOld("master-900-a", d) || sdTooOld("own build", d) || sdTooOld("master-5-a", &ImageModelDef{}) {
		t.Error("which build is too old")
	}
}

func TestSDRequestCarriesTheModelsSettings(t *testing.T) {
	d := imageModel("qwen-image-21-turbo-q4")
	sp := sdRequestBody(GenSpec{Prompt: "p", Steps: 8, Tune: d.tuneFor(8)})["sample_params"].(map[string]any)
	if !reflect.DeepEqual(sp["custom_sigmas"], d.Tune.Sigmas) || sp["flow_shift"] != nil || sp["scheduler"] != nil {
		t.Errorf("turbo: %v", sp)
	}
	if d.tuneFor(12).Sigmas != nil || len(d.Tune.Sigmas) == 0 {
		t.Error("the fixed schedule went along with another number of steps")
	}
	b := sdRequestBody(GenSpec{Prompt: "p", CFG: 1, Tune: GenTune{Guidance: 4, Scheduler: "logit_normal", VAETiling: true}})
	sp = b["sample_params"].(map[string]any)
	if g := sp["guidance"].(map[string]any); g["distilled_guidance"] != 4.0 || g["txt_cfg"] != 1.0 || sp["scheduler"] != "logit_normal" || b["vae_tiling_params"] == nil {
		t.Errorf("settings: %v", b)
	}
	b = sdRequestBody(GenSpec{Kind: genVideo, Prompt: "p", CFG: 3, Sampler: "euler", Files: []GenArg{{Flag: highNoiseFlag, File: "h"}}, Tune: GenTune{FlowShift: 12}})
	h, _ := b["high_noise_sample_params"].(map[string]any)
	if h["sample_steps"] != -1 || h["sample_method"] != "euler" || h["guidance"].(map[string]any)["txt_cfg"] != 3.0 || b["sample_params"].(map[string]any)["flow_shift"] != 12.0 {
		t.Errorf("a pair of models: %v", b)
	}
	if b := sdRequestBody(GenSpec{Kind: genVideo, Prompt: "p"}); b["high_noise_sample_params"] != nil || b["vae_tiling_params"] != nil {
		t.Errorf("a plain clip: %v", b)
	}
	if err := (&GenSpec{Prompt: "p", Width: 512, Height: 512, Steps: 1, Files: []GenArg{{"-m", "x"}}, Tune: GenTune{Scheduler: "x; y"}}).validate(); err == nil {
		t.Error("an unknown scheduler was taken")
	}
}

// A node that has not been updated is not sent a model whose settings it does not know.
func TestNewModelsWaitForANodeUpdate(t *testing.T) {
	c := genController(t)
	d := imageModel("flux2-klein-4b-q8")
	look := func() GenNode {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.gens.mu.Lock()
		defer c.gens.mu.Unlock()
		return c.genNodesFramesLocked(d, 1024, 1024, 0)[0]
	}
	c.nodes["n"].Hello.Features = []string{"node.gen", "node.video"}
	if n := look(); n.CanRun || !strings.Contains(n.Why, "update this node's Outpost") {
		t.Errorf("an old node: %+v", n)
	}
	c.nodes["n"].Hello.Features = append(c.nodes["n"].Hello.Features, featGenTune, featGenInput)
	c.nodes["n"].Hello.Models = append(c.nodes["n"].Hello.Models, ModelInfo{Name: d.Dir()})
	if n := look(); !n.CanRun || !n.Ready {
		t.Errorf("an updated node: %+v", n)
	}
	c.nodes["n"].Hello.SDRuntime.Build = "master-12-abc"
	if n := look(); !n.CanRun || n.Ready {
		t.Errorf("with a program that is too old, which is replaced first: %+v", n)
	}
}

// A model that needs a newer stable-diffusion.cpp gets it, on the controller and then on the node; others leave it alone.
func TestOldPictureProgramIsReplacedForANewModel(t *testing.T) {
	_, hits, mu := sdCloud(t)
	c := sdPrepController(t)
	d := *imageModel("flux2-klein-4b-q8")
	v := "linux-x64-vulkan"
	h := c.nodes["n"].Hello
	h.Features = append(h.Features, featGenTune, featGenInput)
	h.SDRuntime = &RuntimeInfo{Build: "master-12-old", Variant: v}
	h.Models = []ModelInfo{{Name: d.Dir()}}
	dir := c.runtimeDir() + "/sd-" + v
	os.MkdirAll(dir, 0o755)
	os.WriteFile(dir+"/old.zip", []byte("x"), 0o644)
	os.WriteFile(dir+"/older.zip", []byte("x"), 0o644)
	c.runtimes["sd-"+v] = &RuntimeRec{Build: "master-12-old", Variant: "sd-" + v, Archive: "old.zip"}
	seen := sdNode(t, c, "n", func(string) string { return "" })
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	plain := *imageModel("z-image-turbo-q4")
	h.Models = append(h.Models, ModelInfo{Name: plain.Dir()})
	if err := c.ensureSDOnNode(ctx, "n", &plain); err != nil || len(seen()) != 0 {
		t.Fatalf("a model that any build runs: %v, sent %v", err, seen())
	}
	if err := c.ensureSDOnNode(ctx, "n", &d); err != nil {
		t.Fatal(err)
	}
	if got := seen(); len(got) != 1 || !strings.Contains(got[0], "master-abc") {
		t.Errorf("sent to the node: %v", got)
	}
	mu.Lock()
	n := hits["download"]
	mu.Unlock()
	if n != 1 || c.runtimes["sd-"+v].Build != "master-abc" {
		t.Errorf("%d downloads, build %s", n, c.runtimes["sd-"+v].Build)
	}
	if _, err := os.Stat(dir + "/old.zip"); err != nil {
		t.Error("another node may still be downloading the build before this one")
	}
	if _, err := os.Stat(dir + "/older.zip"); err == nil {
		t.Error("builds pile up")
	}
	if a := c.serveFor("n", "sd-"+v); a == "" || a != c.runtimes["sd-"+v].Archive {
		t.Errorf("the node is served %q", a)
	}

	// Replacing the program ends the picture it is making, so a download by hand waits. A node that is not updated is refused.
	h.SDRuntime = &RuntimeInfo{Build: "master-12-old", Variant: v}
	c.gens.busy["n"] = true
	req := httptest.NewRequest("POST", "/", strings.NewReader(`{"node":"n"}`))
	req.SetPathValue("id", d.ID)
	w := httptest.NewRecorder()
	c.handleImageInstall(w, req)
	if w.Code != 409 || !strings.Contains(w.Body.String(), "making a picture") {
		t.Errorf("%d %s", w.Code, w.Body)
	}
	h.Features = []string{"node.gen"}
	if err := c.ensureSDOnNode(ctx, "n", &d); err == nil || !strings.Contains(err.Error(), "older Outpost") {
		t.Errorf("a node that is not updated: %v", err)
	}
}

func TestPictureProgramThatIsNowhereNewEnough(t *testing.T) {
	c := genController(t)
	v := "linux-x64-vulkan"
	c.gens.sdRel.releases = []ghRelease{}
	name := "sd-master-a-bin-Linux-Ubuntu-24.04-x86_64-vulkan.zip"
	srv := ghReleasesStub(t, fmt.Sprintf(`[{"tag_name":"master-20-a","assets":[{"name":%q}]}]`, name))
	t.Setenv("OUTPOST_GITHUB_API", srv)
	c.runtimes["sd-"+v] = &RuntimeRec{Build: "master-12-old", Archive: "old.zip"}
	_, err := c.ensureSDRuntime(context.Background(), v, &ImageModelDef{Label: "New", MinBuild: 900})
	if err == nil || !strings.Contains(err.Error(), "900") || c.runtimes["sd-"+v].Build != "master-12-old" {
		t.Errorf("%v", err)
	}
}

func ghReleasesStub(t *testing.T, releases string) string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, releases) }))
	t.Cleanup(srv.Close)
	return srv.URL
}
