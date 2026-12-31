package main

import (
	"bytes"
	"context"
	"fmt"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"outpost/internal/store"
)

// rangeSource serves data the way Hugging Face's file servers do. before may answer a request itself (true).
type rangeSource struct {
	*httptest.Server
	mu     sync.Mutex
	data   []byte
	tag    string
	asked  []string // the Range of each request
	conns  map[string]bool
	protos map[string]bool
}

func newRangeSource(t *testing.T, data []byte, before func(n int, w http.ResponseWriter, r *http.Request) bool) *rangeSource {
	s := &rangeSource{data: data, tag: `"v1"`, conns: map[string]bool{}, protos: map[string]bool{}}
	s.Server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.asked = append(s.asked, r.Header.Get("Range"))
		s.conns[r.RemoteAddr], s.protos[r.Proto] = true, true
		n := len(s.asked)
		s.mu.Unlock()
		if n == 1 { // slower than the time it takes to measure the speed, or one connection would get it all
			w = &heldBack{ResponseWriter: w}
		}
		if before != nil && before(n, w, r) {
			return
		}
		s.mu.Lock()
		data, tag := s.data, s.tag
		s.mu.Unlock()
		w.Header().Set("ETag", tag)
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(data))
	}))
	s.EnableHTTP2 = true
	s.StartTLS()
	t.Cleanup(s.Close)
	t.Cleanup(func() {
		if n := len(rangeSlots()); n != 0 {
			t.Errorf("%d pieces of memory were not given back", n)
		}
		if n := rangeFiles.Load(); n != 0 {
			t.Errorf("%d downloads still count as running", n)
		}
	})
	return s
}

// heldBack sends the start of an answer and waits, so that the download has a speed to go by, before it sends the rest.
type heldBack struct {
	http.ResponseWriter
	sent int
}

func (h *heldBack) Unwrap() http.ResponseWriter { return h.ResponseWriter }

func (h *heldBack) Flush() { h.ResponseWriter.(http.Flusher).Flush() }

func (h *heldBack) Write(b []byte) (int, error) {
	const start = 6 << 20
	if k := start - h.sent; k > 0 && k < len(b) {
		n, err := h.ResponseWriter.Write(b[:k])
		h.sent += n
		if err != nil {
			return n, err
		}
		h.Flush()
		time.Sleep(rangeWait + 200*time.Millisecond)
		m, err := h.ResponseWriter.Write(b[k:])
		h.sent += m
		return n + m, err
	}
	n, err := h.ResponseWriter.Write(b)
	if h.sent += n; h.sent-n < start && h.sent >= start {
		h.Flush()
		time.Sleep(rangeWait + 200*time.Millisecond)
	}
	return n, err
}

func (s *rangeSource) requests() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string{}, s.asked...)
}

func randomBytes(seed int64, n int) []byte {
	b := make([]byte, n)
	rand.New(rand.NewSource(seed)).Read(b)
	return b
}

func fetchAndCheck(t *testing.T, s *rangeSource, dst string, want []byte) {
	t.Helper()
	sum, err := downloadResumable(context.Background(), s.Client(), s.URL, "", dst, int64(len(want)), func(int64) {})
	if err != nil {
		t.Fatal(err)
	}
	if sum != sumHex(want) {
		t.Fatal("wrong checksum")
	}
	if b, _ := os.ReadFile(dst); !bytes.Equal(b, want) {
		t.Fatal("wrong contents")
	}
	if left, _ := filepath.Glob(dst + ".part*"); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
}

// A big file comes over several connections, also from a server that offers HTTP/2, where Go would put all on one.
func TestDownloadUsesSeveralConnections(t *testing.T) {
	data := randomBytes(1, 9*rangeChunk+12345)
	s := newRangeSource(t, data, nil)
	fetchAndCheck(t, s, filepath.Join(t.TempDir(), "m.gguf"), data)
	if s.protos["HTTP/2.0"] || len(s.conns) < 3 {
		t.Fatalf("protocols %v, %d connections", s.protos, len(s.conns))
	}
	if n := len(s.requests()); n != 10 {
		t.Fatalf("%d requests, want one for each piece", n)
	}
}

