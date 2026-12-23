package transfer

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// A peer that publishes a wrong hash list must not get the honest peers reported as bad.
func TestWrongHashListBlamesOnlyItsSender(t *testing.T) {
	src, data, sum := makeFile(t, 4*testChunk)
	wrong := append([]byte(nil), data...)
	wrong[3] ^= 1 // the rest of the list is right, so the honest peer serves some chunks too
	badPath := filepath.Join(t.TempDir(), "bad.gguf")
	os.WriteFile(badPath, wrong, 0o644)
	evil, honest := newPeer(t, "evil", badPath, "tok"), newPeer(t, "honest", src, "tok")
	res, err := Fetch(t.Context(), req(filepath.Join(t.TempDir(), "out.gguf"), len(data), sum, evil.Peer, honest.Peer))
	if err == nil {
		t.Fatal("the wrong file was accepted")
	}
	if slices.Contains(res.Bad, "honest") {
		t.Fatalf("the honest peer was blamed: %v", res.Bad)
	}
}

// A peer that stops sending in the middle of a chunk does not hold the copy.
func TestStalledPeerIsGivenUp(t *testing.T) {
	old := stallLimit
	stallLimit = 200 * time.Millisecond
	defer func() { stallLimit = old }()
	src, data, sum := makeFile(t, 3*testChunk)
	good := newPeer(t, "good", src, "tok")
	release := make(chan struct{})
	stuck := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/v1/file/") {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(http.StatusPartialContent)
		w.Write([]byte("x"))
		w.(http.Flusher).Flush()
		<-release
	}))
	defer stuck.Close()
	defer close(release)
	dest := filepath.Join(t.TempDir(), "out.gguf")
	peers := []Peer{{Name: "stuck", Addr: stuck.Listener.Addr().String(), Fingerprint: Fingerprint(stuck.Certificate().Raw)}, good.Peer}
	done := make(chan error, 1)
	go func() {
		_, err := Fetch(t.Context(), req(dest, len(data), sum, peers...))
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the stalled peer holds the copy")
	}
}
