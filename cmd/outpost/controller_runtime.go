package main

// llama.cpp builds: the controller picks the newest release on GitHub that has
// a binary for a node's platform/GPU, downloads it once, and serves it to nodes.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"outpost/internal/netguard"
)

// runtimeAssets maps an Outpost variant to the llama.cpp release asset suffix.
var runtimeAssets = map[string]string{
	"linux-x64-cpu":      "-bin-ubuntu-x64.tar.gz",
	"linux-x64-vulkan":   "-bin-ubuntu-vulkan-x64.tar.gz",
	"linux-arm64-cpu":    "-bin-ubuntu-arm64.tar.gz",
	"linux-arm64-vulkan": "-bin-ubuntu-vulkan-arm64.tar.gz",
	"win-x64-cpu":        "-bin-win-cpu-x64.zip",
	"win-x64-vulkan":     "-bin-win-vulkan-x64.zip",
	"win-x64-cuda":       cudaAssetSuffix, // NVIDIA, tried by the GPU speed check (cuda.go)
	"win-arm64-cpu":      "-bin-win-cpu-arm64.zip",
	"macos-arm64":        "-bin-macos-arm64.tar.gz",
	"macos-x64":          "-bin-macos-x64.tar.gz", // not published after b13171; no node gets it any more (nodeVariant)
	// Compatible builds made by Outpost's own CI (.github/workflows/llama-compat.yml) for
	// machines the upstream releases cannot run on: Ubuntu arm64 older than 24.04 (glibc below
	// 2.38, e.g. a Jetson on JetPack 6) and Intel Macs, which upstream has no builds for since b13171.
	// The Mac builds need only AVX, so they also run on a Mac Pro 2013 and older.
	// (Only a CPU build for arm64: an older Ubuntu has no usable Vulkan toolchain in CI.)
	"linux-arm64-cpu-compat": "-bin-ubuntu22-arm64.tar.gz",
	"macos-x64-compat":       "-bin-macos-x64-noavx2.tar.gz",
	// The same AVX-only build with Metal on, for Intel Macs with a discrete GPU. Used only on a
	// node with a discrete GPU; the GPU speed check (node_gpucheck.go) decides whether loads use it.
	"macos-x64-compat-metal": "-bin-macos-x64-noavx2-metal.tar.gz",
}

// upstreamGlibcArm64 is the glibc the upstream Ubuntu arm64 releases need (built on Ubuntu 24.04).
const upstreamGlibcArm64 = "2.38"

// compatOf returns the compatible-build variant for variant, or "" when there is none.
func compatOf(variant string) string {
	switch variant {
	case "linux-arm64-cpu", "linux-arm64-vulkan":
		return "linux-arm64-cpu-compat"
	}
	return ""
}

// glibcBelow reports whether the node's glibc is known and older than want.
func glibcBelow(have, want string) bool { return have != "" && compareVersions(have, want) < 0 }

// nodeVariant picks the llama.cpp build for a node. GPU nodes get Vulkan,
// which covers AMD, Intel and NVIDIA cards without vendor toolkits.
func nodeVariant(h *Hello) (variant, note string) {
	hasGPU := len(h.IntegratedGPUs) > 0 // integrated graphics get the Vulkan build too; the speed check decides
	for _, g := range h.GPUs {
		if g.Vendor != "apple" {
			hasGPU = true
		}
	}
	if v := buildForMissingGPU(h, h.Runtime); v != "" {
		return v, ""
	}
	arch := map[string]string{"amd64": "x64", "arm64": "arm64"}[h.Arch]
	if arch == "" {
		return "", "llama.cpp has no build for this kind of processor"
	}
	switch h.OS {
	case "linux":
		v, note := "linux-"+arch+"-cpu", ""
		if hasGPU && h.VulkanAvailable {
			v = "linux-" + arch + "-vulkan"
		} else if hasGPU {
			note = "GPU found but no Vulkan driver; install the vulkan loader and mesa drivers (sudo apt install libvulkan1 mesa-vulkan-drivers) to use it"
		}
		if arch == "arm64" && glibcBelow(h.Glibc, upstreamGlibcArm64) {
			v = "linux-arm64-cpu-compat"
			note = "this system's glibc " + h.Glibc + " is too old for the upstream llama.cpp builds, so Outpost uses its own CPU-only build; GPU use needs Ubuntu 24.04 or newer"
		}
		return v, note
	case "windows":
		if hasGPU && arch == "x64" {
			return pickWinGPUVariant(h), ""
		}
		return "win-" + arch + "-cpu", ""
	case "darwin":
		if arch == "x64" { // with AVX2 or without: upstream stopped publishing builds for Intel Macs
			if len(h.GPUs) > 0 && h.MetalFailed == "" {
				return "macos-x64-compat-metal", ""
			}
			return "macos-x64-compat", ""
		}
		return "macos-" + arch, ""
	}
	return "", "llama.cpp has no build for this operating system"
}

