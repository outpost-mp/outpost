package transfer

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
)

// A peer's answer that points somewhere else is not followed: the address and the certificate of a peer
// are the controller's word, where a peer sends a request next is only the peer's.
func TestPeerRedirectIsNotFollowed(t *testing.T) {
	var hits atomic.Int32
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	defer elsewhere.Close()
	pointing := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, elsewhere.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	defer pointing.Close()
	src, data, sum := makeFile(t, 3*testChunk)
	good := newPeer(t, "good", src, "tok")
	dest := filepath.Join(t.TempDir(), "out.gguf")
	peers := []Peer{{Name: "pointing", Addr: pointing.Listener.Addr().String(), Fingerprint: Fingerprint(pointing.Certificate().Raw)}, good.Peer}
	if _, err := Fetch(context.Background(), req(dest, len(data), sum, peers...)); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(dest); len(got) != len(data) {
		t.Fatal("the file did not arrive from the other peer")
	}
	if _, err := MeasureLink(context.Background(), pointing.Listener.Addr().String(), Fingerprint(pointing.Certificate().Raw), "tok", 1<<20); err == nil {
		t.Error("a link test that was pointed elsewhere counted as measured")
	}
	if n := hits.Load(); n != 0 {
		t.Errorf("%d requests went where the peer pointed", n)
	}
}
