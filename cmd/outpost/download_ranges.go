package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"hash"
	"io"
	"log"
	"net/http"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// A big file is fetched over several connections at once, because the servers that hold models give each connection
// only part of a fast line. The pieces wait in memory and go into the .part file strictly in order, so everything that
// reads one (going on after a pause, the note of what is surely on disk, the checksum) sees what a single
// connection would have left there.

const (
	rangeChunk   = 8 << 20         // asked for at a time
	rangePerFile = 16              // pieces of one file under way or waiting to be written
	rangeAhead   = 8 * time.Second // how much of a slow line's work may wait in memory, where a crash or a pause loses it
	rangeTries   = 3               // without a byte in between, before the whole attempt starts again
	rangeWrite   = 1 << 20         // handed to the disk at a time...
	rangeWait    = 500 * time.Millisecond
)

// rangeSlots is how many pieces all downloads of this program hold together: a thirty-second of the memory, at most 256 MB.
var rangeSlots = sync.OnceValue(func() chan struct{} {
	ram := uint64(8 << 30)
	switch runtime.GOOS {
	case "linux":
		if n := readMeminfo()["MemTotal"]; n > 0 {
			ram = n
		}
	case "windows":
		if n := windowsRAM(); n > 0 {
			ram = n
		}
	}
	return make(chan struct{}, min(max(ram/32/rangeChunk, 2), 32))
})

var (
	rangeFiles atomic.Int32 // downloads that share the slots now
	rangeBufs  = sync.Pool{New: func() any { b := make([]byte, rangeChunk); return &b }}
)

// ownConnections is client with a connection of its own for every request under way. Over HTTP/2, which Go picks by itself,
// all downloads from one server share a single connection, and with it the speed of one.
func ownConnections(client *http.Client) (_ *http.Client, done func()) {
	rt := client.Transport
	if rt == nil {
		rt = http.DefaultTransport
	}
	base, ok := rt.(*http.Transport)
	if !ok {
		return client, func() {}
	}
	tr := base.Clone()
	tr.Protocols = new(http.Protocols)
	tr.Protocols.SetHTTP1(true)
	tr.ForceAttemptHTTP2, tr.TLSNextProto = false, nil
	if tr.TLSClientConfig == nil {
		tr.TLSClientConfig = &tls.Config{}
	}
	tr.TLSClientConfig.NextProtos = []string{"http/1.1"} // a clone still offers h2 to the server, and then cannot read the answer
	tr.DisableKeepAlives = false
	tr.MaxIdleConnsPerHost = rangePerFile
	own := *client
	own.Transport = tr
	return &own, tr.CloseIdleConnections
}

// rangePiece is one range of the file. n bytes of buf have arrived; over is set, after err, once nothing more will.
type rangePiece struct {
	off  int64
	buf  *[]byte
	size int64
	n    atomic.Int64
	err  error
	over atomic.Bool
	slot bool
}

// rangedFetch is one attempt to fetch the rest of a file in pieces.
type rangedFetch struct {
	client    *http.Client
	from      *http.Request // the request that was answered in the end, after redirects
	version   string
	size      int64
	wake      chan struct{} // something arrived
	got       atomic.Int64  // bytes, by all pieces
	mu        sync.Mutex
	most      int // pieces at once; halved when the server or the line refuses, and slowly raised again
	good      int
	worked    atomic.Bool // a range was answered with what was asked for
	misplaced atomic.Bool // one was answered with something else
	refused   atomic.Bool // one was answered with an error
}

// errRangeRefused: the server does not do what its first answer promised, or has another file by now.
var errRangeRefused = errors.New("the server did not send the part that was asked for")

// canRange reports that the rest of the file, which resp is about to send from have on, may be fetched in pieces.
func canRange(resp *http.Response, have, size int64, version string) bool {
	if size-have <= 2*rangeChunk || version == "" || resp.ContentLength != size-have {
		return false // small, or nothing would tell another file under the same address
	}
	return resp.StatusCode == http.StatusPartialContent || strings.EqualFold(resp.Header.Get("Accept-Ranges"), "bytes")
}

