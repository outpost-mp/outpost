package main

// The controller's heartbeat: with an address saved under Settings, Notifications, the controller requests it
// every 5 minutes. A free outside monitor (Healthchecks, Uptime Kuma's push monitor, ...) that stops hearing
// from it tells the owner the controller is down, which nothing running on the controller can do. The request
// is a bare GET with no body and no identifying data; local-only mode blocks it like any other outside call.

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const heartbeatEvery = 5 * time.Minute

type heartbeatState struct {
	mu   sync.Mutex
	url  string    // the address last pinged, so a change pings at once
	at   time.Time // the last attempt
	ok   bool
	err  string
	wake chan struct{}
}

// checkHeartbeatURL accepts "" (off) or an http(s) address with a host.
func checkHeartbeatURL(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", nil
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		return "", errors.New("the heartbeat address is an http:// or https:// address, without a user name or password")
	}
	return s, nil
}

// heartbeatOnce sends one request to u and records how it went.
func (c *Controller) heartbeatOnce(u string) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	var err error
	if req, e := http.NewRequestWithContext(ctx, "GET", u, nil); e != nil {
		err = e
	} else {
		req.Header.Set("User-Agent", "Outpost-heartbeat")
		var resp *http.Response
		if resp, err = c.nt.httpClient().Do(req); err != nil {
			err = hideAddr(err) // the address holds the monitor's own key
		} else {
			resp.Body.Close()
			if resp.StatusCode/100 != 2 {
				err = errors.New(httpSays(resp.StatusCode))
			}
		}
	}
	h := &c.hb
	h.mu.Lock()
	defer h.mu.Unlock()
	h.url, h.at, h.ok, h.err = u, time.Now(), err == nil, ""
	if err != nil {
		h.err = err.Error()
	}
}

// due says whether u is to be requested now. h.mu held. The loop looks once a minute and h.at is a moment after such a
// look, so half a minute less than heartbeatEvery is enough: else every request came a minute late.
func (h *heartbeatState) due(u string, now time.Time) bool {
	return u != "" && (u != h.url || now.Sub(h.at) >= heartbeatEvery-30*time.Second)
}

// heartbeatLoop pings on a timer; saving a new address wakes it to ping at once.
func (c *Controller) heartbeatLoop() {
	h := &c.hb
	h.mu.Lock()
	if h.wake == nil {
		h.wake = make(chan struct{}, 1)
	}
	wake := h.wake
	h.mu.Unlock()
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		c.mu.Lock()
		u := strings.TrimSpace(c.settings.Notify.HeartbeatURL)
		c.mu.Unlock()
		h.mu.Lock()
		due := h.due(u, time.Now())
		h.mu.Unlock()
		if due {
			c.heartbeatOnce(u)
		}
		select {
		case <-t.C:
		case <-wake:
		}
	}
}

func (c *Controller) wakeHeartbeat() {
	c.hb.mu.Lock()
	w := c.hb.wake
	c.hb.mu.Unlock()
	if w != nil {
		select {
		case w <- struct{}{}:
		default:
		}
	}
}

// heartbeatView is what the Settings page shows beside the address.
func (c *Controller) heartbeatView() map[string]any {
	h := &c.hb
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.at.IsZero() || h.url == "" || h.url != strings.TrimSpace(c.settings.Notify.HeartbeatURL) {
		return map[string]any{}
	}
	return map[string]any{"at": h.at, "ok": h.ok, "error": h.err}
}
