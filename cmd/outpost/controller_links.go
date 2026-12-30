package main

// Link test between nodes: how fast and how far apart two nodes are over the file-sharing
// port (transfer.MeasureLink). The controller puts a one-minute grant on the far node, asks the
// near node to download from it, and keeps the numbers in memory (a day at most). They feed the
// pool preview in the Load dialog and the links table of Check cluster. Read-only: nothing is
// stored on a node, and a test never runs while a pooled model loads, runs, or is being lent.

import (
	"encoding/json"
	"fmt"
	"maps"
	"net"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	linkTestBytes = 32 << 20
	linkMaxPairs  = 45
	linkFreshFor  = 24 * time.Hour
	linkGrantTTL  = 60
)

// LinkRec is one measured direction: From downloaded from To.
type LinkRec struct {
	From     string    `json:"from"`
	To       string    `json:"to"`
	FromName string    `json:"from_name"`
	ToName   string    `json:"to_name"`
	RTTMs    float64   `json:"rtt_ms,omitempty"`
	Mbps     float64   `json:"mbps,omitempty"`
	Error    string    `json:"error,omitempty"`
	At       time.Time `json:"at"`
}

type linkBook struct {
	mu      sync.Mutex
	recs    map[string]*LinkRec
	running bool
}

type linkPair struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// linkBlockedLocked says why a node cannot take part in a link test now ("" if it can).
func (c *Controller) linkBlockedLocked(id string) string {
	n := c.nodes[id]
	hb := c.peekLiveLocked(id).hb
	switch {
	case n == nil:
		return "no longer in the cluster"
	case c.peekLiveLocked(id).conn == nil || hb == nil:
		return "offline"
	case n.Hello == nil || n.Hello.Peer == nil || n.Hello.Peer.Port == 0 || n.Hello.Peer.Fingerprint == "":
		return "not sharing files"
	case !c.nodeHasLocked(id, "link.test"):
		return "runs an older Outpost"
	case len(n.Pool) > 0 || c.lendingToLocked(id) != "" || c.pipelines[id] != nil:
		return "busy with a pooled model"
	}
	if o := c.peekLiveLocked(id).op; o != nil && time.Since(o.Updated) < 10*time.Minute && (o.Op == "model.push" || o.Op == "model.fetch" || o.Op == "rpc") && !finalOpState(o.State) {
		return "copying or lending a model"
	}
	return ""
}

func finalOpState(s string) bool { return s == "done" || s == "ready" || s == "failed" }

// testLink measures one direction and records it.
func (c *Controller) testLink(from, to string) *LinkRec {
	c.mu.Lock()
	rec := &LinkRec{From: from, To: to, At: time.Now()}
	if n := c.nodes[from]; n != nil {
		rec.FromName = displayName(n)
	}
	if n := c.nodes[to]; n != nil {
		rec.ToName = displayName(n)
	}
	var addr, fp string
	var toConn *nodeConn
	switch {
	case from == to:
		rec.Error = "same node"
	case c.linkBlockedLocked(from) != "":
		rec.Error = rec.FromName + " is " + c.linkBlockedLocked(from)
	case c.linkBlockedLocked(to) != "":
		rec.Error = rec.ToName + " is " + c.linkBlockedLocked(to)
	default:
		toConn = c.peekLiveLocked(to).conn
		hello := c.nodes[to].Hello
		addr = net.JoinHostPort(hostOf(toConn.addr), fmt.Sprint(hello.Peer.Port))
		fp = hello.Peer.Fingerprint
	}
	c.mu.Unlock()
	if rec.Error == "" {
		token := randHex(16)
		if err := toConn.send("peer.grant", PeerGrant{Token: token, TTLSeconds: linkGrantTTL}); err != nil {
			rec.Error = explainErr(err)
		} else {
			var res struct {
				RTTMs float64 `json:"rtt_ms"`
				Mbps  float64 `json:"mbps"`
			}
			args := LinkTestArgs{Addr: addr, Fingerprint: fp, Token: token, Bytes: linkTestBytes}
			err = c.ask(from, "link.test", args, 40*time.Second, &res)
			if err != nil && strings.Contains(err.Error(), "401") { // the grant had not arrived yet
				time.Sleep(500 * time.Millisecond)
				err = c.ask(from, "link.test", args, 40*time.Second, &res)
			}
			if err != nil {
				rec.Error = shortErr(err)
			} else {
				rec.RTTMs, rec.Mbps = res.RTTMs, res.Mbps
			}
			_ = toConn.send("peer.grant", PeerGrant{Token: token, TTLSeconds: 0}) // revoke at once
		}
	}
	c.links.mu.Lock()
	if c.links.recs == nil {
		c.links.recs = map[string]*LinkRec{}
	}
	maps.DeleteFunc(c.links.recs, func(_ string, old *LinkRec) bool { return time.Since(old.At) >= linkFreshFor }) // no longer shown
	c.links.recs[from+"|"+to] = rec
	c.links.mu.Unlock()
	return rec
}

