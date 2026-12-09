package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestCheckHeartbeatURL(t *testing.T) {
	for in, ok := range map[string]bool{"": true, "  ": true, "https://hc-ping.example.local/abc": true, "http://192.0.2.5/x": true,
		"ftp://x/y": false, "https://": false, "not a url": false, "https://user:pw@example.local/": false} {
		_, err := checkHeartbeatURL(in)
		if (err == nil) != ok {
			t.Errorf("%q: err=%v, want ok=%v", in, err, ok)
		}
	}
}

func TestHeartbeatOnceRecordsResult(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.Path == "/bad" {
			http.Error(w, "no", 500)
		}
	}))
	defer srv.Close()
	c := &Controller{settings: defaultSettings(), nt: notifier{}}
	c.settings.Notify.HeartbeatURL = srv.URL + "/ok"
	c.heartbeatOnce(srv.URL + "/ok")
	if v := c.heartbeatView(); v["ok"] != true || hits.Load() != 1 {
		t.Fatalf("view %v hits %d", v, hits.Load())
	}
	c.settings.Notify.HeartbeatURL = srv.URL + "/bad"
	c.heartbeatOnce(srv.URL + "/bad")
	if v := c.heartbeatView(); v["ok"] != false || !strings.Contains(v["error"].(string), "500") {
		t.Fatalf("failure not recorded: %v", v)
	}
	c.settings.Notify.HeartbeatURL = srv.URL + "/other" // a different address: the old result is not shown for it
	if v := c.heartbeatView(); len(v) != 0 {
		t.Fatalf("stale result shown: %v", v)
	}
}

func TestWebCacheIsBounded(t *testing.T) {
	webCacheMu.Lock()
	webCache = map[string]webEntry{}
	for i := 0; i < webCacheMax+50; i++ {
		storeWebCacheLocked(string(rune('a'+i%26))+strings.Repeat("k", i), webEntry{at: time.Now().Add(time.Duration(i) * time.Millisecond)})
	}
	n := len(webCache)
	storeWebCacheLocked("old", webEntry{at: time.Now().Add(-2 * webCacheTTL)})
	storeWebCacheLocked("new", webEntry{at: time.Now()})
	_, oldThere := webCache["old"]
	webCache = map[string]webEntry{}
	webCacheMu.Unlock()
	if n > webCacheMax || oldThere {
		t.Fatalf("cache size %d (max %d), expired entry kept=%v", n, webCacheMax, oldThere)
	}
}

func TestClipAudit(t *testing.T) {
	if clipAudit("short", 10) != "short" {
		t.Fatal("short text changed")
	}
	got := clipAudit(strings.Repeat("é", 100), 63) // 63 is the middle of a 2-byte character
	if len(got) > 63+len("…") || !strings.HasSuffix(got, "…") {
		t.Fatalf("clip: %d bytes %q", len(got), got)
	}
}
