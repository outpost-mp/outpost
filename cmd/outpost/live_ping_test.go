package main

import (
	"bufio"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// The chat page reopens a stream that has been silent for 45 seconds while an answer is being made (a
// proxy can drop a stream without an error). A stream that is only quiet, because a model is loading or
// a program is running, must not look silent: the server's keep-alive has to be something the page's
// script receives (an SSE comment is not), and the page has to count it.
func TestLiveStreamKeepAliveReachesThePage(t *testing.T) {
	every := livePingEvery
	livePingEvery = 30 * time.Millisecond
	t.Cleanup(func() { livePingEvery = every })
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		serveLive(w, r, w.(http.Flusher), "chat_ping_test", nil)
	}))
	defer srv.Close()
	resp, err := http.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	got := make(chan bool, 1)
	go func() {
		sc := bufio.NewScanner(resp.Body)
		named := false
		for sc.Scan() {
			line := sc.Text()
			if line == "event: ping" {
				named = true
			} else if named && strings.HasPrefix(line, "data:") {
				got <- true
				return
			} else if line != "" {
				named = false
			}
		}
		got <- false
	}()
	select {
	case ok := <-got:
		if !ok {
			t.Fatal("the stream ended without a keep-alive event")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no keep-alive event (a named event with data) within 5 seconds")
	}
	js, err := webFS.ReadFile("web/chat.js")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(js), "addEventListener('ping'") {
		t.Fatal("web/chat.js does not listen for the keep-alive, so a quiet stream is reopened every 45 seconds")
	}
}
