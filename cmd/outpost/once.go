package main

import (
	"bytes"
	"net/http"
	"sync"
	"time"
)

// Sending the same thing twice. When the answer to a request gets lost (Wi-Fi drops, a laptop sleeps, a tab is
// duplicated), the browser cannot know whether the message arrived, and sending it again used to put it in the chat a
// second time. The web UI now gives each message it composes an id in the Idempotency-Key header. The first request with
// an id does the work; any later one of the same person to the same address gets the first one's answer. A request that
// was refused or failed is forgotten, so it can be tried again. A request without the header works as it always did.
//
// The ids are kept in memory only: after a restart of the controller a repeated message counts as new.

const (
	onceHeader  = "Idempotency-Key"
	onceKeep    = 2 * time.Hour // longer than a queued message waits for a long answer
	onceMax     = 5000          // ids remembered; the oldest go first
	onceKeyLen  = 100
	onceMaxBody = 256 << 10 // an answer larger than this is not kept (none of the wrapped requests gives one)
)

type onceStore struct {
	mu    sync.Mutex
	m     map[string]*onceEntry
	order []string // keys, oldest first; may name entries that are gone
}

type onceEntry struct {
	done chan struct{} // closed when the first request has ended
	at   time.Time
	// Set before done is closed:
	ok    bool
	code  int
	ctype string
	body  []byte
}

// once lets h run a single time for each id. It goes inside c.auth, because the ids are per person.
func (c *Controller) once(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get(onceHeader)
		if id == "" {
			h(w, r)
			return
		}
		if len(id) > onceKeyLen {
			writeJSON(w, 400, map[string]string{"error": msgBadRequest})
			return
		}
		key := c.me(r).ID + "\n" + r.URL.Path + "\n" + id
		for {
			e, first := c.sentOnce.claim(key, time.Now())
			if first {
				c.runOnce(e, key, h, w, r)
				return
			}
			select {
			case <-e.done:
			case <-r.Context().Done():
				return
			}
			if e.ok {
				w.Header().Set("Content-Type", e.ctype)
				w.WriteHeader(e.code)
				_, _ = w.Write(e.body)
				return
			}
			// The first one failed and was forgotten: this one tries.
		}
	}
}

func (c *Controller) runOnce(e *onceEntry, key string, h http.HandlerFunc, w http.ResponseWriter, r *http.Request) {
	rec := &onceRecorder{ResponseWriter: w}
	defer func() { // also when h panics: nobody may wait for ever
		c.sentOnce.finish(key, e, rec)
	}()
	h(rec, r)
}

// claim returns the entry of key, and whether the caller is the first and must do the work.
func (s *onceStore) claim(key string, now time.Time) (*onceEntry, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.m == nil {
		s.m = map[string]*onceEntry{}
	}
	for len(s.order) > 0 {
		k := s.order[0]
		if e := s.m[k]; e != nil {
			if len(s.m) <= onceMax && len(s.order) <= 4*onceMax && now.Sub(e.at) < onceKeep {
				break
			}
			delete(s.m, k)
		}
		s.order = s.order[1:]
	}
	if e := s.m[key]; e != nil {
		return e, false
	}
	e := &onceEntry{done: make(chan struct{}), at: now}
	s.m[key] = e
	s.order = append(s.order, key)
	return e, true
}

func (s *onceStore) finish(key string, e *onceEntry, rec *onceRecorder) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e.ok = rec.code >= 200 && rec.code < 300 && !rec.tooBig; e.ok {
		e.code, e.ctype, e.body = rec.code, rec.Header().Get("Content-Type"), rec.buf.Bytes()
	} else if s.m[key] == e {
		delete(s.m, key)
	}
	close(e.done)
}

// onceRecorder passes an answer on and keeps a copy of it.
type onceRecorder struct {
	http.ResponseWriter
	code   int
	buf    bytes.Buffer
	tooBig bool
}

func (o *onceRecorder) WriteHeader(code int) {
	if o.code == 0 {
		o.code = code
	}
	o.ResponseWriter.WriteHeader(code)
}

func (o *onceRecorder) Write(b []byte) (int, error) {
	if o.code == 0 {
		o.code = 200
	}
	if o.buf.Len()+len(b) > onceMaxBody {
		o.tooBig = true
	} else {
		o.buf.Write(b)
	}
	return o.ResponseWriter.Write(b)
}

func (o *onceRecorder) Unwrap() http.ResponseWriter { return o.ResponseWriter }