// Connections that break part way go on where they stopped; the pieces still end up in order.
func TestDownloadPiecesSurviveBrokenConnections(t *testing.T) {
	data := randomBytes(2, 6*rangeChunk)
	s := newRangeSource(t, data, func(n int, w http.ResponseWriter, r *http.Request) bool {
		var from, to int
		if n%2 == 1 && n > 1 {
			return false
		}
		if c, _ := fmt.Sscanf(r.Header.Get("Range"), "bytes=%d-%d", &from, &to); c != 2 {
			to = len(data) - 1
			w.Header().Set("Accept-Ranges", "bytes")
			w.Header().Set("Content-Length", strconv.Itoa(len(data)))
			w.Header().Set("ETag", `"v1"`)
		} else {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", from, to, len(data)))
			w.Header().Set("Content-Length", strconv.Itoa(to-from+1))
			w.WriteHeader(http.StatusPartialContent)
		}
		w.Write(data[from : from+min(1<<20, to-from)])
		w.(http.Flusher).Flush()
		panic(http.ErrAbortHandler)
	})
	fetchAndCheck(t, s, filepath.Join(t.TempDir(), "m.gguf"), data)
}

// A pause in the middle leaves the start of the file and nothing else, and the next run goes on from there.
func TestDownloadPiecesPauseAndGoOn(t *testing.T) {
	data := randomBytes(3, 8*rangeChunk)
	var slow atomic.Bool
	slow.Store(true)
	s := newRangeSource(t, data, func(n int, w http.ResponseWriter, r *http.Request) bool {
		from := 0
		fmt.Sscanf(r.Header.Get("Range"), "bytes=%d-", &from)
		if from >= 3*rangeChunk && slow.Load() { // so the pause comes in the middle, in whatever order the requests arrive
			<-r.Context().Done()
			return true
		}
		return false
	})
	dst := filepath.Join(t.TempDir(), "m.gguf")
	ctx, pause := context.WithTimeout(context.Background(), time.Minute)
	defer pause()
	go func() {
		for ctx.Err() == nil {
			if st, err := os.Stat(dst + ".part"); err == nil && st.Size() > rangeChunk {
				pause()
			}
			time.Sleep(time.Millisecond)
		}
	}()
	if _, err := downloadResumable(ctx, s.Client(), s.URL, "", dst, int64(len(data)), func(int64) {}); err == nil {
		t.Fatal("finished in spite of the pause")
	}
	kept, _ := os.ReadFile(dst + ".part")
	if len(kept) <= rangeChunk || !bytes.HasPrefix(data, kept) {
		t.Fatalf("the partial file (%d bytes) is not the start of the file", len(kept))
	}
	note, _ := os.ReadFile(dst + ".part.ok")
	if string(note) != fmt.Sprintf("%d\n%s", len(kept), `"v1"`) {
		t.Fatalf("note %q for %d bytes", note, len(kept))
	}
	slow.Store(false)
	before := len(s.requests())
	fetchAndCheck(t, s, dst, data)
	if got := s.requests()[before]; got != fmt.Sprintf("bytes=%d-", len(kept)) {
		t.Fatalf("went on with %q after %d bytes", got, len(kept))
	}
}

// A server that says it can send parts and then sends everything is asked for the file in one go.
func TestDownloadFromServerWithoutRealRanges(t *testing.T) {
	data := randomBytes(4, 4*rangeChunk)
	s := newRangeSource(t, data, func(n int, w http.ResponseWriter, r *http.Request) bool {
		w.Header().Set("Accept-Ranges", "bytes")
		w.Header().Set("ETag", `"v1"`)
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		w.Write(data)
		return true
	})
	fetchAndCheck(t, s, filepath.Join(t.TempDir(), "m.gguf"), data)
	if n := len(s.requests()); n > 12 {
		t.Fatalf("%d requests", n)
	}
}

