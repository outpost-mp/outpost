package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"outpost/internal/netguard"
)

// Notifications: a few events (question, plan ready, task done or failed,
// spending cap pause, node offline for 5 minutes) go to ntfy and/or a webhook,
// and are kept in a short in-memory list the browser polls to show desktop
// notifications. A notification links to its task or to the page it is about, once the web address is known.

// NotifySettings is stored inside Settings. An event missing from Events is on.
type NotifySettings struct {
	Browser      bool            `json:"browser,omitempty"`
	NtfyURL      string          `json:"ntfy_url,omitempty"`    // topic URL, e.g. https://ntfy.sh/my-topic
	DigestHour   int             `json:"digest_hour,omitempty"` // hour (controller time) of the morning summary; 0 = 8, 24 = midnight
	NtfyTokenEnc string          `json:"ntfy_token_enc,omitempty"`
	WebhookURL   string          `json:"webhook_url,omitempty"`
	PublicURL    string          `json:"public_url,omitempty"`    // base of the links; empty = the address the browser used
	HeartbeatURL string          `json:"heartbeat_url,omitempty"` // requested every 5 minutes so an outside monitor notices a dead controller (heartbeat.go)
	Events       map[string]bool `json:"events,omitempty"`
	// Actions adds an Approve or Answer button to the ntfy message for a waiting plan or question: a single-use
	// link that works without a sign-in (notify_actions.go). Off until ticked, because the link passes through
	// the ntfy server.
	Actions bool `json:"actions,omitempty"`
}

var notifyEvents = []struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}{
	{"question", "A question for you"},
	{"plan", "A plan is ready to approve"},
	{"done", "A task finished"},
	{"failed", "A task or thread failed"},
	{"cap", "A task paused (spending cap, or Claude unavailable)"},
	{"stalled", "A task has made no progress for 15 minutes"},
	{"node_offline", "A node has been offline for 5 minutes"},
	{"backup_failed", "A nightly backup failed its check"},
	{"disk_low", "The controller's disk is nearly full"},
	{"update_failed", "A node update or rollback failed"},
	{"model_failed", "A model download or load failed"},
	{"digest", "Morning summary of what finished overnight"},
	{"weekly", "Weekly report on Mondays (tasks, cost, busiest nodes, disk)"},
}

func (n NotifySettings) digestHour() int {
	switch {
	case n.DigestHour == 24:
		return 0 // midnight
	case n.DigestHour <= 0 || n.DigestHour > 23:
		return 8
	}
	return n.DigestHour
}

// offByDefault lists events that stay off until ticked.
var offByDefault = map[string]bool{"digest": true, "weekly": true}

// eventPage is where a notification without a task links to.
var eventPage = map[string]string{"disk_low": "settings", "backup_failed": "settings", "update_failed": "updates", "model_failed": "models", "digest": "tasks", "weekly": "tasks"}

const nodeOfflineAfter = 5 * time.Minute

func (n NotifySettings) eventOn(id string) bool {
	on, ok := n.Events[id]
	if !ok {
		return !offByDefault[id]
	}
	return on
}

// Notification is one sent event, as the browser sees it.
type Notification struct {
	ID      int       `json:"id"`
	Event   string    `json:"event"`
	Title   string    `json:"title"`
	Message string    `json:"message"`
	TaskID  string    `json:"task_id,omitempty"`
	Owner   string    `json:"-"` // whose task it is; cluster events (empty) go to admins only
	URL     string    `json:"url"`
	Time    time.Time `json:"time"`
	// actLabel and actURL are the ntfy button of a waiting plan or question (notify_actions.go). They are
	// unexported on purpose: the link is a secret, so it never reaches the browser list or the webhook.
	actLabel, actURL string
}

type notifier struct {
	mu       sync.Mutex
	seq      int
	recent   []Notification
	host     string // address the browser last used, for links
	offlined map[string]bool
	client   *http.Client

	late []lateNote // could not be sent for want of a connection (net_retry.go)

	actMu    sync.Mutex // acts and actFails (notify_actions.go); never held while taking c.mu, n.mu or a task lock
	acts     map[string]*actLink
	actFails map[string][]time.Time
}

func (n *notifier) httpClient() *http.Client {
	if n.client != nil {
		return n.client
	}
	return &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if r.Method != via[0].Method {
			// After a 301 or 302 a POST goes on as a GET without its text. The start page of an ntfy server answers that
			// with 200, and the message counted as sent. The usual cause is http:// typed for a server that moved to https://.
			return http.ErrUseLastResponse
		}
		if len(via) >= 10 {
			return errors.New("the address redirects in a circle")
		}
		return nil
	}}
}

