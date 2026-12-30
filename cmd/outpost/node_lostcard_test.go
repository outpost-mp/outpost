package main

import (
	"bytes"
	"context"
	"os"
	"testing"
	"time"
)

// A graphics card that is lost (a driver update, a laptop that slept, a driver reset) stays lost for a running llama-server: it
// answers its health check and fails every question with "Compute error.", until it is started again.
func TestServerThatLostItsCardIsStartedAgain(t *testing.T) {
	t.Setenv("OUTPOST_FAKE_CARD", "1")
	l, rt, pids := fakeLlamaProc(t)
	defer l.stop()
	e, _ := l.stopIf(l.begin())
	if err := l.start(rt, ModelLoad{Name: "m"}, "/nonexistent.gguf", 0, e); err != nil {
		t.Fatal(err)
	}
	if err := l.waitReady(e, 10*time.Second); err != nil {
		t.Fatal(err)
	}
	ask := func(text string) (*InferenceOutput, *ErrInfo) {
		return l.chatT(context.Background(), InferenceSpec{Messages: []ChatMessage{{Role: "user", Content: text}}}, func(bool, string) {}, nil, nil)
	}
	first := fakeAlive(t, pids)

	// One question that was too much for the card says nothing about the server.
	if _, err := ask("too much once"); err == nil || err.Code != "inference_failed" {
		t.Fatalf("a question that failed on its own: %+v", err)
	}
	if out, err := ask("hi"); err != nil || out.Text != "hello" {
		t.Fatalf("the server was fine: %+v %+v", out, err)
	}

	if _, err := ask("lose the card"); err == nil || !err.Retryable || !isNodeProblem(err) {
		t.Errorf("the node is the trouble, so another one may answer: %+v", err)
	}
	var err *ErrInfo
	for end := time.Now().Add(15 * time.Second); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		var out *InferenceOutput
		if out, err = ask("hi"); err == nil {
			if out.Text != "hello" {
				t.Fatalf("got %q", out.Text)
			}
			break
		}
	}
	if err != nil {
		t.Fatalf("no answer after the card was lost: %v", err)
	}
	if now := fakeAlive(t, pids); len(now) != 1 || len(first) != 1 || now[0] == first[0] {
		t.Errorf("the server was not started again: %v, before %v", now, first)
	}
}

// brokenRig is a running stand-in server that can be broken with a question (node_llama_supersede_test.go).
func brokenRig(t *testing.T) (ask func(text string) (*InferenceOutput, *ErrInfo), pids string) {
	t.Helper()
	t.Setenv("OUTPOST_FAKE_CARD", "1")
	l, rt, pids := fakeLlamaProc(t)
	t.Cleanup(l.stop)
	e, _ := l.stopIf(l.begin())
	if err := l.start(rt, ModelLoad{Name: "m"}, "/nonexistent.gguf", 0, e); err != nil {
		t.Fatal(err)
	}
	if err := l.waitReady(e, 10*time.Second); err != nil {
		t.Fatal(err)
	}
	return func(text string) (*InferenceOutput, *ErrInfo) {
		return l.chatT(context.Background(), InferenceSpec{Messages: []ChatMessage{{Role: "user", Content: text}}}, func(bool, string) {}, nil, nil)
	}, pids
}

// A server whose every answer is a 500 is started again, whatever the words are. A lost card is told by its words at once;
// other words count once a second request in a row fails and the node's own small question fails in the same way.
func TestServerThatFailsEveryRequestIsStartedAgain(t *testing.T) {
	for _, tc := range []struct {
		name, words string
		asks        int // requests that fail before the server is known to be of no use
	}{
		{"the driver's own words for a lost card", "decode() failed: vk::Queue::submit: ErrorDeviceLost", 1},
		{"words nobody knows", "failed to get logits", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ask, pids := brokenRig(t)
			first := fakeAlive(t, pids)
			var err *ErrInfo
			for i := range tc.asks {
				if i > 0 && isNodeProblem(err) {
					t.Fatalf("one failure is no proof: %+v", err)
				}
				_, err = ask("break with " + tc.words + ".")
			}
			if err == nil || !err.Retryable || !isNodeProblem(err) {
				t.Fatalf("the node is the trouble, so another one may answer: %+v", err)
			}
			for end := time.Now().Add(15 * time.Second); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
				if _, err = ask("hi"); err == nil {
					break
				}
			}
			if err != nil {
				t.Fatalf("no answer after that: %v", err)
			}
			now := fakeAlive(t, pids)
			if len(now) != 1 || len(first) != 1 || now[0] == first[0] {
				t.Errorf("the server was not started again: %v, before %v", now, first)
			}
			// The new one starts with a clean sheet.
			if _, err := ask("break with failed to get logits."); err == nil || isNodeProblem(err) {
				t.Errorf("one failure of the new server is no proof: %+v", err)
			}
		})
	}
}

// A request that the server cannot do fails every time it is asked, and says nothing about the server.
func TestServerThatFailsOneRequestIsLeftAlone(t *testing.T) {
	ask, pids := brokenRig(t)
	first := fakeAlive(t, pids)
	for _, words := range []string{"failed to get logits", "decode() failed: unsupported", "Context size has been exceeded", "Failed to parse input at pos 7"} {
		for range 4 {
			if _, err := ask("refuse with " + words + "."); err == nil || err.Code != "inference_failed" || isNodeProblem(err) {
				t.Fatalf("%s: %+v", words, err)
			}
		}
	}
	if out, err := ask("hi"); err != nil || out.Text != "hello" {
		t.Fatalf("the server was fine: %+v %+v", out, err)
	}
	if now := fakeAlive(t, pids); len(now) != 1 || len(first) != 1 || now[0] != first[0] {
		t.Errorf("the server was started again: %v, before %v", now, first)
	}
}

// The test question after a compute error goes to the slot of the chat that failed. What the slot holds then is not that chat,
// and must not take the place of the cache the chat has on the disk.
func TestTestQuestionIsNotKeptAsTheChat(t *testing.T) {
	n, f := kvNode(t, 1)
	a := kvRef(0xa1)
	turn(t, n, f, a, "a long document", 9000)
	turn(t, n, f, kvRef(0xb2), "b", 100) // takes the slot, so a's cache is saved
	saved, err := os.ReadFile(n.kvPath(a.ID, false))
	if err != nil {
		t.Fatal(err)
	}
	st, slot := n.llama.kvAcquire(context.Background(), a)
	if err := n.llama.afterServerError(nil, errf("inference_failed", false, "model server: Compute error."), st, slot); err == nil {
		t.Fatal("the error is gone")
	}
	f.set(slot, "Say OK.")
	n.llama.kvRelease(st, slot, nil, promptProgress{Total: 9000, Processed: 9000, TimeMs: 60000})
	turn(t, n, f, kvRef(0xc3), "c", 100)
	if now, err := os.ReadFile(n.kvPath(a.ID, false)); err != nil || !bytes.Equal(now, saved) {
		t.Errorf("the chat's cache on the disk was replaced by the test question (%v): %s", err, f.called())
	}
}
