package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestYouTubeID(t *testing.T) {
	for in, want := range map[string]string{
		"https://www.youtube.com/watch?v=dQw4w9WgXcQ&t=5": "dQw4w9WgXcQ",
		"https://youtu.be/dQw4w9WgXcQ?si=x":               "dQw4w9WgXcQ",
		"https://m.youtube.com/shorts/abcDEF12345":        "abcDEF12345",
		"https://www.youtube.com/embed/abcDEF12345":       "abcDEF12345",
		"https://www.youtube.com/feed/subscriptions":      "",
		"https://example.com/watch?v=dQw4w9WgXcQ":         "",
		"https://www.youtube.com/watch?v=../etc":          "",
	} {
		u, _ := url.Parse(in)
		if got := youtubeID(u); got != want {
			t.Errorf("%s: got %q want %q", in, got, want)
		}
	}
}

func TestYouTubeTranscript(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/watch":
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte(`<html><title>A Talk &amp; More - YouTube</title><script>var x={"captionTracks":[` +
				`{"baseUrl":"` + srv.URL + `/api/timedtext?v=1&lang=de","languageCode":"de"},` +
				`{"baseUrl":"` + srv.URL + `/api/timedtext?v=1&lang=en","languageCode":"en","kind":"asr"}],"x":1}</script></html>`))
		case "/api/timedtext":
			if r.URL.Query().Get("lang") != "en" || r.URL.Query().Get("fmt") != "json3" {
				http.Error(w, "wrong track", 400)
				return
			}
			w.Write([]byte(`{"events":[{"tStartMs":0,"segs":[{"utf8":"Hello"},{"utf8":" there"}]},{"tStartMs":4000,"segs":[{"utf8":"second line\n"}]},{"tStartMs":65000,"segs":[{"utf8":"later"}]}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	oldBase, oldOK := ytWatchBase, ytHostOK
	ytWatchBase, ytHostOK = srv.URL, func(string) bool { return true }
	defer func() { ytWatchBase, ytHostOK = oldBase, oldOK }()
	u, _ := url.Parse("https://youtu.be/dQw4w9WgXcQ")
	name, data, ok, err := fetchYouTubeDoc(context.Background(), u, true)
	if !ok || err != nil {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	s := string(data)
	if name != "A Talk & More (transcript).txt" || !strings.Contains(s, "[0:00] Hello there second line") || !strings.Contains(s, "[1:05] later") || !strings.Contains(s, "automatic captions") {
		t.Fatalf("%s\n%s", name, s)
	}
	// A page with no captions says so; a caption address off YouTube is not followed.
	ytHostOK = func(string) bool { return false }
	if _, _, _, err := fetchYouTubeDoc(context.Background(), u, true); err == nil || !strings.Contains(err.Error(), "does not follow") {
		t.Fatalf("off-host captions: %v", err)
	}
	if ytPickTrack(nil) != nil || len(ytTracksFromPage("<html>nothing</html>")) != 0 {
		t.Fatal("no tracks")
	}
	if _, _, ok, _ := fetchYouTubeDoc(context.Background(), &url.URL{Scheme: "https", Host: "example.com", Path: "/"}, true); ok {
		t.Fatal("a normal link is not a YouTube one")
	}
}
