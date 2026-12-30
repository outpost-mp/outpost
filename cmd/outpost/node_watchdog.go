package main

// Hung-model watchdog. While a chat request runs, llama-server normally sends
// something at least every few seconds once it starts answering; a long prompt
// on a slow CPU can keep it quiet for minutes. Its keep-alive lines (every 30
// seconds in newer builds) and /health say nothing about the model: both come
// from threads that go on when the one doing the work is stuck (a GPU driver
// that never comes back). So only lines with data count, and a quiet server is
// asked two things:
//
//   - /health fails twice in a row after watchdogQuiet: the whole process is
//     frozen;
//   - /slots, which the working thread itself answers between two batches, gives
//     no answer for watchdogBlocked: that thread is stuck.
//
// Either way the request is cancelled with a retryable "model_hung" error (the
// controller gives the work to another node) and llama-server is killed, which
// its supervisor (watch) restarts. A server that answers both but writes
// nothing more for watchdogStall after its first word only ends this request.
//
// A person who presses Stop ends the request, and with it this check, before it
// comes to a verdict; the frozen server would then hold up whoever asks next.
// afterQuietStop goes on checking in that case.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

var (
	watchdogQuiet   = 3 * time.Minute
	watchdogTick    = 30 * time.Second
	watchdogProbe   = 10 * time.Second
	watchdogStall   = 5 * time.Minute  // no more words after the first one; twice that when nothing can say whether the model still works
	watchdogBlocked = 10 * time.Minute // longer than the slowest node reads one batch of a prompt (2,048 tokens)
	watchdogStopped = 3 * time.Second  // a request ended after this long without a word is worth a look at the server
	watchdogRecheck = 5 * time.Second
)

// watchdogsOut counts the checks that run in the background, so that a test can wait for the last one before it sets the times back.
var watchdogsOut sync.WaitGroup

// quietClock says how long a stream has been quiet, and whether the model had begun to write.
type quietClock struct {
	last    atomic.Int64 // when (monoNow) the last data came
	wrote   atomic.Bool  // the first word is out
	stalled atomic.Bool
}

func (d *quietClock) alive(wrote bool) {
	d.last.Store(monoNow())
	if wrote {
		d.wrote.Store(true)
	}
}
func (d *quietClock) silent() time.Duration { return time.Duration(monoNow() - d.last.Load()) }

func stalledErr() *ErrInfo {
	return errf("inference_unavailable", true, "the model stopped writing in the middle of the answer: nothing came for %s", agoWords(watchdogStall))
}

// agoWords is a time limit in words ("5 minutes").
func agoWords(d time.Duration) string {
	if d < time.Minute {
		return fmt.Sprintf("%d seconds", int(d.Seconds()))
	}
	return fmt.Sprintf("%d minutes", int(d.Minutes()))
}

type watchdog struct {
	quietClock
	tripped atomic.Bool
}

func (d *watchdog) hung() bool { return d.tripped.Load() || d.stalled.Load() }
func (d *watchdog) err() *ErrInfo {
	if d.stalled.Load() {
		return stalledErr()
	}
	return errf("model_hung", true, "llama-server stopped answering, so it is being restarted")
}

