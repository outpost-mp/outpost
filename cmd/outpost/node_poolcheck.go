package main

// A pooled model is asked two questions before it counts as ready. llama-server answers /health as soon as the
// model is loaded, and that says little about a pool: other projects report pools that were "ready" and hung on
// the first real question, because a helper was never really connected, or because three helpers waited for each
// other. So the node asks one short question and one with a long text, as a chat would, and only then reports the
// model as ready. Until then no other request gets in (testingLocked).
//
// The long text takes a pool of small machines about a minute, so a pool is asked that only until it has answered it
// once: the same model, settings, llama.cpp build and helpers get the short question alone at later loads (poolProof).
// A pool that loses its way later is found by its answers (node_poolcollapse.go).
//
// What fails the test: an answer that does not come (the watchdog decides that, node_watchdog.go), a server that
// ends or loses a helper, an error of the server, and answers that are one piece repeated. A slow pool passes: the
// long question is cut short after poolLongMost when the model is seen reading on, and is a short one from the start
// when the first answer was slow. A model that answers something odd, or nothing, passes too: that is the model's
// business.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"
	"unicode"
)

// poolTestFailed starts the error of a pooled model that loaded and did not pass.
const poolTestFailed = "the pooled model loaded but did not pass its test"

var (
	poolLongMost = time.Minute      // the long question is ended after this long when the model is reading it
	poolTestMost = 20 * time.Minute // and any question after this long: past every limit of the watchdog
	poolSlow     = 30 * time.Second // a pool that takes longer for the short question gets a shorter text next
)

const (
	poolLongAnswer = "23" // what poolLongText says about shelf 3
	poolShortAsk   = "Reply with the single word OK."
	poolLongWords  = 1600 // 2,100 to 3,200 tokens, by the model: more than one batch (2,048), where some pools hang
	poolSlowWords  = 700  // about 1,000 to 1,400 tokens: one batch, which a very slow pool still reads before the watchdog's limit
	poolTestWrite  = 48   // tokens of an answer: enough to see one that only repeats itself
)

// poolLongText is a text of about words words in which no sentence comes twice.
func poolLongText(words int) string {
	var b strings.Builder
	b.WriteString("Read this stock list. A question follows.\n")
	for i, n := 1, 8; n < words; i, n = i+1, n+13 {
		fmt.Fprintf(&b, "Shelf %d holds %d boxes of part %d, last counted on day %d.\n", i, i*7%93+2, i*131%977, i*17%365+1)
	}
	b.WriteString("\nHow many boxes are on shelf 3? Answer with the number only.")
	return b.String()
}

// poolLongFor is how many words the long question may have in this context size (0: the model's own, not known here).
func poolLongFor(ctx int) int {
	if ctx <= 0 {
		return poolLongWords
	}
	return min(poolLongWords, ctx*2/5) // a line of numbers takes up to two tokens a word
}

// testingLocked says that the server's model is still being tested: only the test may ask it. l.mu must be held.
func (l *llamaMgr) testingLocked() bool { return l.testing != 0 && l.testing == l.epoch }

// testingErrLocked is the answer to a request that comes while only the node itself may ask the server, or nil. l.mu must
// be held, up to the step that counts the request: one that is taken during a speed check is cut off when the check stops
// that server. Also between two servers of a check, when there is none.
func (l *llamaMgr) testingErrLocked() *ErrInfo {
	switch {
	case l.testingLocked():
		return errf("inference_unavailable", true, "the pooled model is still being tested: it is ready in a few minutes")
	case l.checking > 0 && l.cold == nil:
		return errf("inference_unavailable", true, "the node is still finding the fastest settings for this model: it is ready in a few minutes")
	}
	return nil
}

// poolProofFor is how long an answer to the long question counts: a helper's driver, say, can change unseen.
const poolProofFor = 7 * 24 * time.Hour

// poolProof names what the long question proves: this model with these settings, on this build and these helpers.
func poolProof(rt *runtimeRecord, ml ModelLoad) string {
	if rt == nil || !ml.pooled() {
		return ""
	}
	ml.RPCPeers = slices.Clone(ml.RPCPeers)
	for i := range ml.RPCPeers {
		ml.RPCPeers[i].Token, ml.RPCPeers[i].Addr = "", "" // new at every load, and maybe after a restart
	}
	b, _ := json.Marshal(ml)
	return rt.Build + " " + rt.Variant + " " + string(b)
}

// forgetProof makes the next load of this pool ask the long question again.
func (l *llamaMgr) forgetProof(rt *runtimeRecord, ml ModelLoad) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.poolProofs, poolProof(rt, ml))
}