// fetchRanges gets the rest of a file (from *have up to size) over several connections and hands it to put in order. first is
// the answer that is already coming in: it becomes the first piece. touch is called when some of that arrives, and
// firstErr says why it ended, and stopFirst ends it. odd reports that the server did not answer for the pieces as it should.
func fetchRanges(ctx context.Context, client *http.Client, first *http.Response, size int64, version string, have *int64,
	touch func(), firstErr func(error) error, stopFirst func(), put func([]byte) error) (odd bool, err error) {
	ctx, cancel := context.WithCancel(ctx)
	g := &rangedFetch{client: client, from: first.Request, version: version, size: size, wake: make(chan struct{}, 1), most: rangePerFile}
	slots := rangeSlots()
	rangeFiles.Add(1)
	var wg sync.WaitGroup
	var queue []*rangePiece // in the order of the file
	release := func(p *rangePiece) {
		rangeBufs.Put(p.buf)
		if p.slot {
			<-slots
		}
	}
	defer func() {
		cancel()
		stopFirst()
		wg.Wait() // they write into the buffers
		for _, p := range queue {
			release(p)
		}
		rangeFiles.Add(-1)
	}()

	next, body := *have, first.Body
	var rate float64 // bytes a second
	rateAt, rateGot := time.Now(), int64(0)
	start := func() bool {
		p := &rangePiece{off: next, size: min(rangeChunk, size-next)}
		select {
		case slots <- struct{}{}:
			p.slot = true
		default:
			if len(queue) > 0 {
				return false // the others hold them all; one piece every download may always have
			}
		}
		p.buf = rangeBufs.Get().(*[]byte)
		from := body
		body = nil
		next += p.size
		queue = append(queue, p)
		wg.Go(func() {
			g.fetch(ctx, p, from, touch, firstErr)
			p.over.Store(true)
			g.poke()
		})
		return true
	}
	start()
	used, wrote := int64(0), time.Now() // of the first piece in the queue
	tick := time.NewTicker(rangeWait)
	defer tick.Stop()
	for {
		if d := time.Since(rateAt); d >= rangeWait {
			got := g.got.Load()
			now := float64(got-rateGot) / d.Seconds()
			if rate == 0 {
				rate = now
			} else {
				rate = (rate + now) / 2
			}
			rateAt, rateGot = time.Now(), got
		}
		for next < size && len(queue) < g.window(rate, cap(slots)) && start() {
		}
		if len(queue) == 0 {
			return false, nil
		}
		p := queue[0]
		over := p.over.Load() // before n: then n is all of it
		n := p.n.Load()
		if n > used && (over || n-used >= rangeWrite || time.Since(wrote) >= rangeWait) {
			if err := put((*p.buf)[used:n]); err != nil {
				return false, err
			}
			used, wrote = n, time.Now()
			continue
		}
		if over {
			if p.err != nil {
				return g.misplaced.Load() || g.refused.Load() && !g.worked.Load(), p.err
			}
			queue, used = queue[1:], 0
			release(p)
			continue
		}
		select { // a pause ends the pieces, and that wakes this
		case <-g.wake:
		case <-tick.C:
		}
	}
}

func (g *rangedFetch) poke() {
	select {
	case g.wake <- struct{}{}:
	default:
	}
}

// window is how many pieces may be under way or waiting now.
func (g *rangedFetch) window(rate float64, slots int) int {
	g.mu.Lock()
	n := g.most
	g.mu.Unlock()
	if rate == 0 {
		return 1 // not measured yet: on a slow line more would only take from the piece that is written first
	}
	ahead := int(rate*rangeAhead.Seconds()/rangeChunk) + 1
	if rate >= 2<<20 {
		ahead = max(ahead, 4) // a server that is slow for each connection, not a slow line, shows it with a few
	}
	n = min(n, ahead)
	return max(min(n, slots/int(max(rangeFiles.Load(), 1))), 1)
}

// answered notes how a request for a piece went, so a server or line that takes only a few connections gets only a few.
func (g *rangedFetch) answered(ok bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !ok {
		g.most, g.good = max(g.most/2, 1), 0
	} else if g.good++; g.good >= 4 && g.most < rangePerFile {
		g.most, g.good = g.most+1, 0
	}
}

// fetch fills p, from body to begin with if there is one. It goes on where it stopped when a connection breaks.
func (g *rangedFetch) fetch(ctx context.Context, p *rangePiece, body io.ReadCloser, touch func(), firstErr func(error) error) {
	if body != nil {
		err := g.read(p, body, touch)
		body.Close()
		if err == nil {
			return
		}
		if ctx.Err() == nil {
			log.Printf("download: %v; going on with a new connection", explainErr(firstErr(err)))
		}
	}
	for try := 0; ; try++ {
		before := p.n.Load()
		again, err := g.once(ctx, p)
		if err == nil {
			g.answered(true)
			return
		}
		if ctx.Err() != nil {
			p.err = ctx.Err()
			return
		}
		g.answered(false)
		if p.n.Load() > before {
			try = 0
		}
		if !again || try >= rangeTries {
			p.err = err
			return
		}
		select {
		case <-ctx.Done():
			p.err = ctx.Err()
			return
		case <-time.After(time.Second << try):
		}
	}
}

