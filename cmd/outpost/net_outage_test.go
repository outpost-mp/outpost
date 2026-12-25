package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"outpost/internal/netguard"
)

// Tests for an outage: the internet is gone, the machines and their network are not.

// deadURL is an address where nothing listens.
func deadURL() string { return "http://127.0.0.1:1" }

func TestOutsideErrorsInPlainWords(t *testing.T) {
	const gh = `Get "https://api.github.com/repos/a/b/releases?per_page=20": `
	for in, want := range map[string]string{
		gh + "dial tcp: lookup api.github.com on 192.0.2.1:53: no such host":                                                  "GitHub could not be reached (its name could not be looked up). ",
		gh + "dial tcp: lookup api.github.com: Temporary failure in name resolution":                                          "GitHub could not be reached (its name could not be looked up). ",
		gh + "dial tcp: lookup api.github.com: i/o timeout":                                                                   "GitHub could not be reached (its name could not be looked up). ",
		gh + "dial tcp 192.0.2.9:443: connect: connection refused":                                                            "GitHub could not be reached (the connection was turned down). ",
		gh + "dial tcp 192.0.2.9:443: connect: network is unreachable":                                                        "GitHub could not be reached (there is no route to it). ",
		gh + "dial tcp 192.0.2.9:443: i/o timeout":                                                                            "GitHub could not be reached (there was no answer). ",
		gh + "context deadline exceeded (Client.Timeout exceeded while awaiting headers)":                                     "GitHub could not be reached (there was no answer). ",
		gh + "net/http: TLS handshake timeout":                                                                                "GitHub could not be reached (there was no answer). ",
		gh + "dial tcp 192.0.2.9:443: connectex: No connection could be made because the target machine actively refused it.": "GitHub could not be reached (the connection was turned down). ",
		gh + "dial tcp: lookup api.github.com: getaddrinfow: This is usually a temporary error during hostname resolution and means that the local server did not receive a response from an authoritative server.": "GitHub could not be reached (its name could not be looked up). ",
		"Hugging Face: " + `Get "https://huggingface.co/api": dial tcp: lookup huggingface.co: no such host`:                                                                                                        "Hugging Face could not be reached (its name could not be looked up). ",
	} {
		got := explainErr(errors.New(in))
		if got != want+outsideAdvice {
			t.Errorf("%s\n got %s", in, got)
		}
		if again := explainErr(errors.New(got)); again != got {
			t.Errorf("explained twice: %s", again)
		}
		for _, w := range explainReserved { // code elsewhere looks for these words
			if strings.Contains(strings.ToLower(got), w) {
				t.Errorf("%q holds the reserved word %q", got, w)
			}
		}
	}
	// A server of the person's own keeps the advice about its address, and an answer is not an outage.
	own := `Get "https://nas.example.local/x": dial tcp: lookup nas.example.local: no such host`
	if got := explainErr(errors.New(own)); !strings.HasPrefix(got, own) || strings.Contains(got, outsideAdvice) {
		t.Errorf("own server: %s", got)
	}
	if got := plainOutside("GitHub answered 503"); got != "GitHub answered 503" {
		t.Error(got)
	}
}

// Each model load asks for the list of llama.cpp releases: without the internet only the first one may wait for it.
func TestReleaseListOutageIsRemembered(t *testing.T) {
	var asked atomic.Int32
	var up atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, llamaDefaultRepo) {
			fmt.Fprint(w, `[]`)
			return
		}
		asked.Add(1)
		if !up.Load() {
			<-r.Context().Done()
			return
		}
		fmt.Fprint(w, `[{"tag_name":"b9"}]`)
	}))
	defer srv.Close()
	t.Setenv("OUTPOST_GITHUB_API", srv.URL)
	c := &Controller{rtCache: &runtimeCache{}}
	short, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, err := c.latestReleases(short, false); err == nil || asked.Load() != 1 {
		t.Fatalf("%v, asked %d", err, asked.Load())
	}
	if !c.rtCache.failed.IsZero() {
		t.Fatal("a caller that ran out of its own time says nothing about GitHub")
	}

	t.Setenv("OUTPOST_GITHUB_API", deadURL())
	_, first := c.latestReleases(context.Background(), false)
	if !netguard.Unreachable(first) {
		t.Fatal(first)
	}
	t.Setenv("OUTPOST_GITHUB_API", srv.URL)
	up.Store(true)
	if _, err := c.latestReleases(context.Background(), false); err != first || asked.Load() != 1 {
		t.Errorf("asked again at once: %v, asked %d", err, asked.Load())
	}
	if rels, err := c.latestReleases(context.Background(), true); err != nil || len(rels) != 1 {
		t.Errorf("a person asking is not told the old news: %v %v", rels, err)
	}
	if rels, err := c.latestReleases(context.Background(), false); err != nil || len(rels) != 1 || asked.Load() != 2 {
		t.Errorf("after it worked: %v %v, asked %d", rels, err, asked.Load())
	}
	c.rtCache.releases, c.rtCache.failErr, c.rtCache.failed = nil, first, time.Now().Add(-relRetryWait)
	if _, err := c.latestReleases(context.Background(), false); err != nil {
		t.Errorf("not asked again after %v: %v", relRetryWait, err)
	}
}