// testPool asks a pooled model that has just loaded its two questions, or the first one alone (poolProof). nil: it may
// be used.
func (l *llamaMgr) testPool(rt *runtimeRecord, ml ModelLoad, op string, epoch int) error {
	l.n.opStatus(op, ml.Name, "testing the pool", 0, 0, "")
	l.n.pushHeartbeat()
	start := time.Now()
	proof := poolProof(rt, ml)
	l.mu.Lock()
	if l.epoch != epoch {
		l.mu.Unlock()
		return errSuperseded
	}
	absent := absentHelper(l.fwds, false)
	at, known := l.poolProofs[proof]
	known = known && time.Since(at) < poolProofFor
	if !known || absent != nil {
		delete(l.poolProofs, proof) // until it has passed
	}
	l.mu.Unlock()
	if absent != nil {
		return fmt.Errorf("%s: %w", poolTestFailed, absent)
	}
	odd := 0 // answers that were one piece repeated
	words, cut := poolLongFor(ml.Ctx), false
	for _, q := range []struct {
		what string
		long bool
	}{
		{"a short question", false},
		{"a question with a long text", true},
	} {
		if q.long && known {
			break
		}
		text, want := poolShortAsk, "OK"
		if q.long {
			if time.Since(start) > poolSlow {
				cut = words > poolSlowWords
				words = min(words, poolSlowWords)
			}
			text, want = poolLongText(words), poolLongAnswer
		}
		said, err := l.askPool(text, q.long)
		if piece := repeatedPiece(said); err == nil && piece != "" && !strings.Contains(strings.ToUpper(piece), want) {
			// "OK OK OK" is a weak model that does not know when to stop. One other answer of real letters may be too, and
			// the same question would end the same way at every load, so that takes two. Signs alone are no language.
			if odd++; odd == 2 || !strings.ContainsFunc(piece, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }) {
				err = errors.New("the answer was one piece repeated over and over")
			}
		}
		l.mu.Lock()
		current := l.epoch == epoch
		l.mu.Unlock()
		if !current {
			return errSuperseded
		}
		if err != nil {
			l.forgetProof(rt, ml)
			return fmt.Errorf("%s (%s): %w", poolTestFailed, q.what, err)
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.epoch != epoch {
		return errSuperseded
	}
	if !l.stateLocked().answers() { // it ended after its last answer
		return fmt.Errorf("%s: %s", poolTestFailed, firstNonEmpty(l.lastErr, "llama-server ended"))
	}
	l.testing = 0
	took := time.Since(start).Round(time.Second)
	if known {
		log.Printf("load %s: the pool answered the short test question in %s; it answered the long one on %s", ml.Name, took, at.Format("2006-01-02 15:04"))
		return nil
	}
	if l.poolProofs == nil || len(l.poolProofs) >= 100 {
		l.poolProofs = map[string]time.Time{}
	}
	if !cut { // the shorter text is one batch, and proves less
		l.poolProofs[proof] = time.Now()
	}
	log.Printf("load %s: the pool answered both test questions in %s", ml.Name, took)
	return nil
}

// askPool asks one question of the test and returns what was answered, or why no answer came.
func (l *llamaMgr) askPool(text string, long bool) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), poolTestMost)
	defer cancel()
	start, steps := time.Now(), 0 // steps: how often it was seen to have read a part of the text, or written something
	begun := false                // it took the question: an error after that is no refusal
	move := func() {
		if steps++; long && steps > 1 && time.Since(start) >= poolLongMost {
			cancel() // slow, and it moved on just now: enough is known. One step is not: some pools hang on the second batch
		}
	}
	zero := 0.0
	spec := InferenceSpec{Messages: []ChatMessage{{Role: "user", Content: text}}, Params: InferenceParams{MaxTokens: poolTestWrite, Temperature: &zero, NoThink: true}}
	var said strings.Builder // like moved, only touched by this goroutine: chatSlot calls back while it runs
	out, e := l.chatSlot(ctx, spec, func(_ bool, s string) {
		said.WriteString(s)
		move()
	}, func(p promptProgress) {
		begun = true
		if p.Processed > p.Cache {
			move()
		}
	}, nil, nil, -1)
	switch {
	case e != nil && !e.Retryable && !begun && steps == 0: // it answered, and refused: a chat template without room for this, say
		log.Printf("the pool's test question was refused, which says nothing against the pool: %s", e.Code)
	case e != nil:
		return "", errors.New(l.whyNoAnswer(e))
	case out == nil && (steps == 0 || ctx.Err() == context.DeadlineExceeded): // out of time
		return "", fmt.Errorf("no answer came for %s", agoWords(poolTestMost))
	}
	return said.String(), nil
}

// whyNoAnswer is the reason behind a failed question. When the server ended, its watch knows more a moment later than
// the cut connection says: which helper was lost, say.
func (l *llamaMgr) whyNoAnswer(e *ErrInfo) string {
	if e.Code == "model_hung" {
		return "llama-server stopped answering"
	}
	for range 20 {
		l.mu.Lock()
		ended, why := l.srv == nil, l.lastErr
		l.mu.Unlock()
		if ended {
			return firstNonEmpty(why, e.Message)
		}
		time.Sleep(50 * time.Millisecond)
	}
	return e.Message
}

// repeatedPiece returns the piece that a short answer is nothing but repeats of, as from a pool that computes nonsense,
// or "". An answer that stops where it should ("OK", "23") is far too short for it.
func repeatedPiece(s string) string {
	s = strings.TrimSpace(s)
	for p := 1; p <= collapsePiece; p++ {
		if len(s) >= max(24, 6*p) && s[p:] == s[:len(s)-p] {
			return s[:p]
		}
	}
	return ""
}