type RuntimeRec struct {
	Variant    string    `json:"variant"`
	Build      string    `json:"build"`
	Archive    string    `json:"archive"`
	SHA256     string    `json:"sha256"`
	Bytes      int64     `json:"bytes"`
	Downloaded time.Time `json:"downloaded"`
	Repo       string    `json:"repo,omitempty"` // the GitHub repository it came from; empty = llama.cpp's own (older records)
}

type ghRelease struct {
	TagName string `json:"tag_name"`
	Assets  []struct {
		Name   string `json:"name"`
		Size   int64  `json:"size"`
		URL    string `json:"browser_download_url"`
		Digest string `json:"digest"` // "sha256:<hex>", published by GitHub for release assets uploaded since mid-2025
	} `json:"assets"`
}

// assetDigest is the SHA-256 GitHub publishes for the asset called name ("" when the release has none).
func assetDigest(rels []ghRelease, name string) string {
	for _, r := range rels {
		for _, a := range r.Assets {
			if a.Name == name && strings.HasPrefix(a.Digest, "sha256:") {
				return strings.ToLower(strings.TrimPrefix(a.Digest, "sha256:"))
			}
		}
	}
	return ""
}

// verifyDownload checks a downloaded file against the digest GitHub publishes for it. With no published digest
// it passes (older releases have none); on a mismatch the file is removed so the next try starts clean.
func verifyDownload(path, name, got, want string) error {
	if want == "" || strings.EqualFold(got, want) {
		return nil
	}
	os.Remove(path)
	return fmt.Errorf("%s does not match the SHA-256 GitHub publishes for it (got %s, want %s); the download was removed: try again", name, got, want)
}

type blockedBuild struct {
	msg string
	at  time.Time
}

type runtimeCache struct {
	mu       sync.Mutex
	checked  time.Time
	repo     string // the repository releases was fetched from
	releases []ghRelease
	fetching sync.Mutex // held while the list is fetched, before mu: mu is never held during a request
	failed   time.Time  // when the last fetch could not reach GitHub, and why (relRetryWait)
	failErr  error
	compat   []ghRelease // the last list of compatible builds that could be looked up
	locks    map[string]*sync.Mutex
	ceiling  map[string]string       // node|variant -> newest build known to run on that node (older glibc)
	cudaBad  map[string]time.Time    // node -> when a CUDA install last failed there
	blocked  map[string]blockedBuild // node|variant|build -> this build needs a newer glibc and no older release can help
	fresh    map[string]freshBuild   // node -> a build installed for the load now starting, and the one it replaced
	serve    map[string]string       // node|variant -> archive that node fetches next (it may not be the newest one kept)
	stMu     sync.Mutex              // guards st; a leaf lock (llama_settled.go): nothing else is taken or awaited while it is held
	st       settledState
	stLoaded bool
}

// freshBuild is a llama.cpp build a node switched to for the current model load.
type freshBuild struct{ variant, prev, build string }

func (c *Controller) runtimeDir() string { return filepath.Join(c.dataDir, "runtime") }

func (c *Controller) loadRuntimes() {
	c.runtimes = map[string]*RuntimeRec{}
	c.rtCache = &runtimeCache{locks: map[string]*sync.Mutex{}, ceiling: map[string]string{}, blocked: map[string]blockedBuild{}}
	entries, _ := os.ReadDir(c.runtimeDir())
	for _, e := range entries {
		b, err := os.ReadFile(filepath.Join(c.runtimeDir(), e.Name(), "runtime.json"))
		if err != nil {
			continue
		}
		var r RuntimeRec
		if json.Unmarshal(b, &r) == nil && r.Variant == e.Name() {
			c.runtimes[r.Variant] = &r
		}
	}
}