// Without the internet a node keeps the llama.cpp it runs: the controller may hold none, or none for its GPU.
func TestNodeKeepsItsBuildInAnOutage(t *testing.T) {
	c, g := loadFixture(t)
	c.nodes["a"].Hello.Models = []ModelInfo{{Name: "m"}}
	c.runtimes = map[string]*RuntimeRec{}
	c.rtCache.releases = nil
	t.Setenv("OUTPOST_GITHUB_API", deadURL())
	if err := runLoad(t, c, ModelLoad{Name: "m"}); err != nil {
		t.Fatal(err)
	}
	wantTold(t, "load in an outage", g, "model.load m")
	if len(c.rtCache.blocked) != 0 || len(c.rtCache.cudaBad) != 0 {
		t.Errorf("the outage was held against a build: %v %v", c.rtCache.blocked, c.rtCache.cudaBad)
	}

	// A node without llama.cpp is told what is wrong.
	g.hello(func(h *Hello) { h.Runtime = nil })
	if err := runLoad(t, c, ModelLoad{Name: "m"}); err == nil || !netguard.Unreachable(err) {
		t.Errorf("a node with no llama.cpp: %v", err)
	}
}

// The nodes of a pool must run one build, so another one from the controller's disk does not do.
func TestPoolInAnOutage(t *testing.T) {
	c := gapPool(t)
	t.Setenv("OUTPOST_GITHUB_API", deadURL())
	c.runtimes = map[string]*RuntimeRec{}
	if b, err := c.poolBuild(context.Background(), []string{"a", "b"}); err != nil || b != "b200" {
		t.Errorf("both run b200: %q %v", b, err)
	}
	c.nodes["b"].Hello.Runtime.Build = "b100"
	if b, err := c.poolBuild(context.Background(), []string{"a", "b"}); err == nil {
		t.Errorf("different builds and none on the controller: %q", b)
	}
}

// A Windows PC on Vulkan whose time for the CUDA build has come, and one that runs CUDA: an outage is not held against
// CUDA, which would keep the PC off it for a day.
func TestCUDAIsNotBarredByAnOutage(t *testing.T) {
	const vk, cu = "win-x64-vulkan", "win-x64-cuda"
	for _, tc := range []struct{ on, build string }{{vk, ""}, {vk, "b200"}, {cu, ""}, {cu, "b300"}} {
		c, g := loadFixture(t)
		h := winNvidia("560.94", GPUTrial{Variant: vk, GPUTPS: 40})
		h.Runtime = &RuntimeInfo{Build: "b200", Variant: tc.on}
		c.nodes["a"].Hello = h
		c.rtCache.releases = nil
		t.Setenv("OUTPOST_GITHUB_API", deadURL())
		err := c.installRuntimeOn(context.Background(), "a", tc.build)
		if wantErr := tc.build == "b300"; (err != nil) != wantErr {
			t.Errorf("%+v: %v", tc, err)
		}
		if c.cudaBlocked("a") {
			t.Errorf("%+v: CUDA was barred", tc)
		}
		wantTold(t, fmt.Sprint(tc), g)
	}
}

