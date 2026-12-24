package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path"
	"strings"
	"sync"
	"testing"
)

// plantedGitHub answers like GitHub for llama.cpp's repository (upstream) and for Outpost's (ours), serves every file
// under /file/<origin>/<name>, and records which files were fetched.
type plantedGitHub struct {
	mu      sync.Mutex
	fetched []string
}

func (p *plantedGitHub) got() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string{}, p.fetched...)
}

type stubRelease struct {
	tag   string
	files []string
}

func startPlantedGitHub(t *testing.T, upstream, byName, ours []stubRelease) *plantedGitHub {
	t.Helper()
	p := &plantedGitHub{}
	var srv *httptest.Server
	out := func(origin string, r stubRelease) map[string]any {
		as := []map[string]any{}
		for _, f := range r.files {
			as = append(as, map[string]any{"name": f, "size": len("bytes of " + f), "browser_download_url": srv.URL + "/file/" + origin + "/" + f})
		}
		return map[string]any{"tag_name": r.tag, "assets": as}
	}
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if rest, ok := strings.CutPrefix(r.URL.Path, "/file/"); ok {
			p.mu.Lock()
			p.fetched = append(p.fetched, rest)
			p.mu.Unlock()
			w.Write([]byte("bytes of " + path.Base(rest)))
			return
		}
		isOurs := strings.Contains(r.URL.Path, "/"+ghDefaultRepo+"/")
		if strings.HasSuffix(r.URL.Path, "/releases") {
			list := []map[string]any{}
			if isOurs {
				for _, rel := range ours {
					list = append(list, out("ours", rel))
				}
			} else {
				for _, rel := range upstream {
					list = append(list, out("upstream", rel))
				}
			}
			json.NewEncoder(w).Encode(list)
			return
		}
		want := path.Base(r.URL.Path) // .../releases/tags/<tag>
		if isOurs {
			for _, rel := range ours {
				if rel.tag == want {
					json.NewEncoder(w).Encode(out("ours", rel))
					return
				}
			}
		} else {
			for _, rel := range append(append([]stubRelease{}, upstream...), byName...) {
				if rel.tag == want {
					json.NewEncoder(w).Encode(out("upstream", rel))
					return
				}
			}
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("OUTPOST_GITHUB_API", srv.URL)
	return p
}

// The files of Outpost's own llama-compat-<tag> releases are added to llama.cpp's release of that tag. Only the
// compatible builds may come from there: they are the ones checked against the release signature. A file there
// with the name of an ordinary build must never be handed to a node in place of llama.cpp's own.
func TestOrdinaryBuildNeverComesFromCompatRelease(t *testing.T) {
	const pc = "linux-x64-cpu"
	ctx := context.Background()
	noneOfOurs := func(t *testing.T, p *plantedGitHub) {
		t.Helper()
		for _, f := range p.got() {
			if strings.HasPrefix(f, "ours/") {
				t.Errorf("fetched %s: a file from the compatible-builds release was used as an ordinary build", f)
			}
		}
	}

	t.Run("newest release has no file for this system yet", func(t *testing.T) {
		p := startPlantedGitHub(t,
			[]stubRelease{{"b700", []string{"llama-b700-bin-macos-arm64.tar.gz"}}, {"b690", []string{"llama-b690-bin-ubuntu-x64.tar.gz"}}}, nil,
			[]stubRelease{{compatTagPrefix + "b700", []string{"llama-b700-bin-ubuntu-x64.tar.gz", "llama-b700-bin-ubuntu22-arm64.tar.gz"}}})
		rec, err := compatCluster(t, nil).ensureRuntimeBuild(ctx, pc, "")
		if err != nil || rec.Build != "b690" {
			t.Fatalf("got %+v, %v; want llama.cpp's own b690", rec, err)
		}
		noneOfOurs(t, p)
	})

	t.Run("a held build that the recent list no longer reaches", func(t *testing.T) {
		p := startPlantedGitHub(t,
			[]stubRelease{{"b700", []string{"llama-b700-bin-ubuntu-x64.tar.gz"}}},
			[]stubRelease{{"b650", []string{"llama-b650-bin-ubuntu-x64.tar.gz"}}},
			[]stubRelease{{compatTagPrefix + "b650", []string{"llama-b650-bin-ubuntu-x64.tar.gz"}}})
		rec, err := compatCluster(t, nil).ensureRuntimeBuild(ctx, pc, "b650")
		if err != nil || rec.Build != "b650" {
			t.Fatalf("got %+v, %v; want llama.cpp's own b650", rec, err)
		}
		if got := p.got(); len(got) != 1 || got[0] != "upstream/llama-b650-bin-ubuntu-x64.tar.gz" {
			t.Errorf("fetched %v", got)
		}
	})

	t.Run("a release only we have", func(t *testing.T) {
		p := startPlantedGitHub(t, []stubRelease{{"b700", []string{"llama-b700-bin-macos-arm64.tar.gz"}}}, nil,
			[]stubRelease{{compatTagPrefix + "b999", []string{"llama-b999-bin-ubuntu-x64.tar.gz", "cudart-llama-bin-win-cuda-12.4-x64.zip", "llama-b999-bin-win-cuda-12.4-x64.zip"}}})
		c := compatCluster(t, nil)
		for _, v := range []string{pc, "win-x64-cuda"} {
			if rec, err := c.ensureRuntimeBuild(ctx, v, ""); err == nil {
				t.Errorf("%s: got %+v", v, rec)
			}
			if rec, err := c.ensureRuntimeBuild(ctx, v, "b999"); err == nil {
				t.Errorf("%s held to b999: got %+v", v, rec)
			}
		}
		noneOfOurs(t, p)
		rels, err := c.latestReleases(ctx, false)
		if err != nil {
			t.Fatal(err)
		}
		if got := olderBuild(rels, pc, "b700"); got != "" {
			t.Errorf("the build to fall back to from b700 is %q", got)
		}
	})
}

// A compatible build has one name, llama-<tag><suffix>. An archive under another name is not part of the build, so an
// older signed archive (which its own signed checksums still list) cannot be offered again under a newer tag.
func TestCompatBuildHasOneName(t *testing.T) {
	as := func(names ...string) ghRelease {
		var list []map[string]string
		for _, n := range names {
			list = append(list, map[string]string{"name": n})
		}
		b, _ := json.Marshal(map[string]any{"assets": list})
		var r ghRelease
		if err := json.Unmarshal(b, &r); err != nil {
			t.Fatal(err)
		}
		return r
	}
	names := func(r ghRelease) string {
		var out []string
		for _, a := range r.Assets {
			out = append(out, a.Name)
		}
		return strings.Join(out, " ")
	}
	in := as("llama-v1.1.0-bin-ubuntu22-arm64.tar.gz", "llama-v1.3.0-bin-ubuntu22-arm64.tar.gz", "llama-v1.3.0-bin-macos-x64-noavx2.tar.gz",
		"llama-v1.3.0-bin-macos-x64-noavx2-metal.tar.gz", "xllama-v1.3.0-bin-ubuntu22-arm64.tar.gz", "llama-v1.3.0-bin-ubuntu-arm64.tar.gz",
		"SHA256SUMS", "SHA256SUMS.sig", "SHA256SUMS.old", "outpost-linux-amd64")
	want := "llama-v1.3.0-bin-ubuntu22-arm64.tar.gz llama-v1.3.0-bin-macos-x64-noavx2.tar.gz llama-v1.3.0-bin-macos-x64-noavx2-metal.tar.gz SHA256SUMS SHA256SUMS.sig"
	if got := names(compatFiles("v1.3.0", in)); got != want {
		t.Errorf("kept %q\nwant %q", got, want)
	}
	if got := names(compatFiles("v1.4.0", in)); got != "" {
		t.Errorf("a release with no build of its tag kept %q", got)
	}
	if got := names(compatFiles("../v1.3.0", in)); got != "" {
		t.Errorf("a tag that is no build name kept %q", got)
	}
	rels := mergeCompat([]ghRelease{{TagName: "v1.3.0"}}, []ghRelease{{TagName: compatTagPrefix + "v1.3.0", Assets: as("llama-v1.1.0-bin-ubuntu22-arm64.tar.gz", "SHA256SUMS", "SHA256SUMS.sig").Assets}})
	if name, _, _ := assetFor(rels, jetsonVariant, "v1.3.0"); name != "" {
		t.Errorf("v1.3.0 offers %s", name)
	}
	// The last check before a compatible build is kept says the same, whatever list it was found in.
	err := verifyCompatSigned(context.Background(), nil, jetsonVariant, "v1.3.0", "llama-v1.1.0-bin-ubuntu22-arm64.tar.gz", "00")
	if err == nil || !strings.Contains(err.Error(), "is not the file of llama.cpp v1.3.0") {
		t.Errorf("an archive of another tag: %v", err)
	}
}
