package main

// Prompt cache reuse for chat. llama-server keeps the processed start of the
// last prompt on a slot and skips it when the next request begins with the
// same text, so a follow-up answers sooner if it goes to the node that
// answered before. That is only ever a speed-up: the controller holds the
// whole chat and any node can rebuild the prompt from it, so everything here
// is a preference that gives way to availability, never a requirement.

import (
	"context"
	"slices"
	"strings"
	"time"
)

// chatAff is where a chat was last answered.
type chatAff struct {
	node, model string
	prompt      int // tokens in that prompt: a short chat gains little from waiting
}

var (
	chatAffinityWait   = 6 * time.Second // how long a follow-up waits for a busy preferred node
	chatAffinityMinTok = 1000            // below this prompt size it never waits
	nodeGoneGrace      = 8 * time.Second // offline this long mid-answer: give up on that node
	nodeGoneTick       = time.Second
)

const chatNodeRetries = 2 // other nodes tried when one drops out mid-answer

func (c *Controller) noteChatNode(chatID, node, model string, prompt int) {
	if ch := c.getChat(chatID); ch != nil {
		ch.mu.Lock()
		ch.aff = chatAff{node, model, prompt}
		ch.mu.Unlock()
	}
}

// chatNeedKey carries what the message being answered needs (chatSwitch) to the choice of its node.
type chatNeedKey struct{}