// allLinkPairs lists every online pair once (the first id downloads from the second), up to linkMaxPairs.
func (c *Controller) allLinkPairs() []linkPair {
	c.mu.Lock()
	var ids []string
	for id, lv := range c.lives {
		if lv.conn == nil {
			continue
		}
		if c.linkBlockedLocked(id) == "" {
			ids = append(ids, id)
		}
	}
	c.mu.Unlock()
	sort.Strings(ids)
	var out []linkPair
	for i := range ids {
		for j := i + 1; j < len(ids) && len(out) < linkMaxPairs; j++ {
			out = append(out, linkPair{ids[i], ids[j]})
		}
	}
	return out
}

func (c *Controller) handleLinkTest(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Pairs []linkPair `json:"pairs"`
	}
	_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBody)).Decode(&req)
	if len(req.Pairs) == 0 {
		req.Pairs = c.allLinkPairs()
	}
	if len(req.Pairs) > linkMaxPairs {
		writeJSON(w, 400, map[string]string{"error": fmt.Sprintf("at most %d pairs at once", linkMaxPairs)})
		return
	}
	if len(req.Pairs) == 0 {
		writeJSON(w, 409, map[string]string{"error": "Need at least two online nodes that share files."})
		return
	}
	c.mu.Lock()
	unknown := slices.ContainsFunc(req.Pairs, func(p linkPair) bool { return c.nodes[p.From] == nil || c.nodes[p.To] == nil })
	c.mu.Unlock()
	if unknown {
		writeJSON(w, 404, map[string]string{"error": gone("node")})
		return
	}
	c.links.mu.Lock()
	if c.links.running {
		c.links.mu.Unlock()
		writeJSON(w, 409, map[string]string{"error": "A link test is already running: wait for it to finish."})
		return
	}
	c.links.running = true
	c.links.mu.Unlock()
	go func() {
		defer func() {
			if p := recover(); p != nil { // running after a fault (crash.go)
				defer crashAfterCleanup("handleLinkTest", p)()
			}

			c.links.mu.Lock()
			c.links.running = false
			c.links.mu.Unlock()
		}()
		for _, p := range req.Pairs { // one at a time: two tests would share the same wire
			c.testLink(p.From, p.To)
		}
	}()
	writeJSON(w, 202, map[string]any{"ok": true, "pairs": len(req.Pairs)})
}

func (c *Controller) handleGetLinks(w http.ResponseWriter, r *http.Request) {
	c.links.mu.Lock()
	out := make([]LinkRec, 0, len(c.links.recs))
	for _, l := range c.links.recs {
		if time.Since(l.At) < linkFreshFor {
			out = append(out, *l)
		}
	}
	running := c.links.running
	c.links.mu.Unlock()
	sort.Slice(out, func(i, j int) bool {
		if out[i].FromName != out[j].FromName {
			return out[i].FromName < out[j].FromName
		}
		return out[i].ToName < out[j].ToName
	})
	writeJSON(w, 200, map[string]any{"links": out, "running": running})
}
