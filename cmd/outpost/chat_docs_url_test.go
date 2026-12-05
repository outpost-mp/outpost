package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestFetchURLDoc(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/page":
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte("<html><head><title>My &amp; Page</title></head><body><p>Hello world</p><script>x()</script></body></html>"))
		case "/paper":
			w.Header().Set("Content-Type", "application/pdf")
			w.Write([]byte("%PDF-1.4 fake"))
		case "/notes.csv":
			w.Header().Set("Content-Type", "text/csv")
			w.Write([]byte("a,b\n1,2\n"))
		case "/bin":
			w.Header().Set("Content-Type", "image/png")
			w.Write([]byte("x"))
		case "/big":
			w.Header().Set("Content-Type", "text/plain")
			w.Write([]byte(strings.Repeat("x", 3000)))
		case "/redir":
			http.Redirect(w, r, "/page", 302)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	ctx := context.Background()
	// Loopback refused unless allowed.
	if _, _, err := fetchURLDoc(ctx, srv.URL+"/page", false, 1<<20); err != errBlockedAddr {
		t.Fatalf("loopback should be refused, got %v", err)
	}
	name, data, err := fetchURLDoc(ctx, srv.URL+"/page", true, 1<<20)
	if err != nil || name != "My & Page.txt" || !strings.Contains(string(data), "Hello world") || strings.Contains(string(data), "x()") {
		t.Fatalf("page: %q %q %v", name, data, err)
	}
	if name, _, err = fetchURLDoc(ctx, srv.URL+"/paper", true, 1<<20); err != nil || name != "paper.pdf" {
		t.Fatalf("pdf: %q %v", name, err)
	}
	if name, _, err = fetchURLDoc(ctx, srv.URL+"/notes.csv", true, 1<<20); err != nil || name != "notes.csv" {
		t.Fatalf("csv: %q %v", name, err)
	}
	if _, _, err = fetchURLDoc(ctx, srv.URL+"/bin", true, 1<<20); err == nil {
		t.Fatal("image link should be refused")
	}
	if _, _, err = fetchURLDoc(ctx, srv.URL+"/big", true, 1000); err == nil {
		t.Fatal("size limit not enforced")
	}
	if _, _, err = fetchURLDoc(ctx, srv.URL+"/missing", true, 1<<20); err == nil {
		t.Fatal("404 should fail")
	}
	if name, _, err = fetchURLDoc(ctx, srv.URL+"/redir", true, 1<<20); err != nil || name != "My & Page.txt" {
		t.Fatalf("redirect: %q %v", name, err)
	}
	if _, _, err = fetchURLDoc(ctx, "ftp://example.com/x", true, 1<<20); err == nil {
		t.Fatal("non-http refused")
	}
}

func TestChatDocURLRefusesInternalByDefault(t *testing.T) {
	// The redirect target check lives in webClient's dialer (covered in weblookup_test.go); here we only
	// confirm the handler maps the refusal to a 400.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("hi")) }))
	defer srv.Close()
	c := &Controller{}
	req := httptest.NewRequest("POST", "/api/chats/doc-url", strings.NewReader(`{"url":"`+srv.URL+`"}`))
	rec := httptest.NewRecorder()
	c.handleChatDocURL(rec, req)
	if rec.Code != 400 || !strings.Contains(rec.Body.String(), "internal") {
		t.Fatalf("got %d %s", rec.Code, rec.Body.String())
	}
}
