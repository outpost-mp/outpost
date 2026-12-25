package main

// A pool can lose its way while it runs: other projects report pooled models whose answers became one word or sign over
// and over, for every question from then on, until somebody loaded the model again. So the node looks at the end of each
// answer of a pooled model, also those for outside apps. After one that ends in a tiny piece repeated, it asks its own
// short question before anybody else may ask (testingLocked), and when the next answer collapses as well, the one with a
// long text too. Only when that goes wrong is the model loaded again: a weak model can fall into repeats without any
// fault of the pool, and loading a big pooled model takes long. The controller ends calls that repeat longer pieces (tasks_repeat.go).

import (
	"context"
	"log"
	"os/exec"
	"strings"
	"time"
	"unicode"
)

const (
	collapseSpan  = 2000             // bytes at the end of an answer that must be one piece repeated; less than the controller waits for (repeatSpan)
	collapseCode  = 5 * collapseSpan // in a code block, where a table or a picture of signs may rightly do that
	collapsePiece = 16               // the longest piece: a repeated sentence is the model's doing
	collapseLong  = 2                // at every second such answer in a row, the question with a long text is asked too
	collapseGone  = 30 * time.Second // the server is not coming back: its watch tries again after two seconds
)

var (
	collapseEvery = 30 * time.Minute // how long a pooled model is left alone once it is back
	collapseWait  = 90 * time.Second // how long a request waits while the pool is looked at
)

// answerTail keeps the end of a streamed answer, and whether it is inside a code block.
type answerTail struct {
	b     []byte
	n     int    // bytes seen
	line  []byte // the start of the current line
	fence bool
}

func (a *answerTail) add(s string) {
	a.n += len(s)
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			a.line = a.line[:0]
		} else if len(a.line) < 3 && (len(a.line) > 0 || s[i] != ' ') {
			if a.line = append(a.line, s[i]); string(a.line) == "```" {
				a.fence = !a.fence
			}
		}
	}
	if a.b = append(a.b, s...); len(a.b) > 4*collapseCode {
		a.b = append(a.b[:0], a.b[len(a.b)-collapseCode-collapsePiece:]...)
	}
}

// collapsed says whether the answer ends in one tiny piece repeated. Blank ones do not count: a model held to a JSON
// schema can write spaces to the end.
func (a *answerTail) collapsed() bool {
	span := collapseSpan
	if a.fence {
		span = collapseCode
	}
	for p := 1; p <= collapsePiece && len(a.b) >= span+p; p++ {
		i := len(a.b) - 1
		for i >= p && a.b[i] == a.b[i-p] {
			i--
		}
		if len(a.b)-1-i >= span {
			return strings.TrimSpace(string(a.b[len(a.b)-p:])) != ""
		}
	}
	return false
}

// watchCollapse returns what to do with each piece of an answer and at its end, or nils for a model on this node alone.
func (l *llamaMgr) watchCollapse(emit func(reasoning bool, text string)) (func(reasoning bool, text string), func()) {
	l.mu.Lock()
	epoch, cmd, pooled := l.epoch, l.cmd, len(l.fwds) > 0
	l.mu.Unlock()
	if !pooled || cmd == nil {
		return emit, func() {}
	}
	var think, text answerTail
	return func(reasoning bool, s string) {
			if reasoning {
				think.add(s)
			} else {
				text.add(s)
			}
			emit(reasoning, s)
		}, func() {
			if think.n+text.n > 0 {
				l.noteCollapse(epoch, cmd, think.collapsed() || text.collapsed())
			}
		}
}

// noteCollapse counts the answers that collapsed, and looks at the pool after one.
func (l *llamaMgr) noteCollapse(epoch int, cmd *exec.Cmd, collapsed bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.epoch != epoch || l.cmd != cmd || !l.ready || l.testingLocked() { // another server by now, or it is being looked at
		return
	}
	if !collapsed {
		l.collapses = 0
		return
	}
	if l.collapsing == collapseModel || !l.reloadedAt.IsZero() && time.Since(l.reloadedAt) < collapseEvery {
		return
	}
	l.collapses++
	l.testing, l.collapsing, l.lastErr = epoch, collapseLooking, "" // from here on nobody else asks it
	go l.checkCollapse(epoch, cmd, l.collapses%collapseLong == 0)
}

