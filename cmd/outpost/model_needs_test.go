package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLlamaNumber(t *testing.T) {
	for tag, want := range map[string]int{"b13696": 13696, "v1.2.0": 13368, "v9.9.9": -1, "": -1, "nightly": -1} {
		n, ok := llamaNumber(tag)
		if !ok {
			n = -1
		}
		if n != want {
			t.Errorf("llamaNumber(%q) = %d, want %d", tag, n, want)
		}
	}
}

// Every model of the built-in catalog says which llama.cpp its architecture needs, unless every node has it: a new kind
// of model cannot be added without it, and the entry says it before the file's header has been read.
func TestCatalogSaysWhichBuildItNeeds(t *testing.T) {
	old := map[string]bool{"qwen2": true, "qwen3": true}
	var shapes map[string]*ModelShape
	b, err := os.ReadFile("testdata/model_shapes.json")
	if err == nil {
		err = json.Unmarshal(b, &shapes)
	}
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range modelCatalog {
		s := shapes[e.ID]
		if s == nil || old[s.Arch] {
			continue
		}
		if archBuilds[s.Arch] == 0 || e.MinBuild < archBuilds[s.Arch] {
			t.Errorf("%s: MinBuild %d, architecture %q needs %d (model_needs.go)", e.ID, e.MinBuild, s.Arch, archBuilds[s.Arch])
		}
	}
}

func TestLlamaCeilingAndNotes(t *testing.T) {
	c := &Controller{rtCache: &runtimeCache{checked: time.Now()}}
	if err := json.Unmarshal([]byte(`[{"tag_name":"v1.2.0","assets":[{"name":"llama-v1.2.0-bin-ubuntu22-arm64.tar.gz"}]}]`), &c.rtCache.releases); err != nil {
		t.Fatal(err)
	}
	h := &Hello{OS: "linux", Arch: "arm64", Glibc: "2.35", Runtime: &RuntimeInfo{Build: "v1.2.0"}}
	variant, _ := nodeVariant(h)
	if !isCompatVariant(variant) {
		t.Fatalf("test set-up: %s is not a compatible build", variant)
	}
	h.Runtime.Variant = variant
	n := &NodeRec{Hello: h}
	top := c.llamaCeilingLocked(n)
	if top.n != 13368 {
		t.Fatalf("ceiling %+v", top)
	}
	muse := c.llamaNeedLocked("muse-glimmer-1.5-30b-q4km")
	if cannotLoadText(muse, top) != "" || noPicturesText(muse, top) == "" {
		t.Errorf("Muse on v1.2.0 runs without pictures: %+v %q %q", muse, cannotLoadText(muse, top), noPicturesText(muse, top))
	}
	big := llamaNeed{load: archBuilds["nemochonk"]}
	if cannotLoadText(big, top) == "" {
		t.Error("v1.2.0 cannot load NemoChonk")
	}
	h.Runtime = nil // nothing installed yet: what it can get is the newest compatible build
	if top := c.llamaCeilingLocked(n); top.n != 13368 {
		t.Errorf("no llama.cpp yet: ceiling %+v", top)
	}
	h.Runtime = &RuntimeInfo{Build: "v1.2.0", Variant: variant}
	for name, set := range map[string]func(){
		"a version not known here": func() { h.Runtime.Build = "v1.9.0" },
		"builds of another repository": func() {
			c.settings.LlamaRepo = "example/llama.cpp"
		},
	} {
		set()
		if top := c.llamaCeilingLocked(n); top.lacks(big.load) {
			t.Errorf("%s: refused, ceiling %+v", name, top)
		}
	}
	c.settings.LlamaRepo, c.settings.LlamaBuild = "", "b10000"
	h.Runtime = &RuntimeInfo{Build: "v1.2.0", Variant: variant}
	if top := c.llamaCeilingLocked(n); top.n != 13368 {
		t.Errorf("a b number held in Settings leaves a compatible node on its build: %+v", top)
	}
	held := &NodeRec{Hello: &Hello{OS: "linux", Arch: "amd64", Glibc: "2.39"}}
	if cannotLoadText(muse, c.llamaCeilingLocked(held)) == "" {
		t.Error("a build held before the architecture cannot load it")
	}
	c.settings.LlamaBuild = ""
	c.rtCache.checked = time.Time{}
	h.Runtime = &RuntimeInfo{Build: "v1.0.0", Variant: variant}
	if top := c.llamaCeilingLocked(n); top.n != 0 {
		t.Errorf("without an up to date release list nothing is refused: %+v", top)
	}
	// An upstream node gets the newest release when a model needs it, however old its build is now.
	c.settings.LlamaBuild = ""
	up := &NodeRec{Hello: &Hello{OS: "linux", Arch: "amd64", Glibc: "2.39", Runtime: &RuntimeInfo{Build: "b12855", Variant: "ubuntu-x64"}}}
	if top := c.llamaCeilingLocked(up); top.n != 0 {
		t.Errorf("upstream node: ceiling %+v", top)
	}
}