// noticeMax is how much of a message goes out: Discord refuses more than 2,000 characters, ntfy more than 4,096 bytes, and
// the title and the link need room too.
const noticeMax = 1500

// forgetNotices drops what the browser list and the notifications that wait for a connection still hold about a task that was deleted: its title is in each of them.
func (c *Controller) forgetNotices(taskID string) {
	c.nt.mu.Lock()
	defer c.nt.mu.Unlock()
	c.nt.recent = slices.DeleteFunc(c.nt.recent, func(n Notification) bool { return n.TaskID == taskID })
	c.nt.late = slices.DeleteFunc(c.nt.late, func(l lateNote) bool { return l.n.TaskID == taskID })
	c.msgForgetTask(taskID)
}

// notifyTask sends an event about a task. t.mu must not be held; any other lock may be.
func (c *Controller) notifyTask(t *Task, event, message string) {
	if event == "question" {
		go func() {
			if !c.answerTaskKnown(t) { // else nothing waits for the person
				go c.threadTaskNeeds(t)
				c.tellTask(t, event, message)
			}
		}()
		return
	}
	if event == "cap" {
		go c.pauseToChat(t)
	}
	if event == "plan" {
		go c.threadTaskNeeds(t)
	}
	c.tellTask(t, event, message)
}

func (c *Controller) tellTask(t *Task, event, message string) {
	t.mu.Lock()
	id, title := t.ID, t.Title
	t.mu.Unlock()
	if strings.TrimSpace(title) == "" {
		title = "Task"
	}
	go c.deliverTaskNotice(event, title, message, id)
}

// deliverTaskNotice is deliverNotification for a task that may have been deleted since the notice was made: then
// nothing is delivered, or the title would come back in the admin's list and could go out to a phone.
func (c *Controller) deliverTaskNotice(event, title, message, taskID string) {
	if _, ok := c.ownerOfItem("task", taskID); ok {
		c.deliverNotification(event, title, message, taskID)
	}
}

// notifyNodeOffline says a node is gone and, when known, what was seen as it went (nodeWhy.lastDrop).
func (c *Controller) notifyNodeOffline(name, why string) {
	msg := fmt.Sprintf("%s has been offline for 5 minutes.", name)
	if why != "" {
		msg += " " + why + "."
	}
	go c.deliverNotification("node_offline", "Node offline", msg, "")
}

func (c *Controller) deliverNotification(event, title, message, taskID string) {
	owner := ""
	if taskID != "" {
		owner, _ = c.ownerOfItem("task", taskID)
	}
	c.deliverNotificationTo(owner, event, title, message, taskID)
}

// deliverNotificationTo is deliverNotification for something that belongs to one person ("" = the admin) and
// has no task yet, such as a saved task that did not start.
func (c *Controller) deliverNotificationTo(owner, event, title, message, taskID string) {
	c.deliverNotificationAt(owner, event, title, message, taskID, "")
}

// deliverNotificationAt is deliverNotificationTo with the page the notification opens when it has no task.
func (c *Controller) deliverNotificationAt(owner, event, title, message, taskID, page string) {
	title = clipRunes(title, 200)
	if short := clipBytes(message, noticeMax); short != message {
		message = strings.TrimSpace(short) + " …"
	}
	c.mu.Lock()
	ns := c.settings.Notify
	enc := ns.NtfyTokenEnc
	c.mu.Unlock()
	if !ns.eventOn(event) {
		return
	}
	token, _ := c.decrypt(enc)
	c.nt.mu.Lock()
	base := strings.TrimRight(strings.TrimSpace(ns.PublicURL), "/")
	if base == "" && c.nt.host != "" {
		base = "https://" + c.nt.host
	}
	link := base + "/#/nodes"
	if p := firstNonEmpty(page, eventPage[event]); p != "" {
		link = base + "/#/" + p
	}
	if taskID != "" {
		link = base + "/#/tasks/" + taskID
	}
	if base == "" {
		link = ""
	}
	c.nt.seq++
	n := Notification{ID: c.nt.seq, Event: event, Title: title, Message: message, TaskID: taskID, Owner: owner, URL: link, Time: time.Now()}
	c.nt.recent = append(c.nt.recent, n)
	if len(c.nt.recent) > 50 {
		c.nt.recent = c.nt.recent[len(c.nt.recent)-50:]
	}
	c.nt.mu.Unlock()
	go c.msgAlert(owner, event, title, message, taskID, page)
	if !owns(adminID, owner) {
		return // the ntfy topic and webhook are the admin's: another person's tasks only reach their own browser
	}
	if pub := strings.TrimRight(strings.TrimSpace(ns.PublicURL), "/"); ns.Actions && taskID != "" && actAddressesOK(ns.NtfyURL, pub) {
		if label, path := c.mintAct(taskID, event); path != "" {
			n.actLabel, n.actURL = label, pub+path // on this copy only: the list the browser reads never has it
		}
	}
	for ch, err := range c.sendEach(ns, token, n) {
		if netguard.NeverSent(err) { // after a time-out it may have arrived
			log.Printf("notification %q could not be sent; it is sent once %s can be reached again: %v", event, ch, explainErr(err))
			c.nt.keepLate(ch, n)
			continue
		}
		log.Printf("notification %q was not sent; check the address under Settings → Display and alerts: %v", event, explainErr(fmt.Errorf("%s: %w", ch, err)))
	}
}

