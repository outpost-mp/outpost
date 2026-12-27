package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Stop pressed for a command that has just ended, while its report still waits for its turn after a lost connection: the
// node threw the report away. The controller never heard that the job is over, showed it as running for its whole time
// limit and ten minutes more, and kept one of the node's places taken for that long.
func TestStopDoesNotLoseAResultThatWaits(t *testing.T) {
	n, got := listeningNode(t)
	n.jobs = map[string]context.CancelFunc{}
	n.mail.welcomed(true) // connected again; what waits has not been sent yet (openMail)
	_ = n.send("job.output", JobOutput{JobID: "j", Data: "a long output"})
	_ = n.send("job.result", JobResult{JobID: "j", Status: "succeeded"})
	n.cancelJob("j")
	n.openMail(n.conn, true, 0)
	for {
		select {
		case env := <-got:
			switch env.Type {
			case "job.output":
				t.Error("the output of a stopped job was sent all the same")
			case "job.result":
				return
			case "node.mail_sent":
				t.Fatal("everything that waited was sent, and the job's end was not in it")
			}
		case <-time.After(10 * time.Second):
			t.Fatal("the node sent nothing")
		}
	}
}

// An empty file among a build's many files. Past the size of one message the node leaves the files for the controller to
// fetch, the empty ones too, and one that has no bytes could not be fetched: all of the build's files were thrown away.
func TestEmptyFileAmongManyIsBroughtBack(t *testing.T) {
	n := newTestPeerNode(t)
	n.peer.info = &PeerInfo{Port: 1}
	dir := t.TempDir()
	put := func(name string, size int) {
		if err := os.WriteFile(filepath.Join(dir, name), make([]byte, size), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 22 {
		put(fmt.Sprintf("a%02d.bin", i), 1<<20)
	}
	for i := range 2000 {
		put(fmt.Sprintf("b%04d.txt", i), 1)
	}
	put("z.empty", 0)
	files, e := n.collectFiles(dir, "j", []string{"*"})
	if e != nil {
		t.Fatal(e)
	}
	last := files[len(files)-1]
	sum := sha256.Sum256(nil)
	if last.Path != "z.empty" || !last.Blob || last.SHA256 != hex.EncodeToString(sum[:]) {
		b, _ := json.Marshal(last)
		t.Fatalf("test set-up: the node reports the empty file as %s", b)
	}
	c := newNodeLink(t)
	l := c.dial("k1")
	h := helloNow()
	h.Peer = &PeerInfo{Port: 1, Fingerprint: certFingerprint([]byte("x"))}
	l.say("node.hello", h)
	waitUntil(t, "the connection", func() bool { return c.c.connOf("n1") != nil })
	dst := t.TempDir()
	if _, err := c.c.fetchJobFiles(t.Context(), "n1", "j", []FileEntry{last}, dst, nil); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(filepath.Join(dst, "z.empty")); err != nil || st.Size() != 0 {
		t.Errorf("the empty file: %v %v", st, err)
	}
}
