package main

// What starts again by itself when the internet (or a server on the local network) comes back: model downloads and
// look-ups that failed because their server could not be reached, and notifications that could not be sent. The update
// check has its own, shorter wait for this case (ghUnreachedWait).

import (
	"context"
	"errors"
	"log"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"outpost/internal/netguard"
)

const (
	netRetryEvery = time.Minute      // how often the loop looks
	netRetryMax   = 30 * time.Minute // the longest wait between two starts of one model
	lateNotesMax  = 50
	lateNoteAge   = 24 * time.Hour // older news is not worth a message
)

// waitNetNote ends the error of a model that starts again by itself.
const waitNetNote = "Outpost tries again by itself once the connection is back."

// sentence is s with a full stop at the end.
func sentence(s string) string {
	s = strings.TrimSpace(s)
	if s == "" || strings.HasSuffix(s, ".") {
		return s
	}
	return s + "."
}

// waitNetText is an error text with waitNetNote instead of the advice to try again.
func waitNetText(msg string) string {
	return sentence(strings.Replace(msg, "Try again when it is back; what", "What", 1)) + " " + waitNetNote
}

// worthWaiting reports whether err is an outage that ends by itself. An address a person typed whose name does not
// exist is a mistake, unless the model server's name is not found either. It may look a name up: c.mu must not be held.
func (c *Controller) worthWaiting(err error, typed bool) bool {
	if !netguard.Unreachable(err) {
		return false
	}
	var dns *net.DNSError
	if !typed || !errors.As(err, &dns) || !dns.IsNotFound {
		return true
	}
	u, perr := url.Parse(c.modelBase())
	if perr != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err = net.DefaultResolver.LookupHost(ctx, u.Hostname())
	return err != nil
}

// waitNet marks a model that has just failed because its server was not reached (worthWaiting) for a new start by
// netRetryLoop, and says so in its error. c.mu must be held.
func (m *ModelRec) waitNet() {
	m.WaitNet = true
	m.Error = waitNetText(m.Error)
	m.netNext = time.Now() // the first start waits only for the server to answer
	if m.netTries > 0 {
		m.netNext = m.netNext.Add(min(netRetryEvery<<min(m.netTries-1, 10), netRetryMax))
	}
}

func (c *Controller) netRetryLoop() {
	for {
		time.Sleep(netRetryEvery)
		c.retryWaitingModels(time.Now())
		c.sendLateNotes(time.Now())
	}
}

// retryWaitingModels starts the waiting models whose server answers again. One request per server decides that, so a
// model's row does not flicker between looking and failed while the connection is down.
func (c *Controller) retryWaitingModels(now time.Time) {
	type waiting struct {
		name, server string
		local        bool
	}
	base := c.modelBase()
	var list []waiting
	c.mu.Lock()
	if !c.safeMode { // after a crash loop nothing starts by itself (safemode.go)
		for name, m := range c.models {
			if m.Status != "failed" || !m.WaitNet || now.Before(m.netNext) {
				continue
			}
			w := waiting{name: name, server: base}
			if m.Source == "url" && len(m.SourceURLs) > 0 {
				w.server, w.local = m.SourceURLs[0], m.AllowLocal
			}
			list = append(list, w)
		}
	}
	c.mu.Unlock()
	up := map[string]bool{}
	for _, w := range list {
		ok, asked := up[w.server]
		if !ok && !asked {
			client := &http.Client{}
			if w.server != base {
				client = urlClient(w.local)
			}
			ok = serverAnswers(client, w.server)
			up[w.server] = ok
		}
		if !ok {
			continue
		}
		c.mu.Lock()
		if m := c.models[w.name]; m != nil && m.Status == "failed" && m.WaitNet {
			m.netTries++
			log.Printf("model %s: its server can be reached again, so it goes on", w.name)
			c.startModelWorkLocked(m)
		}
		c.mu.Unlock()
	}
}

// serverAnswers reports whether anything answers at an address; what it answers does not matter.
func serverAnswers(client *http.Client, u string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "HEAD", u, nil)
	if err != nil {
		return false
	}
	req.Header.Set("User-Agent", "outpost/"+Version)
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	resp.Body.Close()
	return true
}

// lateNote is a notification that waits for one of its places to be reachable.
type lateNote struct {
	ch string
	n  Notification
}

func (n *notifier) keepLate(ch string, note Notification) {
	note.actLabel, note.actURL = "", "" // a secret link that ends soon, checked against the address of now, not of then
	n.mu.Lock()
	defer n.mu.Unlock()
	n.late = append(n.late, lateNote{ch, note})
	if len(n.late) > lateNotesMax {
		n.late = slices.Clone(n.late[len(n.late)-lateNotesMax:])
	}
}

// sendLateNotes sends what waits, oldest first, and stops at the first one of a place that still cannot be reached.
func (c *Controller) sendLateNotes(now time.Time) {
	c.nt.mu.Lock()
	list := c.nt.late
	c.nt.late = nil
	c.nt.mu.Unlock()
	if len(list) == 0 {
		return
	}
	c.mu.Lock()
	ns := c.settings.Notify
	c.mu.Unlock()
	token, _ := c.decrypt(ns.NtfyTokenEnc)
	down := map[string]bool{}
	var keep []lateNote
	for _, l := range list {
		if now.Sub(l.n.Time) > lateNoteAge || !ns.eventOn(l.n.Event) {
			continue
		}
		if l.n.TaskID != "" { // deleted while this list was being sent, out of forgetNotices' reach
			if _, ok := c.ownerOfItem("task", l.n.TaskID); !ok {
				continue
			}
		}
		if down[l.ch] {
			keep = append(keep, l)
			continue
		}
		n := l.n
		n.Message = sentence(n.Message) + " (Sent late: this was at " + n.Time.Format("Jan 2, 15:04") + ", when there was no connection.)"
		_, err := c.sendTo(l.ch, ns, token, n)
		if netguard.NeverSent(err) {
			down[l.ch] = true
			keep = append(keep, l)
		} else if err != nil {
			log.Printf("notification %q was not sent; check the address under Settings → Display and alerts: %v", n.Event, explainErr(err))
		}
	}
	c.nt.mu.Lock()
	c.nt.late = append(keep, c.nt.late...) // new ones may have come meanwhile
	c.nt.mu.Unlock()
}
