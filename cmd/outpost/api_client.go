package main

// What the official client libraries (openai, anthropic, ollama, in Python and JavaScript) need from the outside
// APIs beyond the answer itself: errors in each API's own shape with a status that says whether trying again can
// help, and a sign of life while an answer takes long. testing/e2e/clientlibs.py runs the real libraries.

import (
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Node.js (and so every JavaScript library on it) gives up when an answer's headers, or its next piece, take more
// than 5 minutes; loading a model or reading a long prompt can take longer. Variables for the tests (e2e_hook.go).
var (
	apiHoldAfter = 4 * time.Minute  // an answer that is not ready starts anyway after this long (apiHold)
	apiOpenAfter = 2 * time.Second  // a stream's headers go out this long after its model was found: until then an error still gets its own status
	apiQuietMax  = 15 * time.Second // an open answer with nothing to say for this long sends something the libraries skip
)

// apiHold keeps the client of a long wait connected: after apiHoldAfter it starts the answer as a success and sends
// spaces, which JSON allows in front, until the real one is there. A failure after that point can no longer have its
// own status, so the connection is cut, which every library reports as a failed request and most try again (a model
// that could not be loaded then gives its error at once, ensureModelReady). HTTP's own note for this, 102 Processing,
// does not help: Node.js keeps counting. An apiHold stands in for the ResponseWriter it was made from.
type apiHold struct {
	http.ResponseWriter
	r      *http.Request
	next   time.Time
	stream func() // for a streamed answer: sends its sign of life instead
	opened bool   // the headers are out, with status 200
}

func newAPIHold(w http.ResponseWriter, r *http.Request) *apiHold {
	return &apiHold{ResponseWriter: w, r: r, next: time.Now().Add(apiHoldAfter)}
}

// during runs f, which must not write to the client, and shows the client signs of life while it runs.
func (h *apiHold) during(f func()) {
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		t := time.NewTimer(time.Until(h.next))
		defer t.Stop()
		for {
			select {
			case <-t.C:
				h.sign()
				h.next = time.Now().Add(apiQuietMax)
				t.Reset(apiQuietMax)
			case <-stop:
				return
			case <-h.r.Context().Done():
				return
			}
		}
	}()
	defer wg.Wait() // the answer may only be written once this has stopped
	defer close(stop)
	f()
}

func (h *apiHold) sign() {
	if h.stream != nil {
		h.stream()
		return
	}
	if !h.opened {
		h.Header().Set("Content-Type", "application/json")
		h.ResponseWriter.WriteHeader(200)
		h.opened = true
	}
	fmt.Fprint(h.ResponseWriter, " ")
	h.Flush()
}

func (h *apiHold) WriteHeader(code int) {
	if !h.opened {
		h.ResponseWriter.WriteHeader(code)
	} else if code != 200 {
		requestLogf("%s %s: failed with %d after a long wait; its connection was cut because the answer had already started", h.r.Method, loggedPath(h.r.URL.Path), code)
		panic(http.ErrAbortHandler) // cuts the connection without a line in the log
	}
}