// needSuits is the test for a node whose loaded model suits the need of the message that ctx answers, on top of want.
// nil when any model will do.
func (c *Controller) needSuits(ctx context.Context, want func(string) bool) func(string) bool {
	need, _ := ctx.Value(chatNeedKey{}).(string)
	if need == "" || need == needGeneral {
		return nil
	}
	c.mu.Lock()
	cfg := c.roleCfgLocked(needRole(need))
	c.mu.Unlock()
	return func(id string) bool {
		if want != nil && !want(id) {
			return false
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		m := c.chatNodeModelLocked(id)
		return c.pickedForNeedLocked(cfg, need, m) && !(need == needVision && c.noPicturesLocked(id, m))
	}
}

// pickedForNeedLocked is servesNeedLocked for the choice between nodes. A model that the catalog does not know passes
// there as a coding model, which only means that none is loaded for the message; it must not win here over a bigger
// general model. What chatSwitch loads for a coding message always passes: a coding model of the catalog, or the role's
// chosen model or a fallback. c.mu must be held.
func (c *Controller) pickedForNeedLocked(cfg RoleCfg, need, loaded string) bool {
	if need != needCoding {
		return c.servesNeedLocked(cfg, need, loaded)
	}
	if loaded == "" || isAuxName(loaded) {
		return false
	}
	ce := catalogEntry(loaded)
	return ce != nil && ce.Coding || cfg.Model == loaded || slices.Contains(cfg.Fallbacks, loaded)
}

// acquireChatNode is acquireNodeWhere that first tries the nodes whose model suits the message, and of
// those the node that answered this chat last (only for Auto or a model choice, never over a pinned node).
// A slow node gives way in all of it to a much faster one that is free (chat_faster.go).
func (c *Controller) acquireChatNode(ctx context.Context, chatID, pref string, want func(string) bool, noneErr error, wait time.Duration) (string, error) {
	spot := c.line.join(lineUser(ctx))
	defer c.leaveLine(spot)
	var order func([]string) []string
	if pref == "" || pref == "auto" || strings.HasPrefix(pref, chatModelPref) {
		need, _ := ctx.Value(chatNeedKey{}).(string)
		var aff chatAff
		if ch := c.getChat(chatID); ch != nil {
			ch.mu.Lock()
			aff = ch.aff
			ch.mu.Unlock()
		}
		order = func(ids []string) []string { return c.fastFirst(need, aff, ids) }
		nodes := c.autoWant(pref, want)
		among := nodes // the nodes a slow one may give way to
		if m, ok := strings.CutPrefix(pref, chatModelPref); ok {
			among = func(id string) bool { return c.chatNodeModel(id) == m && (want == nil || want(id)) }
		}
		keep := func(id string) bool { return !c.givesWay(need, id, aff, among) }
		by := time.Now().Add(chatAffinityWait) // one short wait for all of it
		if suits := c.needSuits(ctx, nodes); suits != nil {
			if id, ok := c.trySuited(ctx, spot, pref, aff, suits, keep, order, by); ok {
				return id, nil
			}
		}
		if id, ok := c.tryAffinity(ctx, spot, pref, aff, nodes, keep, by); ok {
			return id, nil
		}
	}
	return c.acquireInLine(ctx, spot, pref, want, noneErr, wait, order)
}

// trySuited reserves a ready node that passes suits, the chat's last one first. While all of them are busy it waits
// until by; with none ready, or one giving way to a much faster free node and no other free, it gives up at once, and
// any node may answer.
func (c *Controller) trySuited(ctx context.Context, spot *lineSpot, pref string, aff chatAff, suits, keep func(string) bool, order func([]string) []string, by time.Time) (string, bool) {
	if id, ok := c.tryAffinity(ctx, spot, pref, aff, suits, keep, by); ok {
		return id, true
	}
	for {
		woke := c.nodeWake.wait()
		ids := slices.DeleteFunc(c.workerNodes(), func(id string) bool { return !suits(id) })
		n := len(ids)
		ids = slices.DeleteFunc(ids, func(id string) bool { return !keep(id) })
		gaveWay := len(ids) < n
		if len(ids) == 0 {
			return "", false
		}
		ids = order(ids)
		c.wantNodes(spot, ids)
		for _, id := range ids {
			if c.takeSlot(spot, id) {
				return id, true
			}
		}
		// A slow node here is free to answer only for a faster one outside this list: do not wait for a busy one instead.
		if gaveWay || !time.Now().Before(by) {
			return "", false
		}
		select {
		case <-ctx.Done():
			return "", false
		case <-woke:
		case <-time.After(250 * time.Millisecond):
		}
	}
}

// tryAffinity reserves the chat's last node if it is ready with the same
// model loaded, waiting until by when it is busy and the prompt is big. keep
// says no when a much faster node is free.
func (c *Controller) tryAffinity(ctx context.Context, spot *lineSpot, pref string, aff chatAff, want, keep func(string) bool, by time.Time) (string, bool) {
	if aff.node == "" || (want != nil && !want(aff.node)) {
		return "", false
	}
	if m, ok := strings.CutPrefix(pref, chatModelPref); ok && m != aff.model {
		return "", false
	}
	deadline := time.Now()
	if aff.prompt >= chatAffinityMinTok {
		deadline = by
	}
	for {
		woke := c.nodeWake.wait() // the chat's node finishing its call wakes this at once (releaseNode)
		if !c.affinityReady(aff) || !keep(aff.node) {
			return "", false
		}
		c.line.want(spot, []string{aff.node})
		if c.takeSlot(spot, aff.node) {
			return aff.node, true
		}
		if !time.Now().Before(deadline) {
			return "", false
		}
		select {
		case <-ctx.Done():
			return "", false
		case <-woke:
		case <-time.After(250 * time.Millisecond):
		}
	}
}

// affinityReady: the node is connected, ready, and still has that model.
func (c *Controller) affinityReady(a chatAff) bool {
	for _, id := range c.workerNodes() {
		if id != a.node {
			continue
		}
		c.mu.Lock()
		hb := c.peekLiveLocked(id).hb
		ok := hb != nil && hb.LoadedModel == a.model
		c.mu.Unlock()
		return ok
	}
	return false
}

// runChatJob runs one chat call on a node and stops waiting for it once the
// node has been offline for nodeGoneGrace, so a dropped node costs seconds
// instead of the minute the job sweeper needs to declare its job lost.
func (c *Controller) runChatJob(ctx context.Context, node, name string, spec InferenceSpec, live *liveHandle) (*InferenceOutput, error) {
	ictx, cancel := context.WithCancel(ctx)
	defer cancel()
	gone := make(chan struct{})
	go c.watchNodeGone(ictx, node, func() { close(gone); cancel() })
	out, err := fitWhenFull(spec, func(spec InferenceSpec) (*InferenceOutput, error) {
		return c.runInferenceJobLive(ictx, node, spec, "Chat", chatTimeout, live)
	})
	select {
	case <-gone:
		if ctx.Err() == nil {
			return nil, errf("lost", true, "%s went offline while answering", name)
		}
	default:
	}
	return out, err
}

// nodeGoneTimes are the grace and the check interval for watchNodeGone. A test
// shortens them on its own controller (c.nodeGone); package variables here were
// written by one test while another test's watcher was still reading them.
func (c *Controller) nodeGoneTimes() (grace, tick time.Duration) {
	grace, tick = nodeGoneGrace, nodeGoneTick
	if c.nodeGone[0] > 0 {
		grace = c.nodeGone[0]
	}
	if c.nodeGone[1] > 0 {
		tick = c.nodeGone[1]
	}
	return
}

// watchNodeGone calls gone once the node has had no connection for nodeGoneGrace.
func (c *Controller) watchNodeGone(ctx context.Context, node string, gone func()) {
	var since time.Time
	grace, tick := c.nodeGoneTimes()
	t := time.NewTicker(tick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			c.mu.Lock()
			up := c.peekLiveLocked(node).conn != nil
			c.mu.Unlock()
			switch {
			case up:
				since = time.Time{}
			case since.IsZero():
				since = now
			case now.Sub(since) >= grace:
				gone()
				return
			}
		}
	}
}