// startWatchdog watches one request; tools says that it may be answered with a tool call, which some servers send in one piece.
func (l *llamaMgr) startWatchdog(ctx context.Context, cancel context.CancelFunc, tools bool) *watchdog {
	d := &watchdog{}
	d.alive(false)
	l.mu.Lock()
	srv := l.srv
	l.mu.Unlock()
	watchdogsOut.Add(1)
	go func() {
		defer watchdogsOut.Done()
		t := time.NewTicker(watchdogTick)
		defer t.Stop()
		strikes := 0
		var moved time.Time
		sign := ""
		var probe *slotsProbe // the one open question to /slots, asked again only once it is answered
		defer func() { probe.stop() }()
		trip := func(why string) {
			d.tripped.Store(true)
			log.Printf("watchdog: %s; restarting llama-server", why)
			cancel()
			l.killHungSrv(srv)
		}
		for {
			select {
			case <-ctx.Done():
				if d.silent() >= watchdogStopped {
					l.afterQuietStop(srv)
				}
				return
			case <-t.C:
			}
			if d.silent() < watchdogQuiet {
				strikes, moved, sign = 0, time.Time{}, ""
				probe.stop()
				probe = nil
				continue
			}
			if !l.healthy() {
				if strikes++; strikes >= 2 {
					trip(fmt.Sprintf("no output for %s and the health check failed twice", d.silent().Round(time.Second)))
					return
				}
				continue
			}
			strikes = 0
			if probe == nil {
				probe = l.askSlots(ctx)
				continue
			}
			state, now, answered := probe.answer()
			if !answered || ctx.Err() != nil {
				continue
			}
			probe = nil
			if state == slotsBlocked {
				trip(fmt.Sprintf("no output for %s, and the thread that runs the model has not answered for %s", d.silent().Round(time.Second), agoWords(watchdogBlocked)))
				return
			}
			if now != sign { // it is writing something it does not send yet (some tool calls come in one piece)
				sign, moved = now, time.Now()
			}
			limit := watchdogStall
			if state == slotsUnknown {
				if tools {
					continue // it may be writing a long tool call, and nothing can tell: the job's own time limit ends it
				}
				limit *= 2
			}
			if d.wrote.Load() && d.silent() >= limit && (state == slotsUnknown || time.Since(moved) >= limit-watchdogQuiet) {
				d.stalled.Store(true)
				log.Printf("watchdog: the answer stopped halfway and nothing came for %s; giving up on this request", d.silent().Round(time.Second))
				cancel()
				return
			}
		}
	}()
	return d
}

// afterQuietStop looks at a server whose request was ended while it was silent, and restarts it when it is frozen or
// stuck, so that the next person's request does not have to find out. One check runs at a time.
func (l *llamaMgr) afterQuietStop(srv *child) {
	if srv == nil || !l.rechecking.CompareAndSwap(false, true) {
		return
	}
	watchdogsOut.Add(1)
	go func() {
		defer watchdogsOut.Done()
		defer l.rechecking.Store(false)
		dead := 0
		probe := l.askSlots(context.Background())
		defer probe.stop()
		for {
			l.mu.Lock()
			same := l.srv == srv
			l.mu.Unlock()
			if !same {
				return // stopped or replaced
			}
			if !l.healthy() {
				if dead++; dead >= 4 {
					log.Printf("watchdog: llama-server failed its health check %d times after a stopped request; restarting it", dead)
					l.killHungSrv(srv)
					return
				}
			} else {
				dead = 0
				state, _, answered := probe.answer()
				if answered && state != slotsBlocked {
					return // it answers: the stopped request is off its hands
				}
				if answered {
					log.Printf("watchdog: the thread that runs the model has not answered for %s after a stopped request; restarting llama-server", agoWords(watchdogBlocked))
					l.killHungSrv(srv)
					return
				}
			}
			time.Sleep(watchdogRecheck)
		}
	}()
}

// healthy asks llama-server's /health with a short timeout.
func (l *llamaMgr) healthy() bool {
	client := &http.Client{Timeout: watchdogProbe}
	resp, err := client.Get(l.baseURL() + "/health")
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode == 200
}

// cardFailed says whether an error is llama-server's word for a graphics card that did not finish its work. Vulkan's own
// words for a lost card (ErrorDeviceLost) come behind "decode() failed: ".
func cardFailed(msg string) bool {
	return strings.HasSuffix(msg, "Compute error.") || strings.Contains(msg, "decode() failed: ")
}

func computeFailed(e *ErrInfo) bool { return e != nil && cardFailed(e.Message) }

