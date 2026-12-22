package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestBuildNumberAndOlderOf(t *testing.T) {
	if buildNumber("b6789") != 6789 || buildNumber("llama-compat") != -1 || buildNumber("") != -1 {
		t.Fatal("buildNumber")
	}
	for _, c := range []struct{ a, b, want string }{
		{"b200", "", "b200"},     // no ceiling: the pin
		{"b200", "b150", "b150"}, // a node that cannot run newer than b150
		{"b200", "b300", "b200"}, // a ceiling above the pin does not matter
		{"v1", "v0", "v1"},       // not numbered: the pin wins
	} {
		if got := olderOf(c.a, c.b); got != c.want {
			t.Errorf("olderOf(%s,%s)=%s want %s", c.a, c.b, got, c.want)
		}
	}
}

func TestLlamaSettingsValidation(t *testing.T) {
	for _, ok := range []string{"b6789", "b1", "llama.1-2"} {
		if !llamaBuildRe.MatchString(ok) {
			t.Errorf("build %q should be accepted", ok)
		}
	}
	for _, bad := range []string{"", "../x", "b 1", "b1/../..", strings.Repeat("a", 80)} {
		if llamaBuildRe.MatchString(bad) {
			t.Errorf("build %q should be refused", bad)
		}
	}
	for _, ok := range []string{"ggml-org/llama.cpp", "me/fork_1"} {
		if !llamaRepoRe.MatchString(ok) {
			t.Errorf("repo %q should be accepted", ok)
		}
	}
	for _, bad := range []string{"llama.cpp", "a/b/c", "https://github.com/a/b", "a b/c", "/x"} {
		if llamaRepoRe.MatchString(bad) {
			t.Errorf("repo %q should be refused", bad)
		}
	}
}

// The release list follows the repository in Settings, is cached per repository, and a tag that
// scrolled off the recent list can be fetched by name.
func TestLlamaRepoFollowsSettings(t *testing.T) {
	var mu sync.Mutex
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		switch {
		case strings.HasSuffix(r.URL.Path, "/releases/tags/b5"):
			fmt.Fprint(w, `{"tag_name":"b5","assets":[{"name":"llama-b5-bin-ubuntu-x64.tar.gz","size":1,"browser_download_url":"https://example.invalid/b5"}]}`)
		case strings.Contains(r.URL.Path, "/releases/tags/"):
			http.NotFound(w, r)
		case strings.Contains(r.URL.Path, "acme/fork/releases"):
			fmt.Fprint(w, `[{"tag_name":"f9","assets":[{"name":"llama-f9-bin-ubuntu-x64.tar.gz","size":1,"browser_download_url":"https://example.invalid/f9"}]}]`)
		case strings.Contains(r.URL.Path, "ggml-org/llama.cpp/releases"):
			fmt.Fprint(w, `[{"tag_name":"b9","assets":[{"name":"llama-b9-bin-ubuntu-x64.tar.gz","size":1,"browser_download_url":"https://example.invalid/b9"}]}]`)
		default:
			fmt.Fprint(w, `[]`) // the compatible-builds list
		}
	}))
	defer srv.Close()
	t.Setenv("OUTPOST_GITHUB_API", srv.URL)
	c := &Controller{rtCache: &runtimeCache{}}
	ctx := context.Background()
	if c.llamaRepo() != llamaDefaultRepo || c.llamaPin() != "" {
		t.Fatal("the default is llama.cpp's own repository and the newest build")
	}
	rels, err := c.latestReleases(ctx, false)
	if err != nil || rels[0].TagName != "b9" {
		t.Fatalf("default repo: %+v %v", rels, err)
	}
	c.settings.LlamaRepo = "acme/fork"
	rels, err = c.latestReleases(ctx, false) // not forced: the cache belongs to the other repository
	if err != nil || rels[0].TagName != "f9" {
		t.Fatalf("custom repo: %+v %v", rels, err)
	}
	if r, err := c.releaseByTag(ctx, c.llamaRepo(), "b5"); err != nil || r.TagName != "b5" || len(r.Assets) != 1 {
		t.Fatalf("by tag: %+v %v", r, err)
	}
	if _, err := c.releaseByTag(ctx, c.llamaRepo(), "b404"); err == nil || !strings.Contains(err.Error(), "acme/fork") {
		t.Fatalf("a missing tag should name the repository: %v", err)
	}
}

func TestFailedBuildIsNotRetriedForAnHour(t *testing.T) {
	c := &Controller{rtCache: &runtimeCache{}}
	if c.runtimeBlocked("n", "linux-x64-cpu", "b9") != "" {
		t.Fatal("nothing blocked yet")
	}
	c.setRuntimeBlocked("n", "linux-x64-cpu", "b9", "did not run")
	if c.runtimeBlocked("n", "linux-x64-cpu", "b9") == "" || c.runtimeBlocked("n", "linux-x64-cpu", "b8") != "" || c.runtimeBlocked("m", "linux-x64-cpu", "b9") != "" {
		t.Fatal("only that build on that node is blocked")
	}
	c.clearRuntimeBlocked("n", "linux-x64-cpu", "b9")
	if c.runtimeBlocked("n", "linux-x64-cpu", "b9") != "" {
		t.Fatal("clear")
	}
	c.setFreshBuild("n", &freshBuild{variant: "v", prev: "b8", build: "b9"})
	if f := c.takeFreshBuild("n"); f == nil || f.prev != "b8" || c.takeFreshBuild("n") != nil {
		t.Fatal("a fresh build is taken once")
	}
	if blockedFor.Hours() != 1 {
		t.Fatal("blocked for an hour")
	}
}

// The Settings call stores the pin and the repository, treats the default repository as "unset",
// and refuses values that are not a tag or an owner/name.
func TestLlamaSettingsSave(t *testing.T) {
	c := stubController(t, "", "", "")
	c.rtCache = &runtimeCache{}
	save := func(body string) int {
		rec := httptest.NewRecorder()
		c.handleSaveSettings(rec, httptest.NewRequest("POST", "/", strings.NewReader(body)))
		return rec.Code
	}
	if save(`{"llama_build":"b6789","llama_repo":"acme/fork"}`) != 200 || c.llamaPin() != "b6789" || c.llamaRepo() != "acme/fork" {
		t.Fatalf("save: %q %q", c.llamaPin(), c.llamaRepo())
	}
	v := c.settingsView()
	if v["llama_build"] != "b6789" || v["llama_repo"] != "acme/fork" || v["llama_repo_default"] != llamaDefaultRepo {
		t.Fatalf("view: %v", v)
	}
	if save(`{"llama_build":"../x"}`) != 400 || save(`{"llama_repo":"https://github.com/a/b"}`) != 400 || c.llamaPin() != "b6789" {
		t.Fatal("bad values must be refused and change nothing")
	}
	if save(`{"llama_build":"","llama_repo":"ggml-org/llama.cpp"}`) != 200 || c.llamaPin() != "" || c.settings.LlamaRepo != "" {
		t.Fatalf("back to the default: %q %q", c.llamaPin(), c.settings.LlamaRepo)
	}
}
