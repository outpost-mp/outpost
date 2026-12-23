package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// The upstream and the compatible-builds lists are fetched at the same time, not one after the other.
func TestLatestReleasesFetchesBothListsAtOnce(t *testing.T) {
	both := make(chan struct{}) // closes once two requests are being answered at the same time
	var inFlight atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if inFlight.Add(1) == 2 {
			close(both)
		}
		select {
		case <-both:
		case <-time.After(5 * time.Second): // one after the other: the second never comes
		}
		if strings.Contains(r.URL.Path, "ggml-org/llama.cpp") {
			fmt.Fprint(w, `[{"tag_name":"b9","assets":[{"name":"llama-b9-bin-ubuntu-x64.tar.gz","size":1,"browser_download_url":"https://example.invalid/u"}]}]`)
			return
		}
		fmt.Fprint(w, `[{"tag_name":"llama-compat-b9","assets":[{"name":"llama-b9-bin-ubuntu22-arm64.tar.gz","size":1,"browser_download_url":"https://example.invalid/c"}]}]`)
	}))
	defer srv.Close()
	t.Setenv("OUTPOST_GITHUB_API", srv.URL)
	c := &Controller{rtCache: &runtimeCache{}}
	rels, err := c.latestReleases(context.Background(), true)
	if err != nil || len(rels) != 1 || len(rels[0].Assets) != 2 {
		t.Fatalf("rels %+v err %v", rels, err)
	}
	select {
	case <-both:
	default:
		t.Fatal("the two lookups ran one after the other")
	}
}