// The release list is known, but the download fails: the controller's own older or failed build is no stand-in for a node
// that has one.
func TestNodeIsNotMovedToWhatTheControllerHappensToHold(t *testing.T) {
	c, g, v := rollbackFixture(t) // on b200; the controller holds b300 too
	c.runtimes[v] = c.keptRec(v, "b300", llamaDefaultRepo)
	c.settings.LlamaBuild = "b400"
	c.rtCache.releases, c.rtCache.checked, c.rtCache.repo = []ghRelease{assetRelease("b400", "llama-b400-bin-ubuntu-x64.tar.gz", deadURL()+"/b400")}, time.Now(), llamaDefaultRepo
	if err := c.installRuntimeOn(context.Background(), "a", ""); err != nil {
		t.Fatal(err)
	}
	wantTold(t, "b400 cannot be downloaded", g)
	if b := c.poolBuildHere(context.Background(), []string{"a", "b"}, "b400"); b != "b200" {
		t.Errorf("the pool, all on b200, was given %s", b)
	}
	if b := c.poolBuildHere(context.Background(), []string{"a", "b"}, "b300"); b != "b300" {
		t.Errorf("b300 is on the controller, the pool was given %s", b)
	}
	if err := c.installRuntimeOn(context.Background(), "a", "b400"); err == nil && len(g.told()) > 0 {
		t.Errorf("an explicit b400 became another build: %v", g.told())
	}
	// A node with nothing takes what there is.
	g.hello(func(h *Hello) { h.Runtime = nil })
	if err := c.installRuntimeOn(context.Background(), "a", ""); err != nil {
		t.Fatal(err)
	}
	wantTold(t, "a new node", g, "runtime.install b300")
}

func assetRelease(tag, name, u string) ghRelease {
	var r ghRelease
	b, _ := json.Marshal(map[string]any{"tag_name": tag, "assets": []map[string]any{{"name": name, "size": 1, "browser_download_url": u}}})
	json.Unmarshal(b, &r)
	return r
}

func TestCatalogHeadersStopAtAnOutage(t *testing.T) {
	c := chatController(t)
	old := hfBase()
	setHFBase(deadURL())
	defer setHFBase(old)
	if got := c.fetchCatalogShapes(); got != 1 {
		t.Errorf("%d catalog models were tried on a server that cannot be reached", got)
	}
}

func TestUpdateCheckComesBackSoon(t *testing.T) {
	day := 24 * time.Hour
	if ghCheckDue(time.Hour, day, false) || !ghCheckDue(day, day, false) {
		t.Error("the interval of Settings")
	}
	if !ghCheckDue(ghUnreachedWait, day, true) || ghCheckDue(ghUnreachedWait-time.Second, day, true) {
		t.Error("after an outage")
	}
	lost := fmt.Errorf("x: %w", &fetchFailed{"a: b", context.DeadlineExceeded})
	if !netguard.Unreachable(lost) || netguard.Unreachable(&fetchFailed{"bad checksum", nil}) {
		t.Error("only a lost connection makes the next check come soon")
	}
}

func TestDownloadGivesUpSoonWhenNothingAnswers(t *testing.T) {
	start := time.Now()
	_, err := downloadResumable(context.Background(), &http.Client{}, deadURL()+"/f", "", filepath.Join(t.TempDir(), "f"), 10, func(int64) {})
	if !netguard.Unreachable(err) {
		t.Fatal(err)
	}
	if d := time.Since(start); d > 12*time.Second {
		t.Errorf("gave up after %v", d)
	}
}

// waitModel waits until model name has status.
func waitModel(t *testing.T, c *Controller, name, status string) (rec ModelRec) {
	t.Helper()
	waitFor(t, func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		m := c.models[name]
		rec = ModelRec{Status: m.Status, Error: m.Error, WaitNet: m.WaitNet, netTries: m.netTries, netNext: m.netNext}
		return m.Status == status
	})
	return rec
}

