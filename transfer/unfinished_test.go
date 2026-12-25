package transfer

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// Unfinished copies: what counts as arrived, what an ordinary download may go on with, and a disk that fills up.

func doneList(sum string, chunks ...int) []byte {
	s := fmt.Sprintf("sha256:%s:%d\n", sum, testChunk)
	for _, c := range chunks {
		s += fmt.Sprintf("%d\n", c)
	}
	return []byte(s)
}

func TestPartDoneAndSettlePart(t *testing.T) {
	const size = 4*testChunk + 100
	other := strings.Repeat("0", 64)
	sum := strings.Repeat("a", 64)
	for _, tc := range []struct {
		name       string
		list       []byte
		size       int64
		sha        string
		done, lead int64
	}{
		{"nothing yet", doneList(sum), size, sum, 0, 0},
		{"an empty list", nil, size, sum, 0, 0},
		{"in order", doneList(sum, 0, 1), size, sum, 2 * testChunk, 2 * testChunk},
		{"with a hole", doneList(sum, 3, 0, 1), size, sum, 3 * testChunk, 2 * testChunk},
		{"the first is missing", doneList(sum, 1, 2), size, sum, 2 * testChunk, 0},
		{"listed twice", doneList(sum, 0, 0), size, sum, testChunk, testChunk},
		{"the short last one", doneList(sum, 4), size, sum, 100, 0},
		{"all", doneList(sum, 4, 3, 2, 1, 0), size, sum, size, size},
		{"the file was cut since", doneList(sum, 0, 1, 2), testChunk, sum, testChunk, testChunk},
		{"of another file", doneList(other, 0, 1), size, sum, 0, 0},
		{"the file's sum is not known", doneList(sum, 0), size, "", testChunk, testChunk},
		{"numbers that cannot be", append(doneList(sum, 0), "99999999999\n-1\nx\n"...), size, sum, testChunk, testChunk},
	} {
		part := filepath.Join(t.TempDir(), "f.part")
		os.WriteFile(part, make([]byte, tc.size), 0o644)
		os.WriteFile(part+".done", tc.list, 0o644)
		done, lead, ok := partDone(part, tc.sha)
		if !ok || done != tc.done || lead != tc.lead {
			t.Errorf("%s: %d arrived, %d without a gap (%v), want %d and %d", tc.name, done, lead, ok, tc.done, tc.lead)
		}
		if err := SettlePart(part, tc.sha); err != nil {
			t.Errorf("%s: %v", tc.name, err)
		}
		if st, err := os.Stat(part); err != nil || st.Size() != tc.lead {
			t.Errorf("%s: cut to %v (%v), want %d", tc.name, st, err, tc.lead)
		}
		if _, err := os.Stat(part + ".done"); err == nil {
			t.Errorf("%s: the list is still there", tc.name)
		}
	}
	part := filepath.Join(t.TempDir(), "f.part")
	os.WriteFile(part, make([]byte, 300), 0o644)
	if err := SettlePart(part, sum); err != nil {
		t.Fatal(err)
	}
	if st, _ := os.Stat(part); st == nil || st.Size() != 300 {
		t.Error("an ordinary unfinished download was touched")
	}
	os.Remove(part)
	os.WriteFile(part+".done", doneList(sum, 0), 0o644)
	if err := SettlePart(part, sum); err != nil {
		t.Errorf("a list without its file: %v", err)
	}
	if _, err := os.Stat(part); err == nil {
		t.Error("made a file out of nothing")
	}
}

