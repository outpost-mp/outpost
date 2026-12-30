package transfer

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// Tests added after breaking this package on purpose (docs/roadmap/mutation-testing.md): each one covers a
// break that no other test noticed.

func TestFetchNeedsHashSizeAndPeers(t *testing.T) {
	src, _, sum := makeFile(t, 100)
	p := newPeer(t, "a", src, "tok")
	dest := filepath.Join(t.TempDir(), "out.gguf")
	good := req(dest, 100, sum, p.Peer)
	for name, change := range map[string]func(*Request){
		"no hash":       func(r *Request) { r.SHA256 = "" },
		"no size":       func(r *Request) { r.Size = 0 },
		"negative size": func(r *Request) { r.Size = -1 },
		"no peers":      func(r *Request) { r.Peers = nil },
	} {
		r := good
		change(&r)
		if _, err := Fetch(t.Context(), r); err == nil || !strings.Contains(err.Error(), "need a SHA-256") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if left, _ := filepath.Glob(dest + "*"); len(left) != 0 {
		t.Errorf("a refused request left files: %v", left)
	}
}

// The list of finished chunks survives a crash, so it may hold anything: only chunks of this file count.
func TestFetchSurvivesAnOddProgressFile(t *testing.T) {
	const size = 3*testChunk + 9
	src, data, sum := makeFile(t, size)
	p := newPeer(t, "a", src, "tok")
	dest := filepath.Join(t.TempDir(), "out.gguf")
	part := make([]byte, size)
	copy(part[testChunk:], data[testChunk:2*testChunk]) // only chunk 1 is really there
	os.WriteFile(dest+".part", part, 0o644)
	os.WriteFile(dest+".part.done", []byte("1\nx\n-1\n4\n99\n"), 0o644)
	r := req(dest, size, sum, p.Peer)
	var mu sync.Mutex
	var seen []int64
	r.Progress = func(n int64) { mu.Lock(); seen = append(seen, n); mu.Unlock() }
	if _, err := Fetch(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(dest)
	if !bytes.Equal(got, data) {
		t.Fatal("the file differs from the source")
	}
	if len(seen) != 3 || seen[len(seen)-1] != size || !slices.IsSorted(seen) {
		t.Errorf("progress %v: three chunks were missing and the last call must be the whole size", seen)
	}
	if _, err := os.Stat(dest + ".part.done"); err == nil {
		t.Error("the progress file was left behind")
	}
}

// Everything had arrived before the restart: the file is checked and put in place without the peer.
func TestFetchFinishesWithoutThePeerWhenAllChunksAreThere(t *testing.T) {
	_, data, sum := makeFile(t, 2*testChunk)
	dest := filepath.Join(t.TempDir(), "out.gguf")
	os.WriteFile(dest+".part", data, 0o644)
	os.WriteFile(dest+".part.done", []byte("0\n1\n"), 0o644)
	gone := Peer{Name: "gone", Addr: "127.0.0.1:1", Fingerprint: strings.Repeat("0", 64)}
	if _, err := Fetch(t.Context(), req(dest, len(data), sum, gone)); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(dest); !bytes.Equal(got, data) {
		t.Fatal("the file differs")
	}
}

// A peer that cuts files differently sends a chunk list that does not fit; the copy goes on without it.
func TestFetchIgnoresAChunkListThatDoesNotFit(t *testing.T) {
	const size = 4*testChunk + 1
	src, data, sum := makeFile(t, size)
	p := newPeer(t, "a", src, "tok")
	p.srv.Chunk = 2 * testChunk
	dest := filepath.Join(t.TempDir(), "out.gguf")
	if res, err := Fetch(t.Context(), req(dest, size, sum, p.Peer)); err != nil || len(res.Bad) != 0 {
		t.Fatalf("%+v %v", res, err)
	}
	if got, _ := os.ReadFile(dest); !bytes.Equal(got, data) {
		t.Fatal("the file differs")
	}
}

// A peer whose bytes fail their chunk hash is named and never asked again, and the good peer finishes the file.
func TestFetchDropsABadPeerAfterOneChunk(t *testing.T) {
	const size = 8 * testChunk
	src, data, sum := makeFile(t, size)
	wrong := append([]byte(nil), data...)
	for i := 10; i < size; i += testChunk {
		wrong[i] ^= 1
	}
	badPath := filepath.Join(t.TempDir(), "bad.gguf")
	os.WriteFile(badPath, wrong, 0o644)
	good, bad := newPeer(t, "good", src, "tok"), newPeer(t, "bad", badPath, "tok")
	asked := make(chan struct{})
	var mu sync.Mutex
	goodCalls, badCalls := 0, 0
	good.srv.Resolve = func(string) (string, bool) {
		mu.Lock()
		goodCalls++
		first := goodCalls == 1
		mu.Unlock()
		if !first { // the first call is for the chunk list; hold the files until the bad peer had its turn
			select {
			case <-asked:
			case <-time.After(5 * time.Second):
			}
		}
		return src, true
	}
	bad.srv.Resolve = func(string) (string, bool) {
		mu.Lock()
		badCalls++
		if badCalls == 1 {
			close(asked)
		}
		mu.Unlock()
		return badPath, true
	}
	dest := filepath.Join(t.TempDir(), "out.gguf")
	res, err := Fetch(t.Context(), req(dest, size, sum, good.Peer, bad.Peer))
	if err != nil || !slices.Equal(res.Bad, []string{"bad"}) {
		t.Fatalf("%+v %v", res, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if badCalls != 1 {
		t.Errorf("the bad peer was asked for %d chunks, want 1", badCalls)
	}
	if got, _ := os.ReadFile(dest); !bytes.Equal(got, data) {
		t.Fatal("the file differs")
	}
}

func TestFetchStopsWhenCancelled(t *testing.T) {
	src, _, sum := makeFile(t, 2*testChunk)
	p := newPeer(t, "a", src, "tok")
	ctx, cancel := context.WithCancel(t.Context())
	p.srv.Resolve = func(string) (string, bool) { cancel(); return src, true }
	dest := filepath.Join(t.TempDir(), "out.gguf")
	if _, err := Fetch(ctx, req(dest, 2*testChunk, sum, p.Peer)); err == nil {
		t.Fatal("a cancelled copy reported success")
	}
	if _, err := os.Stat(dest); err == nil {
		t.Fatal("a cancelled copy was published")
	}
}

func peerGet(t *testing.T, p *peerRig, path, auth string) (int, string) {
	t.Helper()
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: PinTLS(p.Fingerprint)}}
	defer client.CloseIdleConnections()
	r, _ := http.NewRequest("GET", "https://"+p.Addr+path, nil)
	if auth != "" {
		r.Header.Set("Authorization", auth)
	}
	resp, err := client.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestPeerServerAnswers(t *testing.T) {
	src, data, _ := makeFile(t, 100)
	p := newPeer(t, "a", src, "tok")
	p.srv.Resolve = func(id string) (string, bool) {
		return map[string]string{"m/f.gguf": src, "m/gone": src + ".gone"}[id], strings.HasPrefix(id, "m/")
	}
	p.srv.Grant("", time.Hour) // an empty token must open nothing, even if it was ever granted
	p.srv.GrantStream("", time.Hour)
	for _, c := range []struct {
		path, auth string
		want       int
	}{
		{"/v1/file/m/f.gguf", "Bearer tok", 200},
		{"/v1/file/m/f.gguf", "", 401},
		{"/v1/file/m/f.gguf", "Bearer ", 401},
		{"/v1/file/m/f.gguf", "tok", 401},
		{"/v1/file/m/f.gguf", "Bearer to", 401},
		{"/v1/chunks/m/f.gguf", "Bearer nope", 401},
		{"/v1/file/x/f.gguf", "Bearer tok", 404},
		{"/v1/chunks/x/f.gguf", "Bearer tok", 404},
		{"/v1/file/m/gone", "Bearer tok", 404},
		{"/v1/chunks/m/gone", "Bearer tok", 404},
	} {
		code, body := peerGet(t, p, c.path, c.auth)
		if code != c.want {
			t.Errorf("%s with %q: HTTP %d, want %d", c.path, c.auth, code, c.want)
		}
		if code != 200 && (len(body) > 40 || strings.Contains(body, src)) {
			t.Errorf("%s: a refusal says %q", c.path, body)
		}
		if code == 200 && body != string(data) {
			t.Errorf("%s: other bytes than the file's", c.path)
		}
	}
	// The same on the stream side: a connection that sends an empty token line gets nothing.
	p.srv.Stream = streamRig(t).srv.Stream
	cfg := PinTLS(p.Fingerprint)
	cfg.NextProtos = []string{StreamProto}
	c, err := tls.Dial("tcp", p.Addr, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	io.WriteString(c, "\n")
	if line, err := bufio.NewReader(c).ReadString('\n'); err == nil {
		t.Errorf("an empty stream token was answered with %q", line)
	}
	if _, err := DialStream(p.Addr, p.Fingerprint, "", time.Second); err == nil {
		t.Error("an empty stream token was accepted")
	}
}

// The hash list is kept per file, and made anew when the file changes: a stale one would name good peers bad.
func TestChunkListFollowsTheFile(t *testing.T) {
	src, _, _ := makeFile(t, testChunk+1)
	p := newPeer(t, "a", src, "tok")
	list := func() ChunkList {
		code, body := peerGet(t, p, "/v1/chunks/m/f.gguf", "Bearer tok")
		var cl ChunkList
		if err := json.Unmarshal([]byte(body), &cl); code != 200 || err != nil {
			t.Fatalf("HTTP %d %v", code, err)
		}
		return cl
	}
	first := list()
	if len(first.Hashes) != 2 || first.Size != testChunk+1 || first.Chunk != testChunk {
		t.Fatalf("%+v", first)
	}
	if again := list(); !slices.Equal(again.Hashes, first.Hashes) {
		t.Fatal("the same file gave another list")
	}
	old := time.Now().Add(-time.Hour)
	os.WriteFile(src, bytes.Repeat([]byte("n"), testChunk+1), 0o644) // same size
	os.Chtimes(src, old, old)
	if now := list(); slices.Equal(now.Hashes, first.Hashes) {
		t.Fatal("a file with a new date kept its old list")
	}
	os.WriteFile(src, bytes.Repeat([]byte("n"), testChunk), 0o644) // same date, other size
	os.Chtimes(src, old, old)
	if now := list(); len(now.Hashes) != 1 || now.Size != testChunk {
		t.Fatalf("a file of another size kept its old list: %+v", now)
	}
}

func TestExpiredGrantsAreDropped(t *testing.T) {
	var s Server
	s.Grant("old", time.Nanosecond)
	s.GrantStream("old", time.Nanosecond)
	time.Sleep(5 * time.Millisecond)
	s.Grant("new", time.Hour)
	s.GrantStream("new", time.Hour)
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.tokens) != 1 || len(s.streamTok) != 1 {
		t.Fatalf("%d file and %d stream grants kept, want only the live one of each", len(s.tokens), len(s.streamTok))
	}
}

// The certificate is made once; a node whose certificate changed at each start would be refused by its peers.
func TestPeerCertificateIsKept(t *testing.T) {
	dir := t.TempDir()
	_, a, err := LoadOrCreateCert(dir, "n")
	if err != nil {
		t.Fatal(err)
	}
	if _, b, err := LoadOrCreateCert(dir, "n"); err != nil || a != b {
		t.Fatalf("the second start has another certificate (%v)", err)
	}
	if fi, _ := os.Stat(filepath.Join(dir, "peer.key")); runtime.GOOS != "windows" && fi.Mode().Perm()&0o077 != 0 {
		t.Errorf("the key file is readable by others: %v", fi.Mode())
	}
	if _, _, err := LoadOrCreateCert(filepath.Join(dir, "no", "such"), "n"); err == nil {
		t.Error("a certificate that could not be saved was reported as made")
	}
}

func TestMeasureLinkSaysWhenItCannot(t *testing.T) {
	p := newPeer(t, "a", "/nonexistent", "tok")
	if _, err := MeasureLink(t.Context(), p.Addr, p.Fingerprint, "tok", 1<<20-1); err == nil {
		t.Error("a test too small to mean anything was run")
	}
	if _, err := MeasureLink(t.Context(), p.Addr, p.Fingerprint, "tok", 1<<20); err != nil {
		t.Errorf("the smallest allowed test: %v", err)
	}
	p.l.Close()
	if _, err := MeasureLink(t.Context(), p.Addr, p.Fingerprint, "tok", 1<<20); err == nil {
		t.Error("a node that does not answer was measured")
	}
}

// A full disk here is said at once, and is not taken for a peer that cannot deliver.
func TestFetchSaysThatThisDiskFailed(t *testing.T) {
	src, _, sum := makeFile(t, 2*testChunk)
	peer := newPeer(t, "a", src, "tok")
	p := filepath.Join(t.TempDir(), "ro")
	if err := os.WriteFile(p, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(p) // opened for reading: every write fails
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	st := &fetchState{req: req(p, 2*testChunk, sum, peer.Peer), chunk: testChunk, n: 2, f: f, attempts: map[int]int{}, done: map[int]bool{}, by: map[int]string{}, bad: map[string]bool{}, suspect: map[string]bool{}}
	err = st.getChunk(t.Context(), &http.Client{Transport: &http.Transport{TLSClientConfig: PinTLS(peer.Fingerprint)}}, peer.Peer, 0)
	var de diskError
	if !errors.As(err, &de) {
		t.Fatalf("got %v", err)
	}
}

func init() { giveUpAfter = time.Second } // a peer that is really gone must not hold a test up

// A half-fetched older file of the same name must not pass its chunks off as the new one's, nor get the peer that
// sends the right bytes blamed for them.
func TestFetchStartsAfreshForANewerFile(t *testing.T) {
	const size = 4 * testChunk
	src, data, sum := makeFile(t, size)
	p := newPeer(t, "a", src, "tok")
	dest := filepath.Join(t.TempDir(), "out.gguf")
	old := func(done string) {
		os.WriteFile(dest+".part", bytes.Repeat([]byte("old!"), size/4), 0o644)
		os.WriteFile(dest+".part.done", []byte(done), 0o644)
	}
	old("sha256:" + strings.Repeat("0", 64) + ":" + strconv.Itoa(testChunk) + "\n0\n1\n")
	if res, err := Fetch(t.Context(), req(dest, size, sum, p.Peer)); err != nil || len(res.Bad) != 0 {
		t.Fatalf("%+v %v", res, err)
	}
	if got, _ := os.ReadFile(dest); !bytes.Equal(got, data) {
		t.Fatal("the file differs")
	}
	old("0\n1\n") // a list from an older Outpost does not say which file it is for
	if res, err := Fetch(t.Context(), req(dest, size, sum, p.Peer)); !errors.Is(err, ErrHashMismatch) || len(res.Bad) != 0 {
		t.Fatalf("blamed %v for bytes from before (%v)", res.Bad, err)
	}
	if res, err := Fetch(t.Context(), req(dest, size, sum, p.Peer)); err != nil || len(res.Bad) != 0 {
		t.Fatalf("the next try: %+v %v", res, err)
	}
}

// The hashes of a file go when the file is no longer served, also when that happens while they are worked out.
func TestHashesGoWithTheFile(t *testing.T) {
	src, _, _ := makeFile(t, 3*testChunk)
	served := true
	s := &Server{Chunk: testChunk, Resolve: func(string) (string, bool) { return src, served }}
	list := func() {
		t.Helper()
		if _, err := s.chunkList("m/f.gguf", src); err != nil {
			t.Fatal(err)
		}
	}
	list()
	if s.Known() != 1 {
		t.Fatalf("%d files known, want 1", s.Known())
	}
	s.Forget(src)
	if s.Known() != 0 {
		t.Error("known after Forget")
	}
	served = false // taken back while the hashes are worked out, after Forget
	list()
	if s.Known() != 0 {
		t.Error("known although it is not served any more")
	}
	served = true
	list()
	os.Remove(src)
	if _, err := s.chunkList("m/f.gguf", src); err == nil || s.Known() != 0 {
		t.Errorf("a file that is gone: %v, %d known", err, s.Known())
	}
}