// requestFailed says whether a 500 of llama-server is about the one request or its answer: a text too long for the context,
// or an answer that the server could not read.
func requestFailed(msg string) bool {
	low := strings.ToLower(msg)
	return strings.Contains(low, "context size") || strings.Contains(low, "parse") || strings.Contains(low, "invalid diff") || strings.Contains(low, "does not match the expected")
}

// failsAgain notes how a request ended, and says whether it failed with the same 500 as the one before it, with no answer in
// between: then the server may be failing every request.
func (l *llamaMgr) failsAgain(out *InferenceOutput, e *ErrInfo) bool {
	if out == nil && e == nil {
		return false // stopped by the person: says nothing
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	before := l.failed
	l.failed = ""
	if e == nil || e.fault == "" || requestFailed(e.Message) {
		return false
	}
	l.failed = e.fault
	return before == e.fault
}

// afterServerError looks at the server after an error that may be its own and not the request's. A card that was lost (a
// driver update or reset, a laptop that slept) stays lost for a running llama-server (Vulkan, Metal): it answers /health and
// fails every request from then on. So it is asked something tiny, and started again when that fails too. When it is answered,
// the request was too much for the card, and its error stays as it is. Any other 500 is looked at once it came twice in a row,
// because the question costs the chat its cache in the slot; it has to fail with the same words then. slot is the one the
// request had. A pool is left alone (node_poolcheck.go).
func (l *llamaMgr) afterServerError(out *InferenceOutput, e *ErrInfo, st *kvState, slot int) *ErrInfo {
	again := l.failsAgain(out, e)
	if !computeFailed(e) && !again {
		return e
	}
	l.mu.Lock()
	srv, pooled := l.srv, len(l.fwds) > 0
	l.mu.Unlock()
	if pooled {
		return e
	}
	ctx, cancel := context.WithTimeout(context.Background(), watchdogTick)
	defer cancel()
	spec := InferenceSpec{Messages: []ChatMessage{{Role: "user", Content: "Say OK."}}, Params: InferenceParams{MaxTokens: 1}}
	if slot >= 0 {
		// From here on the slot holds the test question. Kept as the chat's cache, it would replace the file of the chat.
		l.mu.Lock()
		s := &st.slots[slot]
		s.owner, s.key, s.rp, s.dirty, s.tokens = "", nil, nil, false, 0
		l.mu.Unlock()
	}
	_, test := l.chatSlot(ctx, spec, func(bool, string) {}, nil, nil, st, slot)
	// A test question that is turned away or takes too long says nothing about the server. One that ends at it does.
	broken := computeFailed(test) || test != nil && test.fault != "" && test.fault == e.fault
	if !broken && (test == nil || !endsSoon(srv)) {
		l.mu.Lock()
		l.failed = "" // it is asked again after two more failures, not after each one
		l.mu.Unlock()
		return e
	}
	if broken {
		log.Printf("watchdog: llama-server fails every request, also the node's own (%s); restarting it", map[bool]string{true: "its graphics card was lost, most likely", false: "always the same error"}[computeFailed(test)])
		l.killHungSrv(srv)
	}
	if !computeFailed(e) && !computeFailed(test) {
		return errf("inference_unavailable", true, "the model server failed every request, so it is being started again")
	}
	return errf("inference_unavailable", true, "the model server lost its graphics card in the middle of the answer, so it is being started again")
}

// endsSoon says whether the server has ended, or does within a moment: the answer to a request fails before the
// process is seen to be gone.
func endsSoon(srv *child) bool {
	if srv == nil {
		return false
	}
	select {
	case <-srv.exited:
		return true
	case <-time.After(2 * time.Second):
		return false
	}
}

const (
	slotsUnknown = iota // no such page, or not one this code can read
	slotsBlocked        // no answer in time: the working thread is in the middle of something
	slotsAnswer
)

// slotsProbe is one question to /slots that is still open or just answered. llama-server answers between two batches, and one
// batch of a prompt can take minutes on a slow node: many short questions could all fall inside batches and make a healthy
// server look stuck, so one question waits for the whole time (watchdogBlocked).
type slotsProbe struct {
	cancel context.CancelFunc
	done   chan struct{}
	state  int
	sign   string
}

func (l *llamaMgr) askSlots(ctx context.Context) *slotsProbe {
	ctx, cancel := context.WithCancel(ctx)
	p := &slotsProbe{cancel: cancel, done: make(chan struct{})}
	go func() {
		defer cancel()
		p.state, p.sign = l.slotsNow(ctx)
		close(p.done)
	}()
	return p
}

func (p *slotsProbe) answer() (state int, sign string, ok bool) {
	select {
	case <-p.done:
		return p.state, p.sign, true
	default:
		return 0, "", false
	}
}

func (p *slotsProbe) stop() {
	if p != nil {
		p.cancel()
	}
}

// slotsNow asks llama-server what its slots are doing. sign changes whenever any of them reads or writes something.
func (l *llamaMgr) slotsNow(ctx context.Context) (state int, sign string) {
	ctx, cancel := context.WithTimeout(ctx, watchdogBlocked)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", l.baseURL()+"/slots", nil)
	if err != nil {
		return slotsUnknown, ""
	}
	l.authorize(req)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return slotsBlocked, ""
		}
		return slotsUnknown, ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return slotsUnknown, ""
	}
	var slots []struct {
		Task int             `json:"id_task"`
		Read int             `json:"n_prompt_tokens_processed"`
		Next json.RawMessage `json:"next_token"` // a list of one, or in older builds the object itself
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 64<<20)).Decode(&slots) != nil {
		return slotsUnknown, ""
	}
	type next struct {
		Decoded int `json:"n_decoded"`
	}
	var b strings.Builder
	for _, s := range slots {
		var list []next
		var one next
		if json.Unmarshal(s.Next, &list) == nil && len(list) > 0 {
			one = list[0]
		} else {
			_ = json.Unmarshal(s.Next, &one)
		}
		fmt.Fprintf(&b, "%d/%d/%d ", s.Task, s.Read, one.Decoded)
	}
	return slotsAnswer, b.String()
}