func TestModelsGoOnAfterAnOutage(t *testing.T) {
	hf := fakeHF(t, []byte(strings.Repeat("gguf-bytes ", 500)), false)
	useHF(t, hf)
	setHFBase(deadURL())
	c := chatController(t)
	names := []string{"direct", "controller"}
	for _, st := range names {
		m := &ModelRec{Name: st, Repo: "acme/coder-GGUF", HFFiles: []string{"coder-Q4_K_M.gguf"}, Storage: st}
		c.mu.Lock()
		c.models[st] = m // under the lock: the work on the one before is already running
		c.startModelWorkLocked(m)
		c.mu.Unlock()
	}
	for _, name := range names {
		m := waitModel(t, c, name, "failed")
		if !m.WaitNet || !strings.HasSuffix(m.Error, waitNetNote) || strings.Contains(m.Error, "Try again when") {
			t.Errorf("%s: %+v", name, m)
		}
	}
	waitFor(t, func() bool { return notified(c, "model_failed") == 1 })

	// A retry of our own that fails again waits longer and is not reported again.
	c.mu.Lock()
	c.models["controller"].netTries = 2
	c.startModelWorkLocked(c.models["controller"])
	c.mu.Unlock()
	if m := waitModel(t, c, "controller", "failed"); time.Until(m.netNext) < time.Minute {
		t.Errorf("next start %v", m.netNext)
	}
	c.mu.Lock()
	c.models["controller"].netNext = time.Now()
	c.mu.Unlock()

	c.retryWaitingModels(time.Now()) // still out: nothing starts
	if m := waitModel(t, c, "direct", "failed"); m.netTries != 0 || !m.WaitNet {
		t.Errorf("started while its server was away: %+v", m)
	}
	setHFBase(hf.URL)
	c.safeMode = true
	c.retryWaitingModels(time.Now())
	if m := waitModel(t, c, "direct", "failed"); m.netTries != 0 {
		t.Error("started in safe mode")
	}
	c.safeMode = false
	c.retryWaitingModels(time.Now())
	for _, name := range names {
		if m := waitModel(t, c, name, "ready"); m.WaitNet || m.Error != "" || m.netTries != 0 {
			t.Errorf("%s after the outage: %+v", name, m)
		}
	}
	if n := notified(c, "model_failed"); n != 1 {
		t.Errorf("%d notifications of one outage", n)
	}

	// An answer, even a bad one, is not an outage: a person has to look.
	c.mu.Lock()
	m := &ModelRec{Name: "wrong", Repo: "acme/coder-GGUF", HFFiles: []string{"missing.gguf"}, Storage: "direct"}
	c.models[m.Name] = m
	c.startModelWorkLocked(m)
	c.mu.Unlock()
	if m := waitModel(t, c, "wrong", "failed"); m.WaitNet {
		t.Errorf("a missing file is waited for: %+v", m)
	}
}

// A name that does not exist is a typing mistake while the model server's name is found, and an outage otherwise.
func TestMistypedAddressIsNotAnOutage(t *testing.T) {
	c := chatController(t)
	gone := fmt.Errorf("x: %w", &net.DNSError{Err: "no such host", Name: "nas.invalid", IsNotFound: true})
	c.settings.ModelSource = "https://localhost"
	if c.worthWaiting(gone, true) || !c.worthWaiting(gone, false) || !c.worthWaiting(context.DeadlineExceeded, true) || c.worthWaiting(errors.New("404"), false) {
		t.Error("with a model server that is found")
	}
	c.settings.ModelSource = "https://models.invalid"
	if !c.worthWaiting(gone, true) {
		t.Error("with no name found at all")
	}
}

func TestWaitGrowsWithEachTry(t *testing.T) {
	for tries, want := range map[int]time.Duration{0: 0, 1: time.Minute, 3: 4 * time.Minute, 40: netRetryMax} {
		m := &ModelRec{netTries: tries}
		m.waitNet()
		if d := time.Until(m.netNext).Round(time.Second); d != want {
			t.Errorf("after %d tries: %v, want %v", tries, d, want)
		}
	}
}

func TestLookUpCutByARestartGoesOn(t *testing.T) {
	c := chatController(t)
	m := &ModelRec{Name: "m", Repo: "acme/coder-GGUF", HFFiles: []string{"m.gguf"}, Storage: "direct", Status: "resolving"}
	c.models["m"] = m
	c.mu.Lock()
	c.saveModelLocked(m)
	c.models = map[string]*ModelRec{}
	c.mu.Unlock()
	c.loadModels()
	if m := c.models["m"]; m == nil || m.Status != "failed" || !m.WaitNet {
		t.Errorf("%+v", m)
	}
}