// sendChannels posts to ntfy and the webhook, returning the first error.
func (c *Controller) sendChannels(ns NotifySettings, ntfyToken string, n Notification) error {
	errs := c.sendEach(ns, ntfyToken, n)
	for _, ch := range []string{chanNtfy, chanWebhook} {
		if err := errs[ch]; err != nil {
			return fmt.Errorf("%s: %w", ch, err)
		}
	}
	return nil
}

// The places a notification is sent to, besides the browser.
const (
	chanNtfy    = "ntfy"
	chanWebhook = "webhook"
)

// sendEach posts to every address that is set and returns the errors by place.
func (c *Controller) sendEach(ns NotifySettings, ntfyToken string, n Notification) map[string]error {
	errs := map[string]error{}
	for _, ch := range []string{chanNtfy, chanWebhook} {
		if _, err := c.sendTo(ch, ns, ntfyToken, n); err != nil {
			errs[ch] = err
		}
	}
	return errs
}

// sendTo posts to one place; set says whether it has an address.
func (c *Controller) sendTo(ch string, ns NotifySettings, ntfyToken string, n Notification) (set bool, err error) {
	if ch == chanNtfy {
		if u := strings.TrimSpace(ns.NtfyURL); u != "" {
			return true, c.sendNtfy(u, ntfyToken, n)
		}
	} else if u := strings.TrimSpace(ns.WebhookURL); u != "" {
		return true, c.sendWebhook(u, n)
	}
	return false, nil
}

func (c *Controller) post(u, token string, body any) error {
	b, _ := json.Marshal(body)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "POST", u, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := c.nt.httpClient().Do(req)
	if err != nil {
		return hideAddr(err) // the address is the secret of a webhook or a topic: it stays out of the log and the answer
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("%s", httpSays(resp.StatusCode))
	}
	return nil
}

// sendNtfy uses ntfy's JSON publishing (POST to the server root with the topic
// in the body) so titles and messages can contain any characters.
func (c *Controller) sendNtfy(topicURL, token string, n Notification) error {
	u, err := url.Parse(topicURL)
	if err != nil || u.Host == "" {
		return fmt.Errorf("bad topic address: it should look like https://ntfy.sh/my-topic")
	}
	topic := strings.Trim(u.Path, "/")
	prefix := ""
	if i := strings.LastIndex(topic, "/"); i >= 0 { // server hosted under a sub-path
		prefix, topic = "/"+topic[:i], topic[i+1:]
	}
	if topic == "" {
		return fmt.Errorf("topic URL has no topic, e.g. https://ntfy.sh/my-topic")
	}
	root := *u
	root.Path, root.RawQuery = prefix+"/", ""
	body := map[string]any{"topic": topic, "title": n.Title, "message": n.Message, "tags": []string{"outpost"}}
	if n.URL != "" {
		body["click"] = n.URL
	}
	if n.actURL != "" {
		// "view" opens the confirm page in the phone's browser. ntfy's background "http" action is not used:
		// it fails against a self-signed certificate and would act without showing what is approved.
		body["actions"] = []map[string]any{
			{"action": "view", "label": n.actLabel, "url": n.actURL, "clear": true},
			{"action": "view", "label": "Open", "url": n.URL},
		}
	}
	if n.Event == "failed" || n.Event == "node_offline" {
		body["priority"] = 4
	}
	return c.post(root.String(), token, body)
}

// sendWebhook posts JSON. "content" and "text" carry the same message so
// Discord and Slack style endpoints accept it as is.
func (c *Controller) sendWebhook(u string, n Notification) error {
	text := n.Title + ": " + n.Message
	if n.URL != "" {
		text += " " + n.URL
	}
	return c.post(u, "", map[string]any{
		"event": n.Event, "title": n.Title, "message": n.Message, "task_id": n.TaskID,
		"url": n.URL, "time": n.Time.Format(time.RFC3339), "content": text, "text": text,
	})
}

