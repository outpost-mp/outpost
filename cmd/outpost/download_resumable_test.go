package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func sumHex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// A connection that goes silent part way must be dropped and the download
// resumed from where it stopped, instead of hanging for ever.
func TestDownloadResumableRecoversFromStall(t *testing.T) {
	old := downloadStallTimeout
	downloadStallTimeout = 300 * time.Millisecond
	defer func() { downloadStallTimeout = old }()

	data := bytes.Repeat([]byte("outpost "), 4096)
	half := len(data) / 2
	dst := filepath.Join(t.TempDir(), "model.gguf")
	onDisk := func() int {
		b, _ := os.ReadFile(dst + ".part")
		return len(b)
	}
	var calls atomic.Int32
	var arrived atomic.Bool // the first half was in the file before the connection went silent
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		from, end := 0, len(data)
		if rg := r.Header.Get("Range"); rg != "" {
			if _, err := fmt.Sscanf(rg, "bytes=%d-", &from); err != nil || from > half {
				t.Errorf("Range = %q", rg)
				from = 0
			}
		}
		silent := !arrived.Load()
		if silent {
			end = half
		} else if from != half {
			t.Errorf("Range = %q, want it to go on at %d", r.Header.Get("Range"), half)
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(data)-from))
		if from > 0 {
			w.WriteHeader(http.StatusPartialContent)
		}
		w.Write(data[from:end])
		if !silent {
			return
		}
		w.(http.Flusher).Flush()
		for { // go silent with the connection open
			if onDisk() == half {
				arrived.Store(true)
			}
			select {
			case <-r.Context().Done(): // on a slow machine maybe before the half was read: then the next one goes silent too
				return
			case <-release:
				return
			case <-time.After(5 * time.Millisecond):
			}
		}
	}))
	defer srv.Close()
	defer close(release)

	type result struct {
		sum string
		err error
	}
	ch := make(chan result, 1)
	go func() {
		sum, err := downloadResumable(context.Background(), srv.Client(), srv.URL, "", dst, int64(len(data)), func(int64) {})
		ch <- result{sum, err}
	}()
	select {
	case r := <-ch:
		if r.err != nil {
			t.Fatal(r.err)
		}
		if r.sum != sumHex(data) {
			t.Fatal("wrong checksum after resuming")
		}
	case <-time.After(30 * time.Second):
		t.Fatal("download still hanging on the silent connection")
	}
	if b, _ := os.ReadFile(dst); !bytes.Equal(b, data) {
		t.Fatal("file contents differ after resuming")
	}
	if calls.Load() < 2 {
		t.Fatalf("requests = %d, want at least 2", calls.Load())
	}
}

// A refusal (gated or missing file) is reported at once, not after a minute of retries.
func TestDownloadResumableDoesNotRetryRefusal(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		http.Error(w, "gated", http.StatusForbidden)
	}))
	defer srv.Close()
	_, err := downloadResumable(context.Background(), srv.Client(), srv.URL, "", filepath.Join(t.TempDir(), "f"), 10, func(int64) {})
	if err == nil || !strings.Contains(err.Error(), "Hugging Face: 403") {
		t.Fatalf("err = %v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("retried a refusal: %d requests", calls.Load())
	}
}

// A complete .part left by a crash before the rename is finished without a request.
func TestDownloadResumableFinishesCompletePart(t *testing.T) {
	data := []byte("all of it")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("no request expected")
		http.Error(w, "range", http.StatusRequestedRangeNotSatisfiable)
	}))
	defer srv.Close()
	dst := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(dst+".part", data, 0o644); err != nil {
		t.Fatal(err)
	}
	sum, err := downloadResumable(context.Background(), srv.Client(), srv.URL, "", dst, int64(len(data)), func(int64) {})
	if err != nil || sum != sumHex(data) {
		t.Fatalf("sum %s err %v", sum, err)
	}
	if _, err := os.Stat(dst); err != nil {
		t.Fatal("not renamed into place")
	}
}

// A node download from a controller that goes silent must give up and keep the
// partial file, instead of holding the model, runtime or update step for ever.
func TestNodeFetchFileGivesUpOnSilentController(t *testing.T) {
	old := fetchSilent
	fetchSilent = 300 * time.Millisecond
	defer func() { fetchSilent = old }()

	data := bytes.Repeat([]byte("outpost "), 4096)
	half := len(data) / 2
	release := make(chan struct{})
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Goes on where the node stopped, as the controller does: started over, a slow last try left less than half.
		from := 0
		if _, err := fmt.Sscanf(r.Header.Get("Range"), "bytes=%d-", &from); err == nil && from <= half {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", from, len(data)-1, len(data)))
			w.Header().Set("Content-Length", strconv.Itoa(len(data)-from))
			w.WriteHeader(http.StatusPartialContent)
		} else {
			w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		}
		w.Write(data[from:half])
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer srv.Close()
	defer close(release)

	n := testNode(t)
	n.cfg.Controller, n.cfg.Fingerprint = srv.URL, certFingerprint(srv.Certificate().Raw)
	dst := filepath.Join(t.TempDir(), "file.bin")
	errc := make(chan error, 1)
	go func() { errc <- n.fetchFile("/v1/x", dst, sumHex(data), int64(len(data)), nil) }()
	select {
	case err := <-errc:
		if err == nil || !strings.Contains(err.Error(), "sent nothing") {
			t.Fatalf("err = %v", err)
		}
	case <-time.After(30 * time.Second):
		stacks := make([]byte, 1<<20) // says what it waits for: the network, the disk or a lock
		t.Fatalf("fetch still hanging on the silent controller\n%s", stacks[:runtime.Stack(stacks, true)])
	}
	if b, _ := os.ReadFile(dst + ".part"); !bytes.Equal(b, data[:half]) {
		t.Fatalf("partial file not kept for resuming (%d bytes)", len(b))
	}
}

// MD-3: a .part that already holds the whole file (the node stopped between the last byte and the
// rename) is installed as it is, not emptied by the controller's "416 Range Not Satisfiable".
func TestNodeFetchFileFinishesAWholePart(t *testing.T) {
	data := bytes.Repeat([]byte("outpost "), 4096)
	var requests atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Header.Get("Range") == fmt.Sprintf("bytes=%d-", len(data)) {
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable) // what http.ServeFile answers
			return
		}
		w.Write(data)
	}))
	defer srv.Close()
	n := testNode(t)
	n.cfg.Controller, n.cfg.Fingerprint = srv.URL, certFingerprint(srv.Certificate().Raw)
	dst := filepath.Join(t.TempDir(), "file.bin")
	if err := os.WriteFile(dst+".part", data, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := n.fetchFile("/v1/x", dst, sumHex(data), int64(len(data)), nil); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(dst); !bytes.Equal(b, data) {
		t.Fatalf("installed file has %d bytes, want %d", len(b), len(data))
	}

	// A whole .part with the wrong contents is fetched again, not installed.
	os.Remove(dst)
	bad := bytes.Repeat([]byte("0utpost "), 4096)
	if err := os.WriteFile(dst+".part", bad, 0o644); err != nil {
		t.Fatal(err)
	}
	before := requests.Load()
	if err := n.fetchFile("/v1/x", dst, sumHex(data), int64(len(data)), nil); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(dst); !bytes.Equal(b, data) {
		t.Fatal("a wrong .part of the right size was not replaced by a fresh copy")
	}
	if requests.Load() == before {
		t.Fatal("the wrong .part was not fetched again")
	}
}
