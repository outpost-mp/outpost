package main

import (
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"
)

// What a first-time user ran into when following the docs on a clean machine (docs/roadmap/new-user-walkthrough.md).

func TestErrGitHubNamesTheHourlyLimit(t *testing.T) {
	limited := &http.Response{StatusCode: 403, Header: http.Header{}}
	limited.Header.Set("X-RateLimit-Remaining", "0")
	limited.Header.Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(10*time.Minute+30*time.Second).Unix(), 10))
	if s := errGitHub(limited).Error(); !strings.Contains(s, "60 requests an hour") || !strings.Contains(s, "in about 11 min") {
		t.Errorf("used-up limit: %q", s)
	}
	limited.Header.Set("X-RateLimit-Reset", "junk")
	if s := errGitHub(limited).Error(); !strings.Contains(s, "within the hour") {
		t.Errorf("limit without a time: %q", s)
	}
	for code, remaining := range map[int]string{403: "12", 500: "0", 404: ""} {
		r := &http.Response{StatusCode: code, Header: http.Header{}}
		r.Header.Set("X-RateLimit-Remaining", remaining)
		if s := errGitHub(r).Error(); s != "GitHub: "+httpSays(code) {
			t.Errorf("%d with %q left: %q", code, remaining, s)
		}
	}
}

func TestCLIAskSaysItWaitsForPipedInput(t *testing.T) {
	s := newMoreStub(t)
	defer s.Close()
	oldIn, oldPiped, oldHint := cliStdin, cliStdinPiped, cliStdinHint
	defer func() { cliStdin, cliStdinPiped, cliStdinHint = oldIn, oldPiped, oldHint }()
	cliStdinPiped = func() bool { return true }
	cliStdinHint = 10 * time.Millisecond
	pr, pw := io.Pipe()
	time.AfterFunc(300*time.Millisecond, func() { pw.Close() })
	cliStdin = pr
	code, out, e := s.run(t, "tok", "ask", "hello")
	if code != 0 || !strings.HasPrefix(out, "echo: hello") || !strings.Contains(e, "--no-stdin") {
		t.Fatalf("%d %q %q", code, out, e)
	}
}