// handleNotifications returns notifications newer than ?since=ID. The first
// call (no since) returns none, only the current position, so a freshly opened
// tab does not replay history. It also remembers the address for links, from an admin's request only.
func (c *Controller) handleNotifications(w http.ResponseWriter, r *http.Request) {
	// Only an admin's request sets the address: the links built from it go to the admin's ntfy topic and
	// webhook, so another person's Host header must not choose where those lead.
	admin := c.me(r).isAdmin()
	c.nt.mu.Lock()
	if r.Host != "" && admin {
		c.nt.host = r.Host
	}
	me := c.me(r).ID
	last := c.nt.lastForLocked(me)
	out := []Notification{}
	if s := r.URL.Query().Get("since"); s != "" {
		since, _ := strconv.Atoi(s)
		for _, n := range c.nt.recent {
			if n.ID > since && owns(me, n.Owner) {
				out = append(out, n)
			}
		}
	}
	c.nt.mu.Unlock()
	writeJSON(w, 200, map[string]any{"last": last, "notifications": out})
}

// lastForLocked is the newest notification of the person's own that is still kept (0 for none): the cluster's
// counter would tell everyone when other people's tasks raise one. nt.mu must be held.
func (nt *notifier) lastForLocked(uid string) int {
	for i := len(nt.recent) - 1; i >= 0; i-- {
		if owns(uid, nt.recent[i].Owner) {
			return nt.recent[i].ID
		}
	}
	return 0
}

func (c *Controller) handleNotifyTest(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	ns := c.settings.Notify
	enc := ns.NtfyTokenEnc
	c.mu.Unlock()
	token, _ := c.decrypt(enc)
	admin := c.me(r).isAdmin()
	c.nt.mu.Lock()
	if r.Host != "" && admin {
		c.nt.host = r.Host
	}
	c.nt.mu.Unlock()
	n := Notification{Event: "test", Title: "Outpost", Message: "Test notification. Notifications are working.", Time: time.Now()}
	if base := strings.TrimRight(strings.TrimSpace(ns.PublicURL), "/"); base != "" {
		n.URL = base + "/"
	} else {
		n.URL = "https://" + r.Host + "/"
	}
	if err := c.sendChannels(ns, token, n); err != nil {
		writeJSON(w, 502, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// sweepOfflineNodes is called from offlineSweeper with c.mu held. A node that
// connected since the controller started and has been gone for 5 minutes
// triggers one notification until it returns.
func (c *Controller) sweepOfflineNodes(now time.Time) {
	for id, lv := range c.lives {
		seen := lv.lastSeen
		if seen.IsZero() {
			continue
		}
		if c.nodes[id] == nil { // removed in the web UI: nothing to report, now or later
			lv.lastSeen = time.Time{}
			continue
		}
		c.nt.mu.Lock()
		if c.nt.offlined == nil {
			c.nt.offlined = map[string]bool{}
		}
		online := c.peekLiveLocked(id).conn != nil
		switch {
		case online:
			if c.nt.offlined[id] { // back after being reported offline: an event trigger may start a saved task
				name := id
				if n := c.nodes[id]; n != nil {
					name = displayName(n)
				}
				c.fireEvent(ctlEvent{Kind: "node_online", Node: id, Text: name + " came back online"})
			}
			delete(c.nt.offlined, id)
		case c.asleepLocked(id): // asleep on purpose (sleep.go); a wake that fails is reported there
		case now.Sub(seen) > nodeOfflineAfter && !c.nt.offlined[id]:
			c.nt.offlined[id] = true
			name := id
			if n := c.nodes[id]; n != nil && n.Name != "" {
				name = n.Name
			}
			why := ""
			if w := c.peekLiveLocked(id).why; w != nil {
				why = w.lastDrop
			}
			c.notifyNodeOffline(name, why)
			c.fireEvent(ctlEvent{Kind: "node_offline", Node: id, Text: name + " went offline"})
		}
		c.nt.mu.Unlock()
	}
}

// notifyView is the settings part the UI needs (the ntfy token is never sent back).
func (c *Controller) notifyView() map[string]any {
	ns := c.settings.Notify
	events := map[string]bool{}
	for _, e := range notifyEvents {
		events[e.ID] = ns.eventOn(e.ID)
	}
	return map[string]any{
		"notify_browser": ns.Browser, "notify_ntfy_url": ns.NtfyURL, "notify_has_ntfy_token": ns.NtfyTokenEnc != "",
		"notify_webhook_url": ns.WebhookURL, "notify_public_url": ns.PublicURL, "notify_events": events, "notify_actions": ns.Actions,
		"notify_event_list": notifyEvents, "notify_digest_hour": ns.digestHour(),
		"notify_heartbeat_url": ns.HeartbeatURL, "notify_heartbeat": c.heartbeatView(),
	}
}