// The settled build stays, except for a load of a model that needs more than it has.
func TestSettledTargetForAModelThatNeedsNewer(t *testing.T) {
	c := &Controller{rtCache: &runtimeCache{stLoaded: true, st: settledState{Build: "b12855", Since: time.Now()}}}
	if err := json.Unmarshal([]byte(`[{"tag_name":"b13696","assets":[{"name":"llama-b13696-bin-ubuntu-x64.tar.gz"}]}]`), &c.rtCache.releases); err != nil {
		t.Fatal(err)
	}
	c.rtCache.checked, c.rtCache.repo = time.Now(), llamaDefaultRepo
	for need, want := range map[int]string{0: "b12855", 10353: "b12855", 13489: "b13696", 14000: "b12855"} {
		ctx := context.Background()
		if need > 0 {
			ctx = wantAtLeastBuild(ctx, need)
		}
		if need == 13489 {
			if got := c.settledTarget(ctx, "n1", "linux-x64-cpu", "b13500"); got != "b13500" {
				t.Errorf("a node whose build is new enough keeps it: %s", got)
			}
		}
		if got := c.settledTarget(ctx, "n1", "linux-x64-cpu", ""); got != want {
			t.Errorf("a model that needs b%d: %s, want %s", need, got, want)
		}
	}
}

func TestPictureFailure(t *testing.T) {
	log := "0.01 I srv load_model: loading model\n0.02 E mtmd_init_from_file: error: mtmd_init_from_file: unknown projector type: muse-glimmer-1.5\n0.02 E srv load_model: failed to load multimodal model, '/m/mmproj.gguf'\n0.03 E main: exiting due to model loading error\n"
	if why := pictureFailure(log); !strings.Contains(why, "muse-glimmer-1.5") {
		t.Errorf("why = %q", why)
	}
	if why := pictureFailure("0.01 E llama_model_load: error loading model: unknown model architecture\n"); why != "" {
		t.Errorf("a model that does not load is not the pictures' fault: %q", why)
	}
}

// A projector that does not load: the model runs without it and says so. A model that does not load at all still fails.
func TestLoadWithoutPictures(t *testing.T) {
	for _, mode := range []string{"mmproj", "model"} {
		t.Run(mode, func(t *testing.T) {
			l, rt, _ := fakeLlamaProc(t)
			n := l.n
			n.vllm = newVLLMMgr(n)
			sent := recordNodeSends(t, n)
			t.Cleanup(func() { l.stop() })
			t.Setenv("OUTPOST_FAKE_BROKEN", mode)
			rt.Build, rt.Variant = "v1.2.0", "ubuntu-x64"
			b, _ := json.Marshal(rt)
			os.MkdirAll(n.llamaDir(), 0o755)
			if err := os.WriteFile(filepath.Join(n.llamaDir(), "current.json"), b, 0o644); err != nil {
				t.Fatal(err)
			}
			n.specHelp = map[string]map[string]bool{rt.ServerPath: {}}
			n.moeHelp = map[string]bool{}
			for _, f := range []string{moeCacheFlag, moeCacheFitFlag, loadModeFlag, "--slot-save-path", "--fit-target", cacheF8} {
				n.moeHelp[rt.ServerPath+"\x00"+f] = false
			}
			dir := filepath.Join(n.modelsDir(), "m1")
			os.MkdirAll(dir, 0o755)
			var files []ModelFile
			for _, name := range []string{"a.gguf", "mmproj-a.gguf"} {
				data := []byte("not a real model")
				os.WriteFile(filepath.Join(dir, name), data, 0o644)
				sum := sha256.Sum256(data)
				files = append(files, ModelFile{Path: name, SHA256: hex.EncodeToString(sum[:]), Bytes: int64(len(data))})
			}
			mb, _ := json.Marshal(modelManifest{Name: "m1", Files: files})
			os.WriteFile(filepath.Join(dir, "manifest.json"), mb, 0o644)

			ml := ModelLoad{Name: "m1", GPULayers: "0", Ctx: 4096}
			l.loadAt(ml, l.beginLoad(ml.Name))
			_, ready, _, lastErr := l.status()
			var last OpStatus
			for _, env := range sent() {
				var st OpStatus
				if env.Type == "node.op_status" && json.Unmarshal(env.Body, &st) == nil && st.Op == "model.load" {
					last = st
				}
			}
			if mode == "model" {
				if ready || !strings.Contains(lastErr, "unknown model architecture") {
					t.Fatalf("a model that does not load: ready %v, %+v (%s)", ready, last, lastErr)
				}
				return
			}
			if !ready || last.State != "ready" || !strings.Contains(last.Detail, "without pictures") || !strings.Contains(last.Detail, "muse-glimmer-1.5") {
				t.Fatalf("ready %v, %+v (%s)", ready, last, lastErr)
			}
			if !l.look().noPics {
				t.Error("the heartbeat does not say that pictures are missing")
			}
		})
	}
}
