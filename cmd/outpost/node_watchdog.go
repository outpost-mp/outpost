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
	"os/exec"
	"strings"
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
	return errf("model_hung", true, "llama-server stopped answering, so it is being restarted and the work goes to another node")
}

func (l *llamaMgr) startWatchdog(ctx context.Context, cancel context.CancelFunc) *watchdog {
	d := &watchdog{}
	d.alive(false)
	l.mu.Lock()
	cmd := l.cmd
	l.mu.Unlock()
	go func() {
		t := time.NewTicker(watchdogTick)
		defer t.Stop()
		strikes := 0
		var blocked, moved time.Time
		sign := ""
		trip := func(why string) {
			d.tripped.Store(true)
			log.Printf("watchdog: %s; restarting llama-server", why)
			cancel()
			l.killHungCmd(cmd)
		}
		for {
			select {
			case <-ctx.Done():
				if d.silent() >= watchdogStopped {
					l.afterQuietStop(cmd)
				}
				return
			case <-t.C:
			}
			if d.silent() < watchdogQuiet {
				strikes, blocked, moved, sign = 0, time.Time{}, time.Time{}, ""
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
			state, now := l.slotsNow(ctx)
			if ctx.Err() != nil {
				continue // ended meanwhile: the case above
			}
			if state == slotsBlocked {
				if blocked.IsZero() {
					blocked = time.Now()
				} else if time.Since(blocked) >= watchdogBlocked {
					trip(fmt.Sprintf("no output for %s, and the thread that runs the model has not answered for %s", d.silent().Round(time.Second), agoWords(watchdogBlocked)))
					return
				}
				continue
			}
			blocked = time.Time{}
			if now != sign { // it is writing something it does not send yet (some tool calls come in one piece)
				sign, moved = now, time.Now()
			}
			limit := watchdogStall
			if state == slotsUnknown {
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
func (l *llamaMgr) afterQuietStop(cmd *exec.Cmd) {
	if cmd == nil || !l.rechecking.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer l.rechecking.Store(false)
		dead := 0
		start := time.Now()
		for {
			l.mu.Lock()
			same := l.cmd == cmd
			l.mu.Unlock()
			if !same {
				return // stopped or replaced
			}
			if !l.healthy() {
				if dead++; dead >= 4 {
					log.Printf("watchdog: llama-server failed its health check %d times after a stopped request; restarting it", dead)
					l.killHungCmd(cmd)
					return
				}
			} else {
				dead = 0
				if state, _ := l.slotsNow(context.Background()); state != slotsBlocked {
					return // it answers: the stopped request is off its hands
				}
				if time.Since(start) >= watchdogBlocked {
					log.Printf("watchdog: the thread that runs the model has not answered for %s after a stopped request; restarting llama-server", agoWords(watchdogBlocked))
					l.killHungCmd(cmd)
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

const (
	slotsUnknown = iota // no such page, or not one this code can read
	slotsBlocked        // no answer in time: the working thread is in the middle of something
	slotsAnswer
)

// slotsNow asks llama-server what its slots are doing. sign changes whenever any of them reads or writes something.
func (l *llamaMgr) slotsNow(ctx context.Context) (state int, sign string) {
	ctx, cancel := context.WithTimeout(ctx, watchdogProbe)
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
	cmd := l.cmd
	l.mu.Unlock()
	l.killHungCmd(cmd)
}

// killHungCmd is killHung for the server the caller watched: one that has taken its place since is left alone.
func (l *llamaMgr) killHungCmd(cmd *exec.Cmd) {
	l.mu.Lock()
	if l.cmd != cmd {
		l.mu.Unlock()
		return
	}
	l.ready, l.hung = false, cmd != nil
	l.mu.Unlock()
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
	l.n.pushHeartbeat()
}

// watchStall ends a request to a server Outpost does not run itself (an attached one, or vLLM) that wrote the start of an
// answer and then nothing for watchdogStall. There is no second question to ask such a server, so nothing else is done.
func watchStall(ctx context.Context, cancel context.CancelFunc) *quietClock {
	d := &quietClock{}
	d.alive(false)
	go func() {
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
