package main

// Download speed of each model the controller is fetching, and what Hugging Face says about its download limit
// (30 days of traffic per account), both for the Models page.

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// dlMeter counts the bytes one model download takes from the network (not what is read back from disk to resume).
type dlMeter struct {
	got  atomic.Int64
	note *hfNote // nil for a download from a web address

	mu   sync.Mutex
	at   time.Time
	last int64
	rate float64

	measured bool
}

func newDLMeter(note *hfNote) *dlMeter { return &dlMeter{note: note, at: time.Now()} }

// speed is bytes a second, measured over at least two seconds, so that two people looking do not disturb it.
// ok is false until the first two seconds have passed: a speed of 0 after that is a download that stands still.
func (d *dlMeter) speed() (bps int64, ok bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if t := time.Since(d.at); t >= 2*time.Second {
		got := d.got.Load()
		now := float64(got-d.last) / t.Seconds()
		if d.rate > 0 && t < 30*time.Second {
			now = (d.rate + now) / 2
		}
		d.rate, d.last, d.at, d.measured = now, got, time.Now(), true
	}
	return int64(d.rate), d.measured
}

type meterKey struct{}

func withMeter(ctx context.Context, d *dlMeter) context.Context {
	return context.WithValue(ctx, meterKey{}, d)
}

type meteredBody struct {
	io.ReadCloser
	d *dlMeter
}

func (b meteredBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.d.got.Add(int64(n))
	return n, err
}

// meterResponse counts what is read from resp and notes a warning it carries. Without a meter it does nothing.
func meterResponse(ctx context.Context, resp *http.Response) {
	d, _ := ctx.Value(meterKey{}).(*dlMeter)
	if d == nil {
		return
	}
	d.note.see(resp)
	resp.Body = meteredBody{resp.Body, d}
}

// hfLimitShown is how long a warning stays on the page after Hugging Face last gave it.
const hfLimitShown = 24 * time.Hour

const hfLimitSpent = "Hugging Face egress limit reached: this account's 30-day download limit is used up. See huggingface.co/settings/downloads, and click Retry later"

type hfNote struct {
	mu   sync.Mutex
	text string
	at   time.Time
}

// see looks at an answer and the redirects that led to it: the warning comes with the redirect, not with the file.
func (n *hfNote) see(resp *http.Response) {
	if n == nil {
		return
	}
	text := ""
	for r := resp; r != nil; {
		if r.StatusCode == http.StatusPaymentRequired {
			text = hfLimitSpent
			break
		}
		if w := strings.TrimSpace(r.Header.Get("X-HF-Warning")); w != "" && strings.Contains(strings.ToLower(w), "egress") {
			if len(w) > 120 {
				w = w[:120]
			}
			text = "Hugging Face warns that this account is near or past its 30-day download limit (" + strings.ToValidUTF8(w, "") + "). See huggingface.co/settings/downloads"
		}
		if r.Request == nil {
			break
		}
		r = r.Request.Response
	}
	if text == "" {
		return
	}
	n.mu.Lock()
	n.text, n.at = text, time.Now()
	n.mu.Unlock()
}

func (n *hfNote) shown() string {
	n.mu.Lock()
	defer n.mu.Unlock()
	if time.Since(n.at) > hfLimitShown {
		return ""
	}
	return n.text
}

// storeView is one place models are kept, with its disk.
type storeView struct {
	ID    string `json:"id"` // "" is the controller's own disk
	Name  string `json:"name"`
	State string `json:"state"`
	Free  uint64 `json:"free"`
	Total uint64 `json:"total"`
}

func (c *Controller) storeViews() []storeView {
	// Rounded, or every log line makes the model list a new answer.
	const step = 16<<20 - 1
	dir := c.modelsStoreDir()
	out := []storeView{{State: "ok", Free: diskFree(dir) &^ step, Total: diskTotal(dir)}}
	for _, sh := range c.shareStatuses() {
		out = append(out, storeView{ID: sh.ID, Name: sh.Name, State: sh.State, Free: sh.Free &^ step, Total: sh.Total})
	}
	return out
}