// llamaDefaultRepo is where llama.cpp builds come from unless Settings names another repository.
const llamaDefaultRepo = "ggml-org/llama.cpp"

var (
	llamaRepoRe  = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
	llamaBuildRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,59}$`)
)

// llamaRepo is the GitHub repository (owner/name) llama.cpp builds are taken from.
func (c *Controller) llamaRepo() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if r := c.settings.LlamaRepo; r != "" {
		return r
	}
	return llamaDefaultRepo
}

// llamaPin is the build tag every node is held to, or "" for the newest release (the default).
func (c *Controller) llamaPin() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.settings.LlamaBuild
}

// buildNumber reads the number in a llama.cpp tag such as b6789, or -1.
func buildNumber(tag string) int {
	n, err := strconv.Atoi(strings.TrimPrefix(tag, "b"))
	if err != nil {
		return -1
	}
	return n
}

// olderOf returns the lower of two build tags when both are numbered, else a (the first wins).
func olderOf(a, b string) string {
	if na, nb := buildNumber(a), buildNumber(b); na >= 0 && nb >= 0 && nb < na {
		return b
	}
	return a
}

func (c *Controller) ghAPIBase() string {
	if u := os.Getenv("OUTPOST_GITHUB_API"); u != "" { // for testing against a stub
		return strings.TrimRight(u, "/")
	}
	return "https://api.github.com"
}

// relRetryWait is how long a failed look-up of the llama.cpp releases is remembered. Every model load looks the list up,
// also when the node has the model and llama.cpp: without this each of them waited for a connection that hangs.
const relRetryWait = 3 * time.Minute

// compatRetryWait is how long a list without a fresh look at the compatible builds is used.
const compatRetryWait = 10 * time.Minute

// latestReleases lists recent llama.cpp releases (cached for an hour, per repository). While GitHub cannot be reached
// it answers with the last error at once for relRetryWait; force asks again.
func (c *Controller) latestReleases(ctx context.Context, force bool) ([]ghRelease, error) {
	repo := c.llamaRepo()
	rc := c.rtCache
	known := func() ([]ghRelease, error, bool) {
		rc.mu.Lock()
		defer rc.mu.Unlock()
		if rc.releases != nil && rc.repo == repo && time.Since(rc.checked) < time.Hour {
			return rc.releases, nil, true
		}
		if rc.failErr != nil && time.Since(rc.failed) < relRetryWait {
			return nil, rc.failErr, true
		}
		return nil, nil, false
	}
	rc.fetching.Lock()
	defer rc.fetching.Unlock()
	if !force {
		if rels, err, ok := known(); ok {
			return rels, err
		}
	}
	base := c.ghAPIBase()
	// The compatible-builds list does not depend on the upstream one, so fetch both at once.
	var compat []ghRelease
	var compatErr error
	done := make(chan struct{})
	go func() {
		defer close(done)
		compat, compatErr = c.fetchCompatReleases(ctx, base)
	}()
	rels, err := fetchGHReleases(ctx, base+"/repos/"+repo+"/releases?per_page=20")
	<-done
	rc.mu.Lock()
	defer rc.mu.Unlock()
	rc.failed, rc.failErr = time.Time{}, nil
	if err != nil {
		if netguard.Unreachable(err) && ctx.Err() == nil {
			rc.failed, rc.failErr = time.Now(), err
		}
		return nil, err
	}
	checked := time.Now()
	if compatErr == nil {
		rc.compat = compat
	} else { // not "there are none": what was there before still is, and it is looked up again soon
		log.Printf("the compatible llama.cpp builds could not be looked up: %v", explainErr(compatErr))
		compat, checked = rc.compat, checked.Add(compatRetryWait-time.Hour)
	}
	rels = mergeCompat(rels, compat)
	rc.releases, rc.checked, rc.repo = rels, checked, repo
	return rels, nil
}

// releaseByTag fetches one release, for a pinned build that has scrolled out of the recent list.
// The error is errNoRelease when GitHub says that there is none.
func (c *Controller) releaseByTag(ctx context.Context, repo, tag string) (ghRelease, error) {
	req, _ := http.NewRequestWithContext(ctx, "GET", c.ghAPIBase()+"/repos/"+repo+"/releases/tags/"+url.PathEscape(tag), nil)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "outpost/"+Version)
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		return ghRelease{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == 404 {
		return ghRelease{}, fmt.Errorf("%s has %w %s", repo, errNoRelease, tag)
	}
	if resp.StatusCode != 200 {
		return ghRelease{}, errGitHub(resp)
	}
	var r ghRelease
	if err := json.NewDecoder(resp.Body).Decode(&r); err != nil {
		return ghRelease{}, err
	}
	return r, nil
}

// errGitHub says why GitHub refused. Without a sign-in it answers 60 requests an hour from one internet address, which
// every machine at home shares, and past that it says 403: not a refusal that needs fixing, only a wait.
func errGitHub(resp *http.Response) error {
	if (resp.StatusCode == 403 || resp.StatusCode == 429) && resp.Header.Get("X-RateLimit-Remaining") == "0" {
		wait := "within the hour"
		if at, err := strconv.ParseInt(resp.Header.Get("X-RateLimit-Reset"), 10, 64); err == nil {
			if d := time.Until(time.Unix(at, 0)); d > 0 && d < 2*time.Hour {
				wait = fmt.Sprintf("in about %d min", int(d.Minutes())+1)
			}
		}
		return fmt.Errorf("GitHub answers only 60 requests an hour from one internet address and yours has used them; try again %s", wait)
	}
	return fmt.Errorf("GitHub: %s", httpSays(resp.StatusCode))
}

func fetchGHReleases(ctx context.Context, url string) ([]ghRelease, error) {
	req, _ := http.NewRequestWithContext(ctx, "GET", url, nil)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "outpost/"+Version)
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, errGitHub(resp)
	}
	var rels []ghRelease
	if err := json.NewDecoder(resp.Body).Decode(&rels); err != nil {
		return nil, err
	}
	return rels, nil
}

// compatRepo is where Outpost's CI publishes the compatible llama.cpp builds.
func compatRepo() string {
	if r := os.Getenv("OUTPOST_COMPAT_REPO"); r != "" {
		return r
	}
	return ghDefaultRepo
}

// fetchCompatReleases lists the compatible builds. A failure here only means nodes that need a
// compatible build cannot get a new one yet; upstream builds are unaffected.
func (c *Controller) fetchCompatReleases(ctx context.Context, base string) ([]ghRelease, error) {
	// They share the list with Outpost's own releases, several a day, so the newest one can be past the first page.
	for page := 1; page <= 3; page++ {
		rels, err := fetchGHReleases(ctx, fmt.Sprintf("%s/repos/%s/releases?per_page=100&page=%d", base, compatRepo(), page))
		if err != nil {
			return nil, err
		}
		if slices.ContainsFunc(rels, func(r ghRelease) bool { return strings.HasPrefix(r.TagName, compatTagPrefix) && len(r.Assets) > 0 }) {
			return rels, nil
		}
		if len(rels) < 100 {
			break
		}
	}
	return nil, nil
}

// compatTagPrefix comes before the llama.cpp tag in the name of a compatible build's release.
const compatTagPrefix = "llama-compat-"

// compatFiles keeps, of the files in our release llama-compat-<tag>, only what a compatible build of llama.cpp <tag>
// is made of: the archives llama-compat.yml publishes, under the one name each may have (llama-<tag><suffix> for
// the variants called "-compat"), and the signed checksums. Everything else is dropped before the release is used.
//
// The files of that release are added to llama.cpp's own release of the same tag (mergeCompat). Without this, a
// file there with the name of an ordinary build would have stood in for llama.cpp's own whenever that one was not
// listed, and ordinary builds are not checked against the release signature (verifyCompatSigned). The exact name
// also keeps an older signed archive from being offered again under a newer tag.
func compatFiles(tag string, r ghRelease) ghRelease {
	out := ghRelease{TagName: r.TagName}
	if !llamaBuildRe.MatchString(tag) {
		return out
	}
	builds := 0
	for _, a := range r.Assets {
		ok := a.Name == "SHA256SUMS" || a.Name == sumsSigName
		for variant, suffix := range runtimeAssets {
			if isCompatVariant(variant) && a.Name == "llama-"+tag+suffix {
				ok = true
				builds++
			}
		}
		if ok {
			out.Assets = append(out.Assets, a)
		}
	}
	if builds == 0 {
		out.Assets = nil // checksums alone do not make a build
	}
	return out
}

// compatBuildName is the only name the archive of a compatible build may have, or "" when variant is not one.
func compatBuildName(variant, build string) string {
	if !isCompatVariant(variant) || runtimeAssets[variant] == "" {
		return ""
	}
	return "llama-" + build + runtimeAssets[variant]
}

// mergeCompat adds the compatible builds to the matching upstream releases, so every
// later lookup (newest, older, common build) treats them as one more asset of that release.
// Releases there are tagged llama-compat-<upstream tag>. When the upstream release is not
// in the recent list (llama.cpp publishes many builds a day, so a tag can scroll off, or
// the newest tag may not be the newest release) the compatible build is added as a release
// of its own, after the upstream ones. Only the files of a compatible build are taken (compatFiles).
func mergeCompat(rels, compat []ghRelease) []ghRelease {
	merged := map[string]bool{}
	for _, r := range compat { // newest first, as GitHub lists them
		t, ok := strings.CutPrefix(r.TagName, compatTagPrefix)
		if !ok {
			continue
		}
		r = compatFiles(t, r)
		if len(r.Assets) == 0 {
			continue
		}
		found := false
		for i := range rels {
			if rels[i].TagName == t {
				rels[i].Assets = append(rels[i].Assets, r.Assets...)
				found = true
			}
		}
		if !found && !merged[t] {
			rels = append(rels, ghRelease{TagName: t, Assets: r.Assets})
		}
		merged[t] = true
	}
	return rels
}

// newestAsset finds the newest release with a binary for variant.
func newestAsset(rels []ghRelease, variant string) (build, name, url string, size int64) {
	suffix := runtimeAssets[variant]
	for _, r := range rels {
		for _, a := range r.Assets {
			if strings.HasSuffix(a.Name, suffix) && !strings.HasPrefix(a.Name, "cudart") {
				return r.TagName, a.Name, a.URL, a.Size
			}
		}
	}
	return "", "", "", 0
}

// olderBuild returns the next release after current (listed newest first)
// that has a binary for variant.
func olderBuild(rels []ghRelease, variant, current string) string {
	suffix := runtimeAssets[variant]
	seen := false
	for _, r := range rels {
		if !seen {
			seen = r.TagName == current
			continue
		}
		for _, a := range r.Assets {
			if strings.HasSuffix(a.Name, suffix) && !strings.HasPrefix(a.Name, "cudart") {
				return r.TagName
			}
		}
	}
	return ""
}

func (c *Controller) runtimeCeiling(node, variant string) string {
	c.rtCache.mu.Lock()
	defer c.rtCache.mu.Unlock()
	return c.rtCache.ceiling[node+"|"+variant]
}

func (c *Controller) setRuntimeCeiling(node, variant, build string) {
	c.rtCache.mu.Lock()
	c.rtCache.ceiling[node+"|"+variant] = build
	c.rtCache.mu.Unlock()
}

// blockedFor is how long a build that failed on a node is not tried there again.
const blockedFor = time.Hour

func (c *Controller) runtimeBlocked(node, variant, build string) string {
	c.rtCache.mu.Lock()
	defer c.rtCache.mu.Unlock()
	b := c.rtCache.blocked[node+"|"+variant+"|"+build]
	if time.Since(b.at) > blockedFor { // the OS may have been upgraded since
		return ""
	}
	return b.msg
}

func (c *Controller) setRuntimeBlocked(node, variant, build, msg string) {
	c.rtCache.mu.Lock()
	if c.rtCache.blocked == nil {
		c.rtCache.blocked = map[string]blockedBuild{}
	}
	c.rtCache.blocked[node+"|"+variant+"|"+build] = blockedBuild{msg, time.Now()}
	c.rtCache.mu.Unlock()
}

// assetFor finds variant's binary in a specific release.
func assetFor(rels []ghRelease, variant, build string) (name, url string, size int64) {
	suffix := runtimeAssets[variant]
	for _, r := range rels {
		if r.TagName != build {
			continue
		}
		for _, a := range r.Assets {
			if strings.HasSuffix(a.Name, suffix) && !strings.HasPrefix(a.Name, "cudart") {
				return a.Name, a.URL, a.Size
			}
		}
	}
	return "", "", 0
}

// commonBuild is the newest release that has binaries for every variant, so
// pooled nodes speak the same RPC protocol.
func commonBuild(rels []ghRelease, variants []string) string {
	for _, r := range rels {
		ok := true
		for _, v := range variants {
			if name, _, _ := assetFor([]ghRelease{r}, v, r.TagName); name == "" {
				ok = false
				break
			}
		}
		if ok {
			return r.TagName
		}
	}
	return ""
}

var errNoRelease = errors.New("no release")

// noBuildError says that a llama.cpp release has no file for a variant.
type noBuildError struct{ build, variant string }

func (e *noBuildError) Error() string {
	return fmt.Sprintf("llama.cpp %s has no %s build", e.build, e.variant)
}

// ensureRuntimeBuild makes sure a build for variant is on the controller: the
// given build, or the newest one when build is "". When that one cannot be looked up or
// downloaded, it returns the build the controller has instead, without an error, so that a node
// without llama.cpp still gets one: a caller that needs the given build compares rec.Build.
func (c *Controller) ensureRuntimeBuild(ctx context.Context, variant, wantBuild string) (*RuntimeRec, error) {
	if _, ok := runtimeAssets[variant]; !ok {
		return nil, fmt.Errorf("there is no llama.cpp build called %s: update the controller", variant)
	}
	c.rtCache.mu.Lock()
	lk := c.rtCache.locks[variant]
	if lk == nil {
		lk = &sync.Mutex{}
		c.rtCache.locks[variant] = lk
	}
	c.rtCache.mu.Unlock()
	lk.Lock()
	defer lk.Unlock()

	repo := c.llamaRepo()
	c.mu.Lock()
	have := c.runtimes[variant]
	c.mu.Unlock()
	if have != nil && have.Repo != repo && !(have.Repo == "" && repo == llamaDefaultRepo) {
		have = nil // downloaded from another repository: its tags mean something else
	}
	if have != nil && wantBuild != "" && have.Build == wantBuild {
		return have, nil
	}
	if wantBuild != "" {
		if r := c.keptRec(variant, wantBuild, repo); r != nil {
			return r, nil // an older build still on disk (a trial node and the settled nodes run different ones)
		}
	}
	rels, err := c.latestReleases(ctx, false)
	if err != nil {
		if have != nil {
			log.Printf("llama.cpp release check failed (%v); using %s", explainErr(err), have.Build)
			return have, nil
		}
		return nil, err
	}
	build, name, url, size := newestAsset(rels, variant)
	if wantBuild != "" {
		build = wantBuild
		name, url, size = assetFor(rels, variant, wantBuild)
		if name == "" { // an older tag than the recent list reaches: ask for it by name
			from, tag := repo, wantBuild
			if isCompatVariant(variant) {
				from, tag = compatRepo(), compatTagPrefix+wantBuild
			}
			r, err := c.releaseByTag(ctx, from, tag)
			if err != nil && !errors.Is(err, errNoRelease) {
				return nil, fmt.Errorf("looking up llama.cpp %s: %w", wantBuild, err)
			}
			if isCompatVariant(variant) {
				r = compatFiles(wantBuild, r)
			}
			rels = []ghRelease{{TagName: wantBuild, Assets: r.Assets}}
			name, url, size = assetFor(rels, variant, wantBuild)
		}
		if name == "" {
			return nil, &noBuildError{wantBuild, variant}
		}
	}
	if build == "" {
		if have != nil {
			return have, nil
		}
		return nil, fmt.Errorf("no recent llama.cpp release has a %s build", variant)
	}
	if have != nil && have.Build == build {
		return have, nil
	}
	if r := c.keptRec(variant, build, repo); r != nil {
		return r, nil
	}
	dir := filepath.Join(c.runtimeDir(), variant)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	log.Printf("downloading llama.cpp %s for %s (%s)", build, variant, humanBytes(size))
	sum, err := downloadResumable(ctx, &http.Client{}, url, "", filepath.Join(dir, name), size, func(int64) {})
	if err != nil {
		if have != nil && netguard.Unreachable(err) && ctx.Err() == nil {
			log.Printf("llama.cpp %s could not be downloaded (%v); using %s", build, explainErr(err), have.Build)
			return have, nil
		}
		return nil, fmt.Errorf("download %s: %w", name, err)
	}
	if err := verifyDownload(filepath.Join(dir, name), name, sum, assetDigest(rels, name)); err != nil {
		return nil, err
	}
	if err := verifyCompatSigned(ctx, rels, variant, build, name, sum); err != nil {
		os.Remove(filepath.Join(dir, name))
		return nil, err
	}
	if comp := companionFor(variant); comp != "" {
		// The CUDA build needs its runtime libraries next to it: fold both zips into one archive.
		curl, csize := findAssetNamed(rels, build, comp)
		if curl == "" {
			return nil, fmt.Errorf("llama.cpp %s has no file %s: hold another build under Settings → Updates", build, comp)
		}
		cpath := filepath.Join(dir, comp)
		csum, err := downloadResumable(ctx, &http.Client{}, curl, "", cpath, csize, func(int64) {})
		if err != nil {
			return nil, fmt.Errorf("download %s: %w", comp, err)
		}
		if err := verifyDownload(cpath, comp, csum, assetDigest(rels, comp)); err != nil {
			return nil, err
		}
		merged := filepath.Join(dir, "merged-"+name)
		var msize int64
		if sum, msize, err = mergeZips(merged, filepath.Join(dir, name), cpath); err != nil {
			return nil, fmt.Errorf("combining %s and %s: %w", name, comp, err)
		}
		os.Remove(cpath)
		if err := renameSynced(merged, filepath.Join(dir, name)); err != nil {
			return nil, err
		}
		size = msize
	}
	rec := &RuntimeRec{Variant: variant, Build: build, Archive: name, SHA256: sum, Bytes: size, Downloaded: time.Now(), Repo: repo}
	b, _ := json.MarshalIndent(rec, "", "  ")
	if err := writeFileAtomic(filepath.Join(dir, "runtime.json"), b, 0o644); err != nil {
		return nil, err
	}
	c.saveKeptRec(rec)
	c.mu.Lock()
	c.runtimes[variant] = rec
	c.mu.Unlock()
	return rec, nil
}

func (c *Controller) handleServeRuntime(w http.ResponseWriter, r *http.Request) {
	if c.nodeFromBearer(r) == nil {
		writeJSON(w, 401, ErrInfo{Code: "bad_key", Message: "unknown node key"})
		return
	}
	c.mu.Lock()
	rt := c.runtimes[r.PathValue("variant")]
	c.mu.Unlock()
	if rt == nil {
		writeJSON(w, 404, ErrInfo{Code: "no_runtime", Message: "that llama.cpp build is not on the controller"})
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	archive := rt.Archive
	if n := c.nodeFromBearer(r); n != nil {
		if a := c.serveFor(n.ID, rt.Variant); a != "" && a == filepath.Base(a) {
			if _, err := os.Stat(filepath.Join(c.runtimeDir(), rt.Variant, a)); err == nil {
				archive = a // the build this node was told to install
			}
		}
	}
	http.ServeFile(w, r, filepath.Join(c.runtimeDir(), rt.Variant, archive))
}

// handleCheckRuntime refreshes the release list and reports the newest build and the settled one.
// A JSON body {"action":"status"} only reports; "update" lets the next load try the newest build on one
// node; "promote" lets the other nodes follow a build that has proven itself on its trial node.
func (c *Controller) handleCheckRuntime(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Action string `json:"action"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req)
	}
	switch req.Action {
	case "status":
		writeJSON(w, 200, map[string]any{"settled": c.settledStatus()})
		return
	case "update", "promote":
		if err := c.settledAction(req.Action); err != nil {
			writeJSON(w, 409, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]any{"settled": c.settledStatus()})
		return
	}
	rels, err := c.latestReleases(r.Context(), true)
	if err != nil {
		writeJSON(w, 502, map[string]string{"error": err.Error()})
		return
	}
	build, _, _, _ := newestAsset(rels, "linux-x64-cpu")
	if build == "" {
		writeJSON(w, 502, map[string]string{"error": "no llama.cpp release with programs to download was found: try again later"})
		return
	}
	writeJSON(w, 200, map[string]any{"latest": build, "settled": c.settledStatus()})
}