// once asks for what p still misses. again is false when asking the same once more would not help.
func (g *rangedFetch) once(ctx context.Context, p *rangePiece) (again bool, err error) {
	from, end := p.off+p.n.Load(), p.off+p.size-1
	actx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	stall := time.AfterFunc(downloadStallTimeout, func() { cancel(errDownloadStalled) })
	defer stall.Stop()
	why := func(err error) error {
		if ctx.Err() == nil && context.Cause(actx) == errDownloadStalled {
			return fmt.Errorf("%w for %s, connection dropped", errDownloadStalled, downloadStallTimeout)
		}
		return hideAddr(err)
	}
	req, err := http.NewRequestWithContext(actx, "GET", g.from.URL.String(), nil)
	if err != nil {
		return false, hideAddr(err)
	}
	if key := g.from.Header.Get("Authorization"); key != "" { // Go left it out if the redirect went to another server
		req.Header.Set("Authorization", key)
	}
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", from, end))
	req.Header.Set("If-Range", g.version)
	resp, err := g.client.Do(req)
	if err != nil {
		return true, why(err)
	}
	meterResponse(ctx, resp)
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		g.refused.Store(true)
	}
	switch code := resp.StatusCode; {
	case code == http.StatusPartialContent:
	case code == http.StatusRequestTimeout || code == http.StatusTooManyRequests || code >= 500:
		return true, fmt.Errorf("%s: %s", sourceName(ctx), resp.Status)
	case code >= 400: // an address that was good for an hour: the next attempt asks for a new one
		return false, fmt.Errorf("%s: %s", sourceName(ctx), resp.Status)
	default:
		g.misplaced.Store(true)
		return false, fmt.Errorf("%s: %w", sourceName(ctx), errRangeRefused)
	}
	if resp.Header.Get("Content-Range") != fmt.Sprintf("bytes %d-%d/%d", from, end, g.size) || otherVersion(resp.Header, g.version) {
		g.misplaced.Store(true)
		return false, fmt.Errorf("%s: %w", sourceName(ctx), errRangeRefused)
	}
	g.worked.Store(true)
	if err := g.read(p, resp.Body, func() { stall.Reset(downloadStallTimeout) }); err != nil {
		return true, why(err)
	}
	return false, nil
}

// read fills p from body.
func (g *rangedFetch) read(p *rangePiece, body io.Reader, touch func()) error {
	told, toldAt := p.n.Load(), time.Now()
	for n := told; n < p.size; {
		k, err := body.Read((*p.buf)[n:p.size])
		if k > 0 {
			touch()
			n += int64(k)
			p.n.Store(n)
			g.got.Add(int64(k))
			if n-told >= rangeWrite || time.Since(toldAt) >= rangeWait {
				told, toldAt = n, time.Now()
				g.poke()
			}
		}
		if err != nil && n < p.size {
			if err == io.EOF {
				err = io.ErrUnexpectedEOF
			}
			return err
		}
	}
	return nil
}

// partSaver makes sure of what is in a .part file every partSavedEvery, beside the writing: on a network folder a flush
// takes seconds, and the download must not wait for it.
type partSaver struct {
	f       *os.File
	part    string
	version string
	last    time.Time
	running chan struct{} // closed when the flush under way has ended; nil when there was none
}

func (s *partSaver) save(have int64) {
	if flushFile(s.f) == nil {
		markPartOf(s.part, have, s.version)
	}
}

// wrote is told after every write how much the file holds.
func (s *partSaver) wrote(have int64) {
	if time.Since(s.last) <= partSavedEvery {
		return
	}
	if s.running != nil {
		select {
		case <-s.running:
		default:
			return
		}
	}
	done := make(chan struct{})
	s.running, s.last = done, time.Now()
	go func() {
		defer close(done)
		s.save(have)
	}()
}

// wait returns once no flush is under way: before the file is closed, or its note is changed by anybody else.
func (s *partSaver) wait() {
	if s.running != nil {
		<-s.running
		s.running = nil
	}
}

// writeAndHash does both at once: on a slow processor the checksum takes as long as the disk.
func writeAndHash(f *os.File, h hash.Hash, b []byte) error {
	if len(b) < 256<<10 {
		if _, err := f.Write(b); err != nil {
			return err
		}
		h.Write(b)
		return nil
	}
	hashed := make(chan struct{})
	go func() {
		defer close(hashed)
		h.Write(b)
	}()
	_, err := f.Write(b)
	<-hashed
	return err
}