// An ordinary download cut the file and left the list behind (Outpost before this did): chunks the file does not hold
// must be fetched, also when this copy is itself stopped and taken up again.
func TestFetchDoesNotTrustAListLongerThanTheFile(t *testing.T) {
	const size = 4 * testChunk
	src, data, sum := makeFile(t, size)
	p := newPeer(t, "a", src, "tok")
	dest := filepath.Join(t.TempDir(), "out.gguf")
	os.WriteFile(dest+".part", data[:testChunk+10], 0o644)
	os.WriteFile(dest+".part.done", doneList(sum, 0, 1, 2), 0o644)

	stopped := errors.New("stopped here")
	r := req(dest, size, sum, p.Peer)
	r.Room = func() error { return stopped }
	if _, err := Fetch(t.Context(), r); !errors.Is(err, stopped) {
		t.Fatalf("got %v", err)
	}
	if done, _, _ := PartDone(dest + ".part"); done != testChunk {
		t.Fatalf("%d bytes count as arrived, want the one chunk that is there", done)
	}
	if res, err := Fetch(t.Context(), req(dest, size, sum, p.Peer)); err != nil || len(res.Bad) != 0 {
		t.Fatalf("%+v %v", res, err)
	}
	if got, _ := os.ReadFile(dest); !bytes.Equal(got, data) {
		t.Fatal("the file differs")
	}
}

func TestFetchStopsWhenTheDiskGetsFull(t *testing.T) {
	const size = 6 * testChunk
	src, _, sum := makeFile(t, size)
	a, b := newPeer(t, "a", src, "tok"), newPeer(t, "b", src, "tok")
	dest := filepath.Join(t.TempDir(), "out.gguf")
	full := errors.New("stopped before the disk was full")
	r := req(dest, size, sum, a.Peer, b.Peer)
	asked := 0 // no lock: Fetch asks one at a time
	r.Room = func() error {
		if asked++; asked > 5 {
			return full
		}
		return nil
	}
	res, err := Fetch(t.Context(), r)
	if !errors.Is(err, full) || len(res.Bad) != 0 {
		t.Fatalf("got %v, blamed %v", err, res.Bad)
	}
	if _, err := os.Stat(dest + ".part.done"); err != nil {
		t.Error("what arrived was not kept")
	}
}

// A build result can have any name a file can have.
func TestFetchFilesWithOddNames(t *testing.T) {
	src, data, sum := makeFile(t, testChunk+5)
	for _, id := range []string{"art/j/dist/App #1.zip", "art/j/100% done.zip", "art/j/a%20b.zip", "art/j/what?.zip", "art/j/a b;c+d.zip", "art/j/größe.zip"} {
		p := newPeer(t, "a", src, "tok")
		p.srv.Resolve = func(got string) (string, bool) { return src, got == id }
		dest := filepath.Join(t.TempDir(), "out")
		r := req(dest, len(data), sum, p.Peer)
		r.ID = id
		if _, err := Fetch(t.Context(), r); err != nil {
			t.Errorf("%s: %v", id, err)
			continue
		}
		if got, _ := os.ReadFile(dest); !bytes.Equal(got, data) {
			t.Errorf("%s: the file differs", id)
		}
	}
}

// shortListener fails a few times as a machine without free file handles does.
type shortListener struct {
	net.Listener
	fails atomic.Int32
}

func (l *shortListener) Accept() (net.Conn, error) {
	if l.fails.Add(-1) >= 0 {
		return nil, &net.OpError{Op: "accept", Net: "tcp", Err: os.NewSyscallError("accept", syscall.EMFILE)}
	}
	return l.Listener.Accept()
}

func TestServeGoesOnAfterAShortage(t *testing.T) {
	src, _, _ := makeFile(t, 100)
	p := newPeer(t, "a", src, "tok")
	in, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	l := &shortListener{Listener: in}
	l.fails.Store(3)
	ended := make(chan error, 1)
	go func() { ended <- p.srv.Serve(l) }()
	c := &http.Client{Transport: &http.Transport{TLSClientConfig: PinTLS(p.Fingerprint)}, Timeout: 20 * time.Second}
	defer c.CloseIdleConnections()
	r, _ := http.NewRequest("GET", "https://"+in.Addr().String()+"/v1/file/m/f.gguf", nil)
	r.Header.Set("Authorization", "Bearer tok")
	resp, err := c.Do(r)
	if err != nil {
		t.Fatalf("no answer after the shortage: %v", err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	in.Close()
	select {
	case err := <-ended:
		if !errors.Is(err, net.ErrClosed) {
			t.Errorf("ended with %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Error("a closed listener must end it")
	}
}