// killHung kills the current llama-server without bumping its generation, so
// watch() sees an unexpected exit and starts it again (up to 3 times).
func (l *llamaMgr) killHung() {
	l.mu.Lock()
	srv := l.srv
	l.mu.Unlock()
	l.killHungSrv(srv)
}

// killHungSrv is killHung for the server the caller watched: one that has taken its place since is left alone.
func (l *llamaMgr) killHungSrv(srv *child) {
	l.mu.Lock()
	if l.srv != srv {
		l.mu.Unlock()
		return
	}
	l.ready, l.hung = false, srv != nil
	l.mu.Unlock()
	if srv != nil && srv.cmd.Process != nil {
		_ = srv.cmd.Process.Kill() // not srv.kill: nobody waits for the end here, watch does
	}
	l.n.pushHeartbeat()
}

// watchStall ends a request to a server Outpost does not run itself (an attached one, or vLLM) that wrote the start of an
// answer and then nothing for watchdogStall. There is no second question to ask such a server, so nothing else is done, and
// a request with tools is left to the job's time limit: some servers send a tool call only once all of it is written.
func watchStall(ctx context.Context, cancel context.CancelFunc, tools bool) *quietClock {
	d := &quietClock{}
	d.alive(false)
	if tools {
		return d
	}
	watchdogsOut.Add(1)
	go func() {
		defer watchdogsOut.Done()
		t := time.NewTicker(watchdogTick)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
			if d.wrote.Load() && d.silent() >= watchdogStall {
				d.stalled.Store(true)
				log.Printf("the model server stopped writing halfway and nothing came for %s; giving up on this request", d.silent().Round(time.Second))
				cancel()
				return
			}
		}
	}()
	return d
}