// What llamaMgr.collapsing says of the pool that is loaded.
const (
	collapseLooking = 1 // it is being looked at: a request waits for that a while (awaitCollapse)
	collapseModel   = 2 // it repeated itself right after it was loaded again too: the model does that, so it is left alone
)

// awaitCollapse lets a request wait while the pool is being looked at. That takes seconds, and the caller of an answer
// that was cut off for its repeats asks again at once.
func (l *llamaMgr) awaitCollapse(ctx context.Context) {
	for end := time.Now().Add(collapseWait); time.Now().Before(end) && ctx.Err() == nil; time.Sleep(50 * time.Millisecond) {
		l.mu.Lock()
		looking := l.testingLocked() && l.collapsing == collapseLooking
		l.mu.Unlock()
		if !looking {
			return
		}
	}
}

// onlyRepeats says whether the answer to a question of the node's own ends in repeats: it may begin with a few sound
// words, and a weak model may repeat what it was asked for (want).
func onlyRepeats(said, want string) bool {
	found := firstNonEmpty(repeatedPiece(said), repeatedPiece(said[len(said)/2:]))
	piece := strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return unicode.ToUpper(r)
		}
		return -1
	}, found)
	if piece == "" {
		return found != "" // signs alone
	}
	return len(piece) != len(want) || !strings.Contains(piece+piece, want)
}

// poolRepeats asks the pooled model the short question of the pool test, and with long the other one too. An error says
// nothing here: the server's own end or a hang is a matter for its watch and the watchdog.
func (l *llamaMgr) poolRepeats(ctx int, long bool) bool {
	start := time.Now()
	said, err := l.askPool(poolShortAsk, false)
	if err != nil {
		return false
	}
	if bad := onlyRepeats(said, "OK"); bad || !long {
		return bad
	}
	words := poolLongFor(ctx)
	if time.Since(start) > poolSlow { // as in testPool: the watchdog ends a server that reads one batch for too long
		words = min(words, poolSlowWords)
	}
	said, err = l.askPool(poolLongText(words), true)
	return err == nil && onlyRepeats(said, poolLongAnswer)
}

// checkCollapse asks the pooled model questions of its own and starts its server again when it only repeats itself.
func (l *llamaMgr) checkCollapse(epoch int, cmd *exec.Cmd, long bool) {
	verdict := 0
	defer func() {
		l.mu.Lock()
		if l.testing == epoch {
			l.testing = 0
		}
		if l.epoch == epoch {
			l.collapsing = verdict
		}
		l.mu.Unlock()
		l.n.pushHeartbeat()
	}()
	l.n.pushHeartbeat()
	l.mu.Lock()
	opts := l.opts
	l.mu.Unlock()
	if !l.poolRepeats(opts.Ctx, long) {
		log.Printf("an answer of the pooled model ended in endless repeats, but the model answers the node's own question: left as it is")
		return
	}
	l.mu.Lock()
	if l.epoch != epoch || l.cmd != cmd {
		l.mu.Unlock()
		return
	}
	l.nonsense = true
	l.mu.Unlock()
	log.Printf("the answers of the pooled model are endless repeats: loading it again")
	l.killHungCmd(cmd) // its watch starts it again, with the helpers it had
	gone := time.Now() // since when there has been no server
	for end := time.Now().Add(l.n.loadLimitOf(opts)); ; time.Sleep(100 * time.Millisecond) {
		l.mu.Lock()
		over, none, back := l.epoch != epoch, l.cmd == nil, l.cmd != nil && l.cmd != cmd && l.ready
		if back {
			l.reloadedAt = time.Now() // not when it began: a big pool can take longer than collapseEvery
		}
		l.mu.Unlock()
		if !none {
			gone = time.Now()
		}
		if over || time.Now().After(end) || time.Since(gone) > collapseGone {
			return // replaced, or it does not start: that is reported as for any crash
		}
		if back {
			break
		}
	}
	if l.poolRepeats(opts.Ctx, long) {
		log.Printf("the pooled model still only repeats itself after it was loaded again: the model is the likely cause, so it is left alone until the next load")
		verdict = collapseModel
	}
}
