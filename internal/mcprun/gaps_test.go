package mcprun

import (
	"context"
	"strings"
	"testing"
	"time"
)

// Tests that mutation testing (testing/mutate) showed were missing.

// An answer that comes after its call gave up is nobody's: it never reaches the next call.
func TestLateAnswerIsNotTheNextOnes(t *testing.T) {
	r := start(t, "late", time.Minute, 5*time.Second)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if b, err := r.Call(ctx, []byte(`{"id":"one","method":"slow"}`)); err == nil {
		t.Fatalf("answered %s", b)
	}
	if got, err := ask(r, `"two"`); err != nil || !strings.Contains(got, `"new"`) || !strings.Contains(got, `"id":"two"`) {
		t.Errorf("%s %v", got, err)
	}
}

// Lines that are no answer do not end the call, and a question of the program does not count as one.
func TestOddLinesAreNoAnswer(t *testing.T) {
	r := start(t, "odd", time.Minute, 5*time.Second)
	if got, err := ask(r, `1`); err != nil || !strings.Contains(got, `"real"`) {
		t.Fatalf("%s %v", got, err)
	}
	// Only its last question, a real ping, is answered: an answer to an earlier one would have come before that.
	for range 200 {
		if strings.Contains(r.errText.text(), "told") {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	r.Stop()
	if e := r.End(); strings.Count(e.Stderr, "told") != 1 || !strings.Contains(e.Stderr, "told {}") {
		t.Errorf("one ping is to be answered, and nothing else: %s", e.Stderr)
	}
}

func TestLastAnswerWithoutLineEnd(t *testing.T) {
	r := start(t, "leave", time.Minute, 5*time.Second)
	if got, err := ask(r, `1`); err != nil || !strings.Contains(got, `"last"`) {
		t.Errorf("%s %v", got, err)
	}
	if e := r.End(); !strings.Contains(e.Reason, "code 0") {
		t.Errorf("%+v", e)
	}
}

// The limit on messages nobody asked for is per minute: a program that talks a little for days is fine.
func TestOtherMessagesAreCountedPerMinute(t *testing.T) {
	r := &Run{}
	note := []byte(`{"jsonrpc":"2.0","method":"note"}`)
	for i := range maxOther {
		if !r.take(note) {
			t.Fatalf("too many after %d", i)
		}
	}
	r.minute = r.minute.Add(-2 * time.Minute)
	if !r.take(note) {
		t.Error("the count did not begin again")
	}
	r.other = maxOther
	if r.take(note) {
		t.Error("no limit")
	}
}

// What an admin reads of a program's error output is its end, with nothing in it that redraws the page.
func TestErrorOutputIsItsEndAsPlainText(t *testing.T) {
	var g ring
	g.Write([]byte("first" + strings.Repeat("x", maxErrText)))
	g.Write([]byte("\nlast\tline \u202eabc\u202c \u2066d\u2069 \u0085\u009b\x7f\x1b \xff ä \u2030\n"))
	s := g.text()
	if strings.Contains(s, "first") || !strings.HasSuffix(s, "\nlast\tline abc d   ä \u2030\n") {
		t.Errorf("%q", s[max(0, len(s)-60):])
	}
	if len(g.b) != maxErrText {
		t.Errorf("%d bytes are kept", len(g.b))
	}
	if again := g.text(); again != s { // and reading it leaves it readable
		t.Error("changed")
	}
}