func (h *apiHold) Flush() {
	if f, ok := h.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// apiFault is why a request got no answer, for the client.
type apiFault struct {
	status  int    // 400: this request can never work; 502: the node failed, trying again may help
	msg     string // without Outpost's internal code in front
	context bool   // the prompt is longer than the model's context
	n, max  int    // its tokens and the limit, when the model server said so
}

var (
	// apiRefusedRe is a model server turning the request itself down ("llama-server 400 Bad Request: ...").
	apiRefusedRe = regexp.MustCompile(`^\S.{0,80}? (?:400|413|422)(?: [A-Z][A-Za-z ]*)?: `)
	apiCtxRe     = regexp.MustCompile(`(?i)exceeds? the (?:available )?context|larger than the max context|exceed_context_size|maximum context length|context (?:size|length) exceeded`)
	apiCtxNumRe  = regexp.MustCompile(`\((\d+) tokens\)[^(]*\((\d+) tokens\)`)
)

// apiFaultOf sorts an inference error. The libraries try 5xx answers again by themselves, so a request the model
// refuses (too long, a picture for a model without eyes, a schema it cannot follow) must not look like one.
func apiFaultOf(err error) apiFault {
	f := apiFault{status: http.StatusBadGateway, msg: withoutErrCode(err.Error())}
	var e *ErrInfo
	if !errors.As(err, &e) || e.Code != "inference_failed" || e.Retryable {
		return f
	}
	f.context = apiCtxRe.MatchString(f.msg)
	if f.context || apiRefusedRe.MatchString(f.msg) {
		f.status = http.StatusBadRequest
	}
	if m := apiCtxNumRe.FindStringSubmatch(f.msg); f.context && m != nil {
		fmt.Sscan(m[1], &f.n)
		fmt.Sscan(m[2], &f.max)
	}
	return f
}

// openAI is the fault as the error object of the OpenAI APIs. Apps look for the code to shorten a conversation.
func (f apiFault) openAI() map[string]any {
	typ, code, msg := "server_error", any(nil), f.msg
	if f.status == http.StatusBadRequest {
		typ = "invalid_request_error"
	}
	if f.context {
		code = "context_length_exceeded"
		if f.max > 0 {
			msg = fmt.Sprintf("This model's maximum context length is %d tokens. However, your messages resulted in %d tokens.", f.max, f.n)
		}
	}
	return oaiErr(typ, code, msg)
}

// anthropic is the fault as a Messages API error. Claude Code looks for "prompt is too long" to compact a conversation.
func (f apiFault) anthropic() (status int, typ, msg string) {
	switch {
	case f.context && f.max > 0:
		return 400, "invalid_request_error", fmt.Sprintf("prompt is too long: %d tokens > %d maximum", f.n, f.max)
	case f.context:
		return 400, "invalid_request_error", "prompt is too long: " + f.msg
	case f.status == http.StatusBadRequest:
		return 400, "invalid_request_error", f.msg
	}
	return 500, "api_error", f.msg
}

// apiAuthError is the 401 in the shape of the API that was called.
func apiAuthError(w http.ResponseWriter, r *http.Request) {
	const msg = "missing or unknown API token (create one under Settings → Security and tokens)"
	switch p := r.URL.Path; {
	case strings.HasPrefix(p, "/ollama/api/"):
		ollamaError(w, 401, msg)
	case strings.HasPrefix(p, "/anthropic/"), strings.HasPrefix(p, "/v1/messages"), forAnthropic(r):
		antError(w, 401, "authentication_error", msg)
	default:
		writeJSON(w, 401, map[string]any{"error": oaiErr("invalid_request_error", "invalid_api_key", msg)})
	}
}

// forAnthropic: the Anthropic libraries name their API version on every request. GET /v1/models exists in both APIs.
func forAnthropic(r *http.Request) bool { return r.Header.Get("Anthropic-Version") != "" }

// apiStream writes a streamed answer. The headers go out with the first piece or sign of life, so a request that is
// refused at once still gets an error status.
type apiStream struct {
	w     http.ResponseWriter
	typ   string // content type
	open  func() // may be nil: writes the events that come before any text
	fill  func() // writes the sign of life: something the libraries skip
	ready bool   // the headers are out
	wrote bool   // something went out since the last quiet
}

// streamed makes the hold's answer a streamed one.
func (h *apiHold) streamed(typ string) *apiStream {
	s := &apiStream{w: h.ResponseWriter, typ: typ}
	h.stream = s.quiet
	return s
}

func (s *apiStream) begin() {
	if s.ready {
		return
	}
	s.ready = true
	s.w.Header().Set("Content-Type", s.typ)
	s.w.Header().Set("Cache-Control", "no-cache")
	s.w.WriteHeader(200)
	if s.open != nil {
		s.open()
	}
	s.flush()
}

func (s *apiStream) printf(format string, a ...any) {
	s.begin()
	fmt.Fprintf(s.w, format, a...)
	s.wrote = true
}

func (s *apiStream) flush() {
	if f, ok := s.w.(http.Flusher); ok {
		f.Flush()
	}
}

// quiet is called every so often and sends the sign of life when nothing else went out since.
func (s *apiStream) quiet() {
	s.begin()
	if !s.wrote {
		s.fill()
		s.flush()
	}
	s.wrote = false
}