// A file replaced while its pieces are coming in is fetched anew: never the start of one and the end of the other.
func TestDownloadPiecesOfAReplacedFile(t *testing.T) {
	first, second := randomBytes(5, 6*rangeChunk), randomBytes(6, 6*rangeChunk)
	var s *rangeSource
	s = newRangeSource(t, first, func(n int, w http.ResponseWriter, r *http.Request) bool {
		if n == 3 {
			s.mu.Lock()
			s.data, s.tag = second, `"v2"`
			s.mu.Unlock()
		}
		return false
	})
	fetchAndCheck(t, s, filepath.Join(t.TempDir(), "m.gguf"), second)
}

// Hugging Face answers with an address that is good for a while. The pieces go straight there, without the key, and when it
// is over a new one is asked for.
func TestDownloadPiecesAskForANewAddress(t *testing.T) {
	data := randomBytes(7, 7*rangeChunk)
	var left atomic.Int32
	files := newRangeSource(t, data, func(n int, w http.ResponseWriter, r *http.Request) bool {
		if r.Header.Get("Authorization") != "" {
			t.Error("the key went to the file server")
		}
		if left.Add(-1) < 0 {
			http.Error(w, "expired", http.StatusForbidden)
			return true
		}
		return false
	})
	var asked atomic.Int32
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer hf_x" {
			t.Error("the key is missing")
		}
		asked.Add(1)
		left.Store(4)
		http.Redirect(w, r, files.URL+"/signed", http.StatusFound)
	}))
	defer hub.Close()
	dst := filepath.Join(t.TempDir(), "m.gguf")
	// another host name than the file server's, as in real life
	from := strings.Replace(hub.URL, "127.0.0.1", "localhost", 1)
	sum, err := downloadResumable(context.Background(), files.Client(), from, "hf_x", dst, int64(len(data)), func(int64) {})
	if err != nil || sum != sumHex(data) {
		t.Fatalf("sum %s err %v", sum, err)
	}
	if n := asked.Load(); n < 2 || n > 5 {
		t.Fatalf("asked the hub %d times", n)
	}
}

// A server that takes two connections at a time gets two, not an endless row of refusals.
func TestDownloadPiecesFromAServerWithFewConnections(t *testing.T) {
	data := randomBytes(8, 8*rangeChunk)
	var now atomic.Int32
	s := newRangeSource(t, data, nil)
	inner := s.Config.Handler
	s.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer now.Add(-1)
		if now.Add(1) > 2 {
			http.Error(w, "slow down", http.StatusTooManyRequests)
			return
		}
		inner.ServeHTTP(w, r)
	})
	fetchAndCheck(t, s, filepath.Join(t.TempDir(), "m.gguf"), data)
}

// A disk that runs full while the pieces come in stops the download with the reason, and keeps what arrived.
func TestDownloadPiecesStopBeforeTheDiskIsFull(t *testing.T) {
	data := randomBytes(9, 6*rangeChunk)
	dst := filepath.Join(t.TempDir(), "m.gguf")
	old := diskKeep
	defer func() { diskKeep = old }()
	diskKeep = func(string) uint64 {
		if st, err := os.Stat(dst + ".part"); err == nil && st.Size() > rangeChunk {
			return 1 << 62
		}
		return 0
	}
	s := newRangeSource(t, data, func(n int, w http.ResponseWriter, r *http.Request) bool {
		var from int64
		fmt.Sscanf(r.Header.Get("Range"), "bytes=%d-", &from)
		if from >= 3*rangeChunk { // the last pieces come when the first ones are on the disk, however slow that is
			for end := time.Now().Add(testPatience); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
				if st, err := os.Stat(dst + ".part"); err != nil || st.Size() > rangeChunk {
					break
				}
			}
		}
		time.Sleep(30 * time.Millisecond) // the room is looked at 50 times a second
		return false
	})
	_, err := downloadResumable(context.Background(), s.Client(), s.URL, "", dst, int64(len(data)), func(int64) {})
	if err == nil || !strings.Contains(err.Error(), "before the disk was full") {
		t.Fatalf("err = %v", err)
	}
	kept, _ := os.ReadFile(dst + ".part")
	if len(kept) <= rangeChunk || !bytes.HasPrefix(data, kept) {
		t.Fatalf("kept %d bytes that are not the start of the file", len(kept))
	}
	diskKeep = old
	fetchAndCheck(t, s, dst, data)
}