func TestNotificationsAreSentLate(t *testing.T) {
	ntfy, hits := receiver(t)
	hook, hookHits := receiver(t)
	c := &Controller{dataDir: t.TempDir()}
	c.settings.Notify = NotifySettings{NtfyURL: deadURL() + "/topic", WebhookURL: hook.URL}
	for _, s := range []string{"one", "two"} {
		c.deliverNotification("done", s, "Finished.", "")
	}
	late := func() int { c.nt.mu.Lock(); defer c.nt.mu.Unlock(); return len(c.nt.late) }
	waitFor(t, func() bool { return late() == 2 })
	if len(hookHits(2)) != 2 {
		t.Fatal("the webhook could be reached all along")
	}
	c.sendLateNotes(time.Now())
	if late() != 2 {
		t.Fatal("still out: they must be kept")
	}
	c.settings.Notify.NtfyURL = ntfy.URL + "/topic"
	c.sendLateNotes(time.Now())
	got := hits(2)
	if len(got) != 2 || got[0].body["title"] != "one" || got[1].body["title"] != "two" || !strings.Contains(fmt.Sprint(got[0].body["message"]), "Finished. (Sent late: ") {
		t.Errorf("%+v", got)
	}
	if late() != 0 || len(hookHits(2)) != 2 {
		t.Error("sent twice, or kept after it was sent")
	}
	c.nt.keepLate(chanNtfy, Notification{Title: "old", Time: time.Now().Add(-lateNoteAge - time.Minute)})
	c.sendLateNotes(time.Now())
	if late() != 0 || len(hits(2)) != 2 {
		t.Error("news older than a day was sent or kept")
	}
	for range lateNotesMax + 5 {
		c.nt.keepLate(chanNtfy, Notification{})
	}
	if late() != lateNotesMax {
		t.Errorf("%d kept", late())
	}
}

// A place that was reached and is only slow may have the message: sending it again each minute would flood it.
func TestSlowReceiverGetsANotificationOnce(t *testing.T) {
	var posts atomic.Int32
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		posts.Add(1)
		time.Sleep(300 * time.Millisecond)
	}))
	defer slow.Close()
	c := &Controller{dataDir: t.TempDir()}
	c.nt.client = &http.Client{Timeout: 100 * time.Millisecond}
	c.settings.Notify = NotifySettings{WebhookURL: slow.URL}
	c.deliverNotification("done", "one", "Finished.", "")
	c.sendLateNotes(time.Now())
	if posts.Load() != 1 {
		t.Errorf("sent %d times", posts.Load())
	}
	c.nt.keepLate(chanWebhook, Notification{actLabel: "Approve", actURL: "https://x/secret"})
	if l := c.nt.late[0].n; l.actURL != "" || l.actLabel != "" {
		t.Error("the approve link was kept")
	}
}

func TestSearchInAnOutage(t *testing.T) {
	useSearchStubs(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, ddgPage) }))
	up := ddgURL
	dead := deadURL()
	ddgURL, mojeekURL = dead+"/ddg", dead+"/mojeek"
	c := &Controller{dataDir: t.TempDir()}
	if _, _, err := c.webSearch(context.Background(), "q"); !errors.Is(err, errNoSearchNet) {
		t.Fatal(err)
	}
	ended, cancel := context.WithCancel(context.Background())
	cancel() // a search that asked an engine again would end with this
	if _, _, err := c.webSearch(ended, "q2"); !errors.Is(err, errNoSearchNet) {
		t.Errorf("the next search asked the engines again: %v", err)
	}
	searchState.Lock()
	searchState.noNetUntil = time.Now()
	searchState.Unlock()
	// The person's own SearXNG being off says nothing about the internet.
	c.settings.SearxngURL = dead
	ddgURL, mojeekURL = up, up
	if res, _, err := c.webSearch(context.Background(), "q"); err != nil || len(res) == 0 {
		t.Errorf("SearXNG off: %v", err)
	}
	c.settings.SearxngURL, ddgURL = "", dead+"/ddg"
	// One engine that answers badly is a different message.
	mojeekURL = strings.TrimSuffix(up, "/ddg") + "/mojeek"
	if _, _, err := c.webSearch(context.Background(), "q"); err == nil || errors.Is(err, errNoSearchNet) {
		t.Errorf("Mojeek answered: %v", err)
	}
}