func (c *Controller) setFreshBuild(node string, f *freshBuild) {
	c.rtCache.mu.Lock()
	defer c.rtCache.mu.Unlock()
	if c.rtCache.fresh == nil {
		c.rtCache.fresh = map[string]freshBuild{}
	}
	if f == nil {
		delete(c.rtCache.fresh, node)
		return
	}
	c.rtCache.fresh[node] = *f
}

// takeFreshBuild returns and forgets the build the node switched to during this load.
func (c *Controller) takeFreshBuild(node string) *freshBuild {
	c.rtCache.mu.Lock()
	defer c.rtCache.mu.Unlock()
	f, ok := c.rtCache.fresh[node]
	delete(c.rtCache.fresh, node)
	if !ok {
		return nil
	}
	return &f
}

func (c *Controller) clearRuntimeBlocked(node, variant, build string) {
	c.rtCache.mu.Lock()
	delete(c.rtCache.blocked, node+"|"+variant+"|"+build)
	c.rtCache.mu.Unlock()
}

// verifyCompatSigned checks a compatible llama.cpp build (made by Outpost's own CI, llama-compat.yml) against the
// release signature: the release carries SHA256SUMS and SHA256SUMS.sig, signed with the same key as Outpost's own
// releases (release_sign.go), and the downloaded archive must be listed with its SHA-256. Upstream llama.cpp builds
// and a repository chosen with OUTPOST_COMPAT_REPO are not checked, like a custom update repository.
func verifyCompatSigned(ctx context.Context, rels []ghRelease, variant, build, name, sum string) error {
	if !strings.Contains(variant, "-compat") || releaseSigningKey == "" || compatRepo() != ghDefaultRepo {
		return nil
	}
	if name != compatBuildName(variant, build) {
		return fmt.Errorf("compatible build %s is not the file of llama.cpp %s for this kind of machine, so it was not installed: try again after the next compatible build", name, build)
	}
	fetch := func(want string) ([]byte, error) {
		for _, r := range rels {
			if r.TagName != build {
				continue
			}
			for _, a := range r.Assets {
				// The compatible release's files are merged into the upstream release: take the one from our repository.
				if a.Name != want || !strings.Contains(a.URL, "/"+ghDefaultRepo+"/releases/download/llama-compat-") {
					continue
				}
				req, err := http.NewRequestWithContext(ctx, "GET", a.URL, nil)
				if err != nil {
					return nil, err
				}
				req.Header.Set("User-Agent", "outpost/"+Version)
				resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
				if err != nil {
					return nil, err
				}
				defer resp.Body.Close()
				if resp.StatusCode != 200 {
					return nil, fmt.Errorf("%s: %s", want, httpSays(resp.StatusCode))
				}
				return io.ReadAll(io.LimitReader(resp.Body, maxSumsBytes))
			}
		}
		return nil, fmt.Errorf("the compatible build release for llama.cpp %s has no %s (its checksums are not signed); not installing %s: try again after the next compatible build", build, want, name)
	}
	sums, err := fetch("SHA256SUMS")
	if err != nil {
		return err
	}
	sig, err := fetch(sumsSigName)
	if err != nil {
		return err
	}
	if err := verifySums(sums, sig, releaseSigningKey); err != nil {
		return fmt.Errorf("compatible build %s was not installed: %v", name, err)
	}
	if want := parseSums(sums)[name]; want == "" || !strings.EqualFold(want, sum) {
		return fmt.Errorf("compatible build %s does not match the signed SHA256SUMS of its release, so it was not installed: try again", name)
	}
	return nil
}
