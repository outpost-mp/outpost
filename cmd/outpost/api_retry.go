package main

// When an app should ask again. An outside API's answer that says "not now" (a busy node, a model that is still being
// added) carries a Retry-After header, and the official libraries wait that long before they repeat the request by
// themselves; without it they ask again within a second or two, find the cluster just as busy and give up.
//
// The wait goes with the error, where the reason is known (askAgainErr, loadErr.again); sayWhen puts it on the answer.
// An answer that no wait makes better has none, so its app shows the reason at once: a model nobody has, no node
// online, a load that failed.

import (
	"errors"
	"math"
	"net/http"
	"strconv"
	"time"
)

const (
	retrySoon    = 5 * time.Second  // the request waited in line until it gave up: back into the line
	retryBusy    = 15 * time.Second // a node must finish something first
	retryLoading = 30 * time.Second // a model is on its way back onto a node
	// The Anthropic library waits as long as it is told, without a word to the person, and OpenAI's gives up when told
	// more than two minutes. So nobody is told more than this, also when it is known to take longer.
	retryMost = time.Minute
)

// askAgainErr is an error that goes away by itself: the request is worth sending again after in.
type askAgainErr struct {
	err error
	in  time.Duration
}

func (e *askAgainErr) Error() string { return e.err.Error() }
func (e *askAgainErr) Unwrap() error { return e.err }

// retryIn is how long to wait before asking again after err; 0 when waiting is no help, or nobody knows.
func retryIn(err error) time.Duration {
	var ask *askAgainErr
	var load *loadErr
	switch {
	case errors.As(err, &ask):
		return min(ask.in, retryMost)
	case errors.As(err, &load):
		return min(load.again, retryMost)
	case errors.Is(err, errNodeAway): // the next try takes another node
		return retrySoon
	}
	return 0
}

// sayWhen adds the Retry-After header that goes with err. Call it before the status is written.
func sayWhen(w http.ResponseWriter, err error) {
	if in := retryIn(err); in > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(in.Seconds()))))
	}
}