// A network folder takes seconds to make sure of what was written. The download goes on meanwhile, and the note never
// says more than what the flush covered.
func TestDownloadDoesNotWaitForFlushes(t *testing.T) {
	oldEvery := partSavedEvery
	partSavedEvery = 0
	defer func() { partSavedEvery = oldEvery }()
	data := randomBytes(10, 5*rangeChunk)
	dst := filepath.Join(t.TempDir(), "m.gguf")
	release, stuck := make(chan struct{}), make(chan struct{})
	var once, free sync.Once
	defer free.Do(func() { close(release) })
	undo := store.OnFlushInTests(func(path string) {
		if path == dst+".part" {
			once.Do(func() { close(stuck) })
			<-release
		}
	})
	defer undo()
	s := newRangeSource(t, data, nil)
	done := make(chan error, 1)
	go func() {
		_, err := downloadResumable(context.Background(), s.Client(), s.URL, "", dst, int64(len(data)), func(int64) {})
		done <- err
	}()
	<-stuck
	for end := time.Now().Add(30 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if st, err := os.Stat(dst + ".part"); err == nil && st.Size() == int64(len(data)) {
			break
		}
		if time.Now().After(end) {
			t.Fatal("the download waited for the flush")
		}
	}
	if note, _ := os.ReadFile(dst + ".part.ok"); !strings.HasPrefix(string(note), "0\n") {
		t.Fatalf("the note says %q before anything was flushed", note)
	}
	free.Do(func() { close(release) })
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(dst); !bytes.Equal(b, data) {
		t.Fatal("wrong contents")
	}
}

// Several downloads share the memory, and each one always gets on.
func TestDownloadsShareThePieces(t *testing.T) {
	data := randomBytes(11, 4*rangeChunk)
	s := newRangeSource(t, data, nil)
	slots := rangeSlots()
	for range cap(slots) { // somebody else holds them all
		slots <- struct{}{}
	}
	defer func() {
		for range cap(slots) {
			<-slots
		}
	}()
	dir := t.TempDir()
	var wg sync.WaitGroup
	for i := range 3 {
		wg.Go(func() {
			sum, err := downloadResumable(context.Background(), s.Client(), s.URL, "", filepath.Join(dir, strconv.Itoa(i)), int64(len(data)), func(int64) {})
			if err != nil || sum != sumHex(data) {
				t.Errorf("sum %s err %v", sum, err)
			}
		})
	}
	wg.Wait()
}

// How many pieces a download may hold follows the speed of the line and the other downloads.
func TestRangeWindow(t *testing.T) {
	g := &rangedFetch{most: rangePerFile}
	for _, c := range []struct {
		rate  float64
		files int32
		want  int
	}{{0, 1, 1}, {100 << 10, 1, 1}, {1 << 20, 1, 2}, {2 << 20, 1, 4}, {8 << 20, 1, 9}, {200 << 20, 1, 16}, {200 << 20, 4, 8}, {200 << 20, 100, 1}} {
		rangeFiles.Add(c.files)
		if got := g.window(c.rate, 32); got != c.want {
			t.Errorf("window at %.0f B/s with %d downloads = %d, want %d", c.rate, c.files, got, c.want)
		}
		rangeFiles.Add(-c.files)
	}
}
