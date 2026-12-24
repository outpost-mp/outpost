package main

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestTrustedProxyClientIP(t *testing.T) {
	defer setTrustedProxies("")
	req := func(peer, xff string) string {
		r := httptest.NewRequest("POST", "/api/login", nil)
		r.RemoteAddr = peer + ":4444"
		if xff != "" {
			r.Header.Set("X-Forwarded-For", xff)
		}
		return clientIP(r)
	}
	setTrustedProxies("")
	if got := req("192.0.2.5", "203.0.113.9"); got != "192.0.2.5" {
		t.Fatalf("header must be ignored with no proxies listed: %s", got)
	}
	if got := setTrustedProxies("192.0.2.5, 198.51.100.0/24 nonsense"); got != "192.0.2.5/32\n198.51.100.0/24" {
		t.Fatalf("cleaned list %q", got)
	}
	if got := req("192.0.2.5", "203.0.113.9"); got != "203.0.113.9" {
		t.Fatalf("trusted proxy: %s", got)
	}
	// The client cannot choose its address: entries to the left of the proxy's own are not believed.
	if got := req("192.0.2.5", "10.9.9.9, 203.0.113.9, 198.51.100.7"); got != "203.0.113.9" {
		t.Fatalf("right-most untrusted entry: %s", got)
	}
	if got := req("192.0.2.77", "203.0.113.9"); got != "192.0.2.77" {
		t.Fatalf("untrusted peer must not set the header: %s", got)
	}
	if got := req("192.0.2.5", "garbage"); got != "192.0.2.5" {
		t.Fatalf("unreadable header: %s", got)
	}
}

func TestSweepAuthDropsExpired(t *testing.T) {
	c := chatController(t)
	now := time.Now()
	c.sessions = map[sessKey]time.Time{sessionKey("old"): now.Add(-time.Hour), sessionKey("new"): now.Add(time.Hour)}
	c.sessMeta = map[sessKey]sessionMeta{sessionKey("old"): {}, sessionKey("new"): {}}
	c.loginFails = map[string][]time.Time{"1.1.1.1": {now.Add(-time.Hour)}, "2.2.2.2": {now.Add(-time.Minute)}}
	c.mu.Lock()
	c.sweepAuthLocked(now)
	c.mu.Unlock()
	if _, ok := c.sessions[sessionKey("old")]; ok || len(c.sessions) != 1 || len(c.sessMeta) != 1 {
		t.Fatalf("sessions %v %v", c.sessions, c.sessMeta)
	}
	if _, ok := c.loginFails["1.1.1.1"]; ok || len(c.loginFails["2.2.2.2"]) != 1 {
		t.Fatalf("fails %v", c.loginFails)
	}
}

func TestVerifyDownload(t *testing.T) {
	p := filepath.Join(t.TempDir(), "a.zip")
	os.WriteFile(p, []byte("x"), 0o600)
	if err := verifyDownload(p, "a.zip", "abc", ""); err != nil {
		t.Fatal("no published digest must pass")
	}
	if err := verifyDownload(p, "a.zip", "ABC", "abc"); err != nil {
		t.Fatal("matching digest must pass")
	}
	if err := verifyDownload(p, "a.zip", "abc", "def"); err == nil {
		t.Fatal("mismatch must fail")
	}
	if _, err := os.Stat(p); err == nil {
		t.Fatal("a mismatching download must be removed")
	}
	rels := []ghRelease{{TagName: "b1"}}
	rels[0].Assets = append(rels[0].Assets, struct {
		Name   string `json:"name"`
		Size   int64  `json:"size"`
		URL    string `json:"browser_download_url"`
		Digest string `json:"digest"`
	}{Name: "x.zip", Digest: "sha256:ABCD"})
	if assetDigest(rels, "x.zip") != "abcd" || assetDigest(rels, "y.zip") != "" {
		t.Fatal("assetDigest")
	}
}

// Direct tests for helpers in node_sd.go, node_rpc.go and controller_toolchain.go (hardening item R10).
func TestSDHelpers(t *testing.T) {
	if peakCompute("compute buffer size: 1.5 GB\ncompute buffer size: 512.00 MB") != int64(1.5*1024*(1<<20)) {
		t.Fatal("peakCompute should take the largest buffer")
	}
	if peakCompute("nothing here") != 0 {
		t.Fatal("peakCompute without buffers")
	}
	a := genKey(GenSpec{Dir: "m", Offload: true})
	if a == genKey(GenSpec{Dir: "m"}) || a != genKey(GenSpec{Dir: "m", Offload: true, Prompt: "other prompt"}) {
		t.Fatal("genKey must depend on the model and offload, not the prompt")
	}
	body := sdRequestBody(GenSpec{Prompt: "p", Width: 64, Height: 64, Steps: 4, CFG: 1, Sampler: "euler"})
	if body["output_format"] != "png" || body["prompt"] != "p" {
		t.Fatalf("image body %v", body)
	}
	if v := sdRequestBody(GenSpec{Kind: genVideo, Frames: 8, FPS: 8}); v["output_format"] != "webm" || v["video_frames"] != 8 {
		t.Fatalf("video body %v", v)
	}
}

func TestToolHelpers(t *testing.T) {
	tools := []ToolInfo{{Name: "go", Version: "1.24"}, {Name: "git"}}
	if !hasTool(tools, "git") || hasTool(tools, "node") {
		t.Fatal("hasTool")
	}
	if toolLabel(tools[0]) != "go 1.24" || toolLabel(tools[1]) != "git" {
		t.Fatal("toolLabel")
	}
	if !goAtLeast("go1.25.3", 24) || goAtLeast("go1.20", 24) || goAtLeast("weird", 1) {
		t.Fatal("goAtLeast")
	}
	rels := []goRelease{{Version: "go1.99rc1", Stable: false}, {Version: "go1.30.1", Stable: true}}
	rels[1].Files = append(rels[1].Files, struct {
		Filename string `json:"filename"`
		OS       string `json:"os"`
		Arch     string `json:"arch"`
		SHA256   string `json:"sha256"`
		Size     int64  `json:"size"`
		Kind     string `json:"kind"`
	}{Filename: "go1.30.1.linux-amd64.tar.gz", OS: "linux", Arch: "amd64", SHA256: "ab", Size: 5, Kind: "archive"})
	if g, err := pickGo(rels, "linux", "amd64"); err != nil || g.Version != "1.30.1" || g.SHA256 != "ab" {
		t.Fatalf("pickGo %v %v", g, err)
	}
	if _, err := pickGo(rels, "plan9", "amd64"); err == nil {
		t.Fatal("pickGo must fail for a platform with no archive")
	}
}

// HAProxy adds a header line of its own under the one the client sent.
func TestTrustedProxyThatAddsALine(t *testing.T) {
	defer setTrustedProxies("")
	setTrustedProxies("192.0.2.5")
	r := httptest.NewRequest("POST", "/api/login", nil)
	r.RemoteAddr = "192.0.2.5:4444"
	r.Header.Add("X-Forwarded-For", "10.9.9.9") // what the client claims
	r.Header.Add("X-Forwarded-For", "203.0.113.9")
	if got := clientIP(r); got != "203.0.113.9" {
		t.Fatalf("the client chose its own address: %s", got)
	}
}