func TestToolArchivesOnTheControllerServeAnOutage(t *testing.T) {
	c := &Controller{dataDir: t.TempDir()}
	t.Setenv("OUTPOST_GO_DL", deadURL())
	t.Setenv("OUTPOST_TOOLS_DL", deadURL())
	if _, err := c.ensureGo(t.Context(), "linux", "amd64"); !netguard.Unreachable(err) {
		t.Fatalf("nothing on the controller: %v", err)
	}
	dir := c.toolchainDir("go")
	os.MkdirAll(dir, 0o755)
	archive := filepath.Join(dir, "go1.27.5.linux-amd64.tar.gz")
	os.WriteFile(archive, []byte("go"), 0o644)
	want := GoRec{OS: "linux", Arch: "amd64", Version: "1.27.5", Archive: filepath.Base(archive), SHA256: uvFileSum(archive), Bytes: 2}
	b, _ := json.Marshal(want)
	os.WriteFile(c.heldGoPath("linux", "amd64"), b, 0o644)
	if rec, err := c.ensureGo(t.Context(), "linux", "amd64"); err != nil || *rec != want {
		t.Errorf("held Go: %+v %v", rec, err)
	}
	if _, err := c.ensureGo(t.Context(), "linux", "arm64"); err == nil {
		t.Error("an archive for another machine was offered")
	}
	os.WriteFile(archive, []byte("bad"), 0o644)
	if _, err := c.ensureGo(t.Context(), "linux", "amd64"); err == nil {
		t.Error("a damaged archive was offered")
	}

	dir = c.toolchainDir("chromium")
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "chrome-linux64-131.0.1.2.zip"), []byte("zip"), 0o644)
	if c.heldTool("chromium", "linux", "amd64") != nil {
		t.Error("a download without its checksum is not finished")
	}
	os.WriteFile(filepath.Join(dir, "chrome-linux64-131.0.1.2.zip.sha256"), []byte("abc 3"), 0o644)
	if rec, err := c.ensureToolArchive(t.Context(), "chromium", "linux", "amd64"); err != nil || rec.Version != "131.0.1.2" || rec.SHA256 != "abc" {
		t.Errorf("held Chromium: %+v %v", rec, err)
	}
	if c.heldTool("chromium", "windows", "amd64") != nil {
		t.Error("the Linux archive was offered to Windows")
	}
}

func TestRestingNodesAreNotCalledMissing(t *testing.T) {
	c := newShotController("")
	c.dataDir = t.TempDir()
	c.nodes["n"] = &NodeRec{ID: "n", Hello: &Hello{RAMBytes: 32 << 30, Runtime: &RuntimeInfo{Build: "b1"}}}
	c.liveLocked("n").hb, c.liveLocked("n").conn = &Heartbeat{RAMTotalBytes: 32 << 30}, &nodeConn{}
	c.liveLocked("n").cooldown = time.Now().Add(time.Minute)
	if _, err := c.auxNode(&ModelRec{Name: "e"}, ""); err == nil || !strings.Contains(err.Error(), "resting") {
		t.Errorf("%v", err)
	}
}

// The connection is lost while an answer is arriving: that is an outage too, not a repository that cannot be used.
func TestLookUpCutHalfwayIsNotTheRepositorysFault(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "5000")
		fmt.Fprint(w, `[{"type":"file",`)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer srv.Close()
	c := chatController(t)
	for name, ask := range map[string]func(ctx context.Context) error{
		"file list": func(ctx context.Context) error { _, err := hfTree(ctx, srv.URL, "acme/m", ""); return err },
		"config": func(ctx context.Context) error {
			_, _, err := c.hfFolderConfig(ctx, srv.URL, "acme/m")
			return err
		},
	} {
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond) // stands in for the request's own 30 s
		if err := ask(ctx); !netguard.Unreachable(err) {
			t.Errorf("%s: %v", name, err)
		}
		cancel()
	}
}

// The title of a deleted task does not go out when the connection is back, whenever it was deleted.
func TestLateNoteOfADeletedTaskIsNotSent(t *testing.T) {
	ntfy, hits := receiver(t)
	c := &Controller{dataDir: t.TempDir(), tasks: map[string]*Task{"gone": {ID: "gone"}, "racing": {ID: "racing"}, "kept": {ID: "kept"}}}
	c.settings.Notify = NotifySettings{NtfyURL: deadURL() + "/topic"}
	for _, id := range []string{"gone", "racing", "kept"} {
		c.deliverNotification("done", id, "Finished.", id)
	}
	late := func() int { c.nt.mu.Lock(); defer c.nt.mu.Unlock(); return len(c.nt.late) }
	waitFor(t, func() bool { return late() == 3 })
	c.mu.Lock()
	delete(c.tasks, "gone")
	delete(c.tasks, "racing") // its forgetNotices found nothing: the list was being sent
	c.mu.Unlock()
	c.forgetNotices("gone")
	if late() != 2 {
		t.Errorf("%d wait", late())
	}
	c.settings.Notify.NtfyURL = ntfy.URL + "/topic"
	c.sendLateNotes(time.Now())
	if got := hits(1); len(got) != 1 || got[0].body["title"] != "kept" {
		t.Errorf("%+v", got)
	}
}
