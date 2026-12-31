package main

// Messaging apps: a person hears about their tasks, approves plans, answers questions, fetches files, chats and
// starts tasks from an app on their phone (Telegram in messaging_telegram.go). What a message does is in
// messaging_acts.go; this file holds the bots, who is linked, and the routes of the Settings card.
//
// Safety rules kept here:
//   - The controller only connects out. The bot is the owner's own; its token is stored encrypted, is never shown
//     again, and is taken out of every error (it is part of the addresses Telegram uses).
//   - An app account is tied to an Outpost account by a code made in a signed-in browser. The code works once, for
//     msgCodeLife, and the link counts only after the same browser confirms the name that sent it.
//   - The tie is the app's permanent account number, never the user name. Only one-to-one chats are read.
//   - Someone who is not linked gets no answer at all, unless they send a live code.
//   - The account is looked up again for every message, so a switched-off account can do nothing, and every action
//     goes through the same gate and handlers as the web UI (msgCall), or repeats their checks (msgTask).
//   - What was handled is saved before it is acted on: a crash can lose a message, never run it twice.
//   - messenger.mu is a leaf: no other lock is taken while it is held.

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"log"
	"math/big"
	"mime/multipart"
	"net/http"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"outpost/internal/netguard"
)

const (
	msgCodeLife  = 10 * time.Minute
	msgCodeLen   = 10
	msgCodeChars = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789" // no 0, O, 1 or I: people type it
	msgFailMax   = 5                                  // wrong codes from one app account, then it is not listened to for msgFailWait
	msgFailWait  = time.Hour
	msgQueueMax  = 20 // messages of one person that wait for the ones before
	// msgNumbersLast is how long the number of Telegram's last message says anything about the next: six days, as
	// Telegram may start again at a random number after a week without any. Discord's numbers are for good.
	msgNumbersLast = 6 * 24 * time.Hour
)

// msgApps are the apps, in the order the page shows them.
var msgApps = []struct{ ID, Name string }{{"telegram", "Telegram"}, {"discord", "Discord"}}

func msgAppName(id string) string {
	for _, a := range msgApps {
		if a.ID == id {
			return a.Name
		}
	}
	return ""
}

// msgBot is one connected bot, as saved.
type msgBot struct {
	TokenEnc string `json:"token_enc"`
	ID       string `json:"id"`
	Name     string `json:"name"`           // the bot's user name, without @
	Next     int64  `json:"next,omitempty"` // the first message that has not been handled
	// NextAt is when Next was set. After a week without messages Telegram numbers them anew.
	NextAt time.Time `json:"next_at,omitempty"`
}

// msgLink ties one app account to one Outpost account.
type msgLink struct {
	App    string    `json:"app"`
	User   string    `json:"user"`
	Ext    string    `json:"ext"` // the app's own permanent account number
	To     string    `json:"to"`  // where messages to the person go
	Name   string    `json:"name"`
	Handle string    `json:"handle,omitempty"`
	Linked time.Time `json:"linked"`
	Last   time.Time `json:"last,omitempty"`
	Send   string    `json:"send,omitempty"` // what is sent without being asked for (msgSendNeeds and the two below)
	Chat   string    `json:"chat,omitempty"` // the chat that plain messages go to
	Wait   string    `json:"wait,omitempty"` // a chat whose answer is still to be sent
	Left   []string  `json:"left,omitempty"` // chats left with /new whose answer is still to be sent
	// Read is the newest message of this person that nothing older waits behind (Discord, whose chats are read one by
	// one after a break).
	Read int64 `json:"read,omitempty"`
	// Ahead are the messages past Read that were handled already: they are not run again when the chat is read.
	Ahead []int64 `json:"ahead,omitempty"`
}

// What a linked account gets without asking for it. "" in a link is msgSendNeeds. Replies to what the person sends
// always come, and so does everything about a task started in that app (Task.Via).
const (
	msgSendNeeds   = "needs"   // for everything else: what waits for the person, and what went wrong
	msgSendReplies = "replies" // nothing else
	msgSendAll     = "all"     // every event ticked under Notifications
)

// msgGoodNews are the events that need nothing from anybody.
var msgGoodNews = map[string]bool{"done": true, "digest": true, "weekly": true}

// msgWanted reports whether a link with this choice gets an event. here says that the task was started in its app.
func msgWanted(send, event string, here bool) bool {
	switch {
	case here || send == msgSendAll:
		return true
	case send == msgSendReplies:
		return false
	}
	return !msgGoodNews[event]
}

// viaOfChat names the app that waits for this chat's answer, "" when the person wrote it elsewhere.
func (m *messenger) viaOfChat(chat, user string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, l := range m.st.Links {
		if chat != "" && owns(user, l.User) && msgAwaits(*l, chat) {
			return l.App
		}
	}
	return ""
}

func (l *msgLink) key() string { return l.App + "\n" + l.Ext }

type msgState struct {
	Bots  map[string]*msgBot `json:"bots"`
	Links []*msgLink         `json:"links"`
}

// msgCode is a link under way. ext is empty until somebody sent the code.
type msgCode struct {
	app, user, code       string
	exp                   time.Time
	ext, to, name, handle string
}

var msgCodeRe = regexp.MustCompile(`^(?i)[A-Z2-9]{10}$`)

// msgClient is one app's bot. Text it is given may be Markdown (msgOut.MD); addresses in it are never previewed.
type msgClient interface {
	// check tries the token, names the bot and sets it up.
	check(ctx context.Context) (id, name string, err error)
	// run receives messages until ctx ends or something fails. up is called when the app has answered.
	run(ctx context.Context, from int64, up func(), got func(msgIn)) error
	send(ctx context.Context, to string, m msgOut) (id string, err error)
	setButtons(ctx context.Context, to, id string, rows [][]msgBtn) error
	ack(ctx context.Context, in msgIn)
	typing(ctx context.Context, to string)
	sendFile(ctx context.Context, to, name string, r io.Reader, size int64) error
	maxText() int            // longest text of one message, in UTF-16 units
	maxFile(to string) int64 // largest file
}

// msgIn is a message or a pressed button.
type msgIn struct {
	Seq          int64
	Own          int64 // Discord: the message's own number, 0 while older ones of its chat may still be unread
	Ahead        int64 // Discord: the message's own number, while older ones may still be unread
	Seen         bool  // handled before: only its number is noted
	Ext, To      string
	Name, Handle string
	Direct       bool // a one-to-one chat with a person
	Text         string
	Button       string // the pressed button's data
	Ack          string // what ack needs
	Msg          string // the message the button is under, or this message
	ReplyTo      string
	ReplyText    string        // the start of the message replied to
	Missed       bool          // pressed while the bot was not connected, so nobody knows how long ago
	Other        bool          // a picture, a file or something else that is not text
	Age          time.Duration // by the app's own clock
}

// What a client's error may mean, for errors.Is.
var (
	errMsgBlocked = errors.New("the person blocked the bot")
	errMsgSlow    = errors.New("the app wants a pause")
)

type msgBtn struct{ Label, Data, URL string }

type msgOut struct {
	Title string
	Text  string
	MD    bool
	Rows  [][]msgBtn
}

type messenger struct {
	mu     sync.Mutex
	st     msgState
	path   string
	files  *asyncFiles                   // the controller's: writes path, never with mu held, which is taken with c.mu held
	live   map[string]msgClient          // the bot in use now
	stop   map[string]context.CancelFunc // ends its run
	errs   map[string]string             // why the bot cannot be reached
	codes  []*msgCode
	fails  map[string][]time.Time
	focus  map[string]msgFocus
	asks   map[string]*msgAsk
	refs   map[string]msgRef
	refIDs []string // the keys of refs, oldest first
	held   map[string]msgHeld
	late   []msgLate
	retry  map[string]bool // an app's late alerts are tried again in a moment
	runs   int64
	busy   map[string]int64 // long work under way (begin)
	again  map[string]bool  // awaited chats that got another message meanwhile (msgAwait)
	queue  map[string][]func()
	wake   wakeup
	mux    http.Handler // the router behind its gate, for msgCall
	once   sync.Once
}

func (c *Controller) newMsgClient(app, token string) msgClient {
	if app == "discord" {
		return newDiscord(token, func() map[string]dcPlace {
			c.msgr.mu.Lock()
			defer c.msgr.mu.Unlock()
			to := map[string]dcPlace{}
			for _, l := range c.msgr.st.Links {
				if l.App == app {
					to[l.To] = dcPlace{l.Read, slices.Clone(l.Ahead)}
				}
			}
			return to
		})
	}
	return newTelegram(token)
}

// msgAheadMax is how many messages handled ahead of unread ones are remembered.
const msgAheadMax = 50

const msgMaxReply = 16 << 20 // of an app's answer

// msgHTTP follows no redirect: a token is in the address or beside it. It uses the default transport, which local-only
// mode guards.
var msgHTTP = &http.Client{Transport: msgGuard{}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

// msgGuard refuses every request in local-only mode. The default transport refuses new connections only, and a kept one
// would go on being used.
type msgGuard struct{}

func (msgGuard) RoundTrip(r *http.Request) (*http.Response, error) {
	if netguard.On() {
		if r.Body != nil {
			_ = r.Body.Close()
		}
		return nil, errors.New("local-only mode is on")
	}
	return http.DefaultTransport.RoundTrip(r)
}

// msgLocalOnly ends the bots' connections when local-only mode was switched on; msgLoop then says why. c.mu may be held.
func (c *Controller) msgLocalOnly() {
	if !netguard.On() {
		return
	}
	c.msgr.mu.Lock()
	defer c.msgr.mu.Unlock()
	for _, stop := range c.msgr.stop {
		stop()
	}
}

// msgForm is a form with one file, and its length: some servers take no upload of unknown length.
func msgForm(fields map[string]string, file, name string, r io.Reader, size int64) (body io.Reader, ctype string, n int64) {
	var head bytes.Buffer
	mw := multipart.NewWriter(&head)
	for k, v := range fields {
		_ = mw.WriteField(k, v)
	}
	_, _ = mw.CreateFormFile(file, name)
	tail := "\r\n--" + mw.Boundary() + "--\r\n"
	return io.MultiReader(&head, io.LimitReader(r, size), strings.NewReader(tail)), mw.FormDataContentType(), int64(head.Len()) + size + int64(len(tail))
}

func (c *Controller) messagingPath() string { return filepath.Join(c.dataDir, "messaging.json") }

func (c *Controller) loadMessaging() {
	m := &c.msgr
	path := c.messagingPath()
	var st msgState
	_ = c.loadList("the messaging apps", path, "Connect the bots and link the accounts again under Settings → Integrations.", decodeInto(&st))
	st.Links = slices.DeleteFunc(st.Links, func(l *msgLink) bool { return l == nil || msgAppName(l.App) == "" || l.Ext == "" })
	for id, b := range st.Bots {
		if b == nil || msgAppName(id) == "" {
			delete(st.Bots, id)
		}
	}
	m.mu.Lock()
	m.path, m.st, m.files = path, st, &c.files
	m.mu.Unlock()
}

// saveLocked keeps no earlier copy of a removed token or link. Wait for the result once m.mu, and c.mu, are free.
func (m *messenger) saveLocked() *saveResult {
	if m.path == "" {
		return nil
	}
	b, _ := json.MarshalIndent(m.st, "", " ")
	return m.files.write(m.path, b, 0o600, keepNoOld)
}

func (m *messenger) linkOfLocked(app, ext string) *msgLink {
	for _, l := range m.st.Links {
		if l.App == app && l.Ext == ext {
			return l
		}
	}
	return nil
}

func (m *messenger) linkOfUserLocked(app, user string) *msgLink {
	for _, l := range m.st.Links {
		if l.App == app && owns(user, l.User) {
			return l
		}
	}
	return nil
}

// linkNow is a copy of the link as it is now, if it still ties the same two accounts. The client is nil while the bot is
// not connected.
func (m *messenger) linkNow(l msgLink) (msgLink, msgClient, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.linkOfLocked(l.App, l.Ext)
	if now == nil || now.User != l.User {
		return msgLink{}, nil, false
	}
	return *now, m.live[l.App], true
}

// dropLinkLocked ends a link and what is remembered for it.
func (m *messenger) dropLinksLocked(drop func(*msgLink) bool) (gone []msgLink) {
	m.st.Links = slices.DeleteFunc(m.st.Links, func(l *msgLink) bool {
		if !drop(l) {
			return false
		}
		gone = append(gone, *l)
		k := l.key()
		delete(m.focus, k)
		for id := range m.asks {
			if strings.HasPrefix(id, k+"\n") {
				delete(m.asks, id)
			}
		}
		for id, h := range m.held {
			if h.key == k {
				delete(m.held, id)
			}
		}
		m.late = slices.DeleteFunc(m.late, func(n msgLate) bool { return n.link.key() == k })
		return true
	})
	if len(gone) > 0 {
		_ = m.saveLocked()
	}
	return gone
}

// msgForgetUser takes an account's links and codes away, as its sign-ins end: a link made in a browser somebody else
// had got into must not outlive the new password. c.mu may be held.
func (c *Controller) msgForgetUser(uid, why string) {
	m := &c.msgr
	m.mu.Lock()
	m.codes = slices.DeleteFunc(m.codes, func(k *msgCode) bool { return owns(uid, k.user) })
	gone := m.dropLinksLocked(func(l *msgLink) bool { return owns(uid, l.User) })
	m.mu.Unlock()
	c.msgFarewell(gone, why)
}

// msgFarewell tells the people behind ended links, so that nobody is replaced unseen.
func (c *Controller) msgFarewell(gone []msgLink, why string) {
	for _, l := range gone {
		c.msgr.mu.Lock()
		cl := c.msgr.live[l.App]
		c.msgr.mu.Unlock()
		if cl != nil {
			go func() {
				_, _ = cl.send(context.Background(), l.To, msgOut{Text: "This account is no longer linked to Outpost: " + why + ". Nothing more is sent here."})
			}()
		}
	}
}

// ---- the bots ----

func (c *Controller) startMessaging() {
	for _, a := range msgApps {
		go c.msgLoop(a.ID)
	}
}

// msgLoop keeps one app's bot connected for as long as it has a token.
func (c *Controller) msgLoop(app string) {
	m := &c.msgr
	wait := 5 * time.Second
	for {
		woke := m.wake.wait()
		m.mu.Lock()
		var enc string
		var next int64
		if b := m.st.Bots[app]; b != nil {
			enc = b.TokenEnc
			if app != "telegram" || time.Since(b.NextAt) < msgNumbersLast {
				next = b.Next
			}
		}
		m.mu.Unlock()
		pause := time.Duration(-1) // until woken
		if token, err := c.decrypt(enc); enc != "" && (err != nil || token == "") {
			m.setErr(app, "the saved bot token cannot be read: connect the bot again")
		} else if enc != "" && netguard.On() {
			m.setErr(app, "Local-only mode is on, so "+msgAppName(app)+" is not reached. Turn it off under Settings → Security and tokens to use it.")
			pause = 15 * time.Second
		} else if enc != "" {
			cl := c.newMsgClient(app, token)
			ctx, cancel := context.WithCancel(context.Background())
			m.mu.Lock()
			current := m.st.Bots[app] != nil && m.st.Bots[app].TokenEnc == enc
			if current {
				if m.live == nil {
					m.live, m.stop = map[string]msgClient{}, map[string]context.CancelFunc{}
				}
				m.live[app], m.stop[app] = cl, cancel
			}
			m.mu.Unlock()
			if !current { // replaced or removed in this moment
				cancel()
				continue
			}
			c.msgResume(app)
			err := cl.run(ctx, next, func() {
				wait = 5 * time.Second
				if m.setErr(app, "") {
					log.Printf("%s: connected", msgAppName(app))
				}
				go c.msgSendLate(app) // not in the way of what comes in
			}, func(in msgIn) {
				if netguard.On() { // switched on while a request was waiting
					cancel()
					return
				}
				if ctx.Err() == nil {
					c.msgHandle(app, cl, in)
				}
			})
			stopped := ctx.Err() != nil
			cancel()
			m.mu.Lock()
			if m.live[app] == cl {
				delete(m.live, app)
				delete(m.stop, app)
			}
			m.mu.Unlock()
			if stopped {
				continue
			}
			if m.setErr(app, explainErr(err)) {
				log.Printf("%s: %v", msgAppName(app), explainErr(err))
			}
			pause = wait
			wait = min(wait*2, 2*time.Minute)
		}
		var after <-chan time.Time
		if pause >= 0 {
			after = time.After(pause)
		}
		select {
		case <-woke:
		case <-after:
		}
	}
}

// setErr reports whether the state changed.
func (m *messenger) setErr(app, msg string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	was, had := m.errs[app]
	if m.errs == nil {
		m.errs = map[string]string{}
	}
	m.errs[app] = msg
	return !had || was != msg
}

// msgHandle takes one message: whose it is, that it is handled once, then what it asks for.
func (c *Controller) msgHandle(app string, cl msgClient, in msgIn) {
	m := &c.msgr
	m.mu.Lock()
	if m.live[app] != cl { // another bot, or none, took this one's place just now
		m.mu.Unlock()
		return
	}
	if b := m.st.Bots[app]; b != nil && in.Seq > 0 {
		b.Next, b.NextAt = in.Seq+1, time.Now()
	}
	if !in.Direct {
		m.mu.Unlock()
		return
	}
	l := m.linkOfLocked(app, in.Ext)
	if l == nil {
		m.mu.Unlock()
		c.msgClaim(app, cl, in)
		return
	}
	l.Read = max(l.Read, in.Own)
	if in.Ahead > 0 {
		l.Ahead = append(slices.Clone(l.Ahead), in.Ahead)
		l.Ahead = l.Ahead[max(len(l.Ahead)-msgAheadMax, 0):]
	}
	l.Ahead = slices.DeleteFunc(slices.Clone(l.Ahead), func(id int64) bool { return id <= l.Read })
	if in.Seen {
		save := m.saveLocked()
		m.mu.Unlock()
		_ = save.wait()
		return
	}
	link := *l
	m.mu.Unlock()
	u := c.currentUser(link.User)
	if u == nil {
		return // switched off: as if not linked
	}
	m.mu.Lock()
	if l = m.linkOfLocked(app, in.Ext); l == nil || l.User != link.User {
		m.mu.Unlock()
		return
	}
	l.To, l.Name, l.Handle, l.Last = in.To, firstNonEmpty(in.Name, l.Name), in.Handle, time.Now()
	link = *l
	save := m.saveLocked()
	m.mu.Unlock()
	err := save.wait() // before anything is done
	if in.Ack != "" {
		go cl.ack(context.Background(), in) // at once, not after the person's earlier messages
	}
	c.msgEnqueue(link, func(s *msgSess) {
		switch {
		case err != nil: // it could run twice after a crash
			s.say("Outpost cannot save on its disk just now, so nothing was done. Try again later.")
		case in.Button != "" && in.Missed:
			s.say("Outpost was not connected when you pressed that, so nothing was done. Press it again if you still want it.")
		case in.Button != "":
			s.button(in)
		default:
			s.text(in)
		}
	})
}

// msgEnqueue runs one person's messages in order, beside everybody else's: a slow send holds up nobody but them.
func (c *Controller) msgEnqueue(link msgLink, do func(*msgSess)) {
	m := &c.msgr
	k := link.key()
	run := func() {
		now, cl, ok := m.linkNow(link)
		if u := c.currentUser(link.User); ok && cl != nil && u != nil {
			do(&msgSess{c: c, cl: cl, link: now, u: u})
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	q, running := m.queue[k]
	if len(q) >= msgQueueMax {
		log.Printf("%s: a message was dropped: %d of the same person are still waiting", msgAppName(link.App), len(q))
		return
	}
	if m.queue == nil {
		m.queue = map[string][]func(){}
	}
	m.queue[k] = append(q, run)
	if running {
		return
	}
	go func() {
		for {
			m.mu.Lock()
			q := m.queue[k]
			if len(q) == 0 {
				delete(m.queue, k)
				m.mu.Unlock()
				return
			}
			next := q[0]
			m.queue[k] = q[1:]
			m.mu.Unlock()
			next()
		}
	}()
}

// msgClaim is all a stranger can do: send a live code. Anything else gets no answer.
func (c *Controller) msgClaim(app string, cl msgClient, in msgIn) {
	name, code := splitCommand(in.Text)
	if t := strings.TrimSpace(in.Text); app == "discord" && msgCodeRe.MatchString(t) {
		name, code, in.Text = "start", t, "/" // Discord opens its own menu at a "/", so there the code alone will do
	}
	if name != "start" || code == "" || !strings.HasPrefix(strings.TrimSpace(in.Text), "/") {
		return
	}
	m := &c.msgr
	now := time.Now()
	who := app + "\n" + in.Ext
	m.mu.Lock()
	defer m.mu.Unlock()
	fails := slices.DeleteFunc(m.fails[who], func(t time.Time) bool { return now.Sub(t) > msgFailWait })
	if len(fails) >= msgFailMax {
		return
	}
	for _, k := range m.codes {
		if k.app == app && k.ext == "" && now.Before(k.exp) && strings.EqualFold(k.code, code) {
			k.ext, k.to, k.name, k.handle, k.code = in.Ext, in.To, firstNonEmpty(clipRunes(in.Name, 80), "No name"), clipRunes(in.Handle, 80), ""
			delete(m.fails, who)
			go func() {
				if in.Ack != "" {
					in.Text = "/start" // the ack repeats it
					cl.ack(context.Background(), in)
				}
				_, _ = cl.send(context.Background(), in.To, msgOut{Text: "Code received. Now confirm in Outpost that this account is yours."})
			}()
			return
		}
	}
	if len(m.fails) > 10000 { // a flood of accounts cannot grow the list without bound
		m.fails = nil
	}
	if m.fails == nil {
		m.fails = map[string][]time.Time{}
	}
	m.fails[who] = append(fails, now)
}

// ---- routes ----

func (c *Controller) messagingRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/messaging", c.authSession(c.handleMessaging))
	mux.HandleFunc("POST /api/messaging/{app}/bot", c.authSession(c.msgApp(c.handleMsgBot)))
	mux.HandleFunc("POST /api/messaging/{app}/link", c.authSession(c.msgApp(c.handleMsgLink)))
	mux.HandleFunc("POST /api/messaging/{app}/confirm", c.authSession(c.msgApp(c.handleMsgConfirm)))
	mux.HandleFunc("POST /api/messaging/{app}/unlink", c.authSession(c.msgApp(c.handleMsgUnlink)))
	mux.HandleFunc("POST /api/messaging/{app}/send", c.authSession(c.msgApp(c.handleMsgSend)))
	mux.HandleFunc("POST /api/messaging/{app}/test", c.authSession(c.msgApp(c.handleMsgTest)))
}

func (c *Controller) msgApp(h func(http.ResponseWriter, *http.Request, string)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		app := r.PathValue("app")
		if msgAppName(app) == "" {
			writeJSON(w, 404, map[string]string{"error": gone("messaging app")})
			return
		}
		h(w, r, app)
	}
}

type msgLinkView struct {
	User   string    `json:"user"`
	Person string    `json:"person,omitempty"`
	Name   string    `json:"name"`
	Handle string    `json:"handle,omitempty"`
	Linked time.Time `json:"linked"`
	Last   time.Time `json:"last,omitempty"`
	Send   string    `json:"send"`
}

type msgPendingView struct {
	Code   string    `json:"code,omitempty"`
	URL    string    `json:"url,omitempty"`
	Exp    time.Time `json:"expires"`
	Name   string    `json:"name,omitempty"` // who sent the code
	Handle string    `json:"handle,omitempty"`
	Ext    string    `json:"ext,omitempty"` // goes back with the confirmation
}

type msgAppView struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Connected bool            `json:"connected"` // a bot is set up
	Bot       string          `json:"bot,omitempty"`
	Invite    string          `json:"invite,omitempty"` // Discord: adds the bot to a server, so that its people can write to it
	Trying    bool            `json:"trying,omitempty"` // it has not answered yet
	Error     string          `json:"error,omitempty"`
	Me        *msgLinkView    `json:"me,omitempty"`
	Pending   *msgPendingView `json:"pending,omitempty"`
	People    []msgLinkView   `json:"people,omitempty"` // admins only
}

func msgStartURL(app string, bot *msgBot, code string) string {
	if app == "discord" {
		return "https://discord.com/users/" + bot.ID // the bot's profile, with a Message box
	}
	return "https://t.me/" + bot.Name + "?start=" + code
}

func (c *Controller) msgViews(u *User) []msgAppView {
	names := map[string]string{}
	c.mu.Lock()
	for _, x := range c.users {
		names[x.ID] = x.Name
	}
	c.mu.Unlock()
	m := &c.msgr
	now := time.Now()
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []msgAppView
	for _, a := range msgApps {
		v := msgAppView{ID: a.ID, Name: a.Name}
		b := m.st.Bots[a.ID]
		if b != nil {
			_, heard := m.errs[a.ID]
			v.Connected, v.Bot, v.Error, v.Trying = true, b.Name, m.errs[a.ID], !heard
			if a.ID == "discord" {
				v.Invite = "https://discord.com/oauth2/authorize?client_id=" + b.ID + "&scope=bot+applications.commands&permissions=0"
			}
		}
		for _, l := range m.st.Links {
			if l.App != a.ID {
				continue
			}
			lv := msgLinkView{User: l.User, Person: firstNonEmpty(names[ownerID(l.User)], ownerID(l.User)), Name: l.Name, Handle: l.Handle, Linked: l.Linked, Last: l.Last, Send: firstNonEmpty(l.Send, msgSendNeeds)}
			if owns(u.ID, l.User) {
				mine := lv
				v.Me = &mine
			}
			if u.isAdmin() {
				v.People = append(v.People, lv)
			}
		}
		for _, k := range m.codes {
			if b != nil && k.app == a.ID && owns(u.ID, k.user) && now.Before(k.exp) {
				v.Pending = &msgPendingView{Code: k.code, Exp: k.exp, Name: k.name, Handle: k.handle, Ext: k.ext}
				if k.code != "" {
					v.Pending.URL = msgStartURL(a.ID, b, k.code)
				}
			}
		}
		out = append(out, v)
	}
	return out
}

func (c *Controller) handleMessaging(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, map[string]any{"apps": c.msgViews(c.me(r))})
}

// handleMsgBot connects a bot, or with an empty token removes it and every link.
func (c *Controller) handleMsgBot(w http.ResponseWriter, r *http.Request, app string) {
	if !c.me(r).isAdmin() { // the gate says so too
		writeJSON(w, 403, map[string]string{"error": msgAdminOnly})
		return
	}
	var req struct {
		Token string `json:"token"`
	}
	if err := readJSONBody(w, r, &req); err != nil {
		writeJSON(w, 400, map[string]string{"error": msgBadRequest})
		return
	}
	m := &c.msgr
	token := strings.TrimSpace(req.Token)
	var bot *msgBot
	if token != "" {
		id, name, err := c.newMsgClient(app, token).check(r.Context())
		if err != nil {
			writeJSON(w, 502, map[string]string{"error": explainErr(err)})
			return
		}
		enc, err := c.encrypt(token)
		if err != nil {
			writeJSON(w, 500, map[string]string{"error": explainErr(err)})
			return
		}
		bot = &msgBot{TokenEnc: enc, ID: id, Name: name}
	}
	m.mu.Lock()
	was := m.st.Bots[app]
	if m.st.Bots == nil {
		m.st.Bots = map[string]*msgBot{}
	}
	if bot == nil {
		delete(m.st.Bots, app)
	} else {
		if was != nil && was.ID == bot.ID {
			bot.Next, bot.NextAt = was.Next, was.NextAt
		}
		m.st.Bots[app] = bot
	}
	delete(m.errs, app)
	if bot == nil || was != nil && was.ID != bot.ID { // another bot cannot write to these people
		m.codes = slices.DeleteFunc(m.codes, func(k *msgCode) bool { return k.app == app })
		m.dropLinksLocked(func(l *msgLink) bool { return l.App == app })
	}
	_ = m.saveLocked()
	delete(m.live, app)
	if stop := m.stop[app]; stop != nil {
		stop()
	}
	m.mu.Unlock()
	c.messagingSavedNow()
	m.wake.fire()
	if bot == nil {
		c.audit(r, "messaging.disconnect", msgAppName(app))
	} else {
		c.audit(r, "messaging.connect", msgAppName(app)+" @"+bot.Name)
	}
	c.handleMessaging(w, r)
}

func msgNewCode() string {
	b := make([]byte, msgCodeLen)
	for i := range b {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(len(msgCodeChars))))
		if err != nil {
			return ""
		}
		b[i] = msgCodeChars[n.Int64()]
	}
	return string(b)
}

// handleMsgLink makes a new code for the person; an earlier one stops working.
func (c *Controller) handleMsgLink(w http.ResponseWriter, r *http.Request, app string) {
	u, m := c.me(r), &c.msgr
	code := msgNewCode()
	m.mu.Lock()
	ok := m.st.Bots[app] != nil && code != ""
	if ok {
		now := time.Now()
		m.codes = slices.DeleteFunc(m.codes, func(k *msgCode) bool {
			return now.After(k.exp) || k.app == app && owns(u.ID, k.user)
		})
		m.codes = append(m.codes, &msgCode{app: app, user: u.ID, code: code, exp: now.Add(msgCodeLife)})
	}
	m.mu.Unlock()
	if !ok {
		writeJSON(w, 409, map[string]string{"error": "no " + msgAppName(app) + " bot is connected yet: an admin connects one under Settings → Integrations"})
		return
	}
	c.handleMessaging(w, r)
}

// handleMsgConfirm ends linking: the person says whether the account that sent the code is theirs.
func (c *Controller) handleMsgConfirm(w http.ResponseWriter, r *http.Request, app string) {
	var req struct {
		Yes bool   `json:"yes"`
		Ext string `json:"ext"` // the account the page showed
	}
	if err := readJSONBody(w, r, &req); err != nil {
		writeJSON(w, 400, map[string]string{"error": msgBadRequest})
		return
	}
	u, m := c.me(r), &c.msgr
	now := time.Now()
	var link *msgLink
	var replaced []msgLink
	refuse := ""
	m.mu.Lock()
	i := slices.IndexFunc(m.codes, func(k *msgCode) bool { return k.app == app && owns(u.ID, k.user) })
	switch {
	case i < 0 || now.After(m.codes[i].exp) || m.st.Bots[app] == nil:
		if req.Yes {
			refuse = "this code has expired: make a new one and send it again"
		}
	case !req.Yes:
		m.codes = slices.Delete(m.codes, i, i+1)
	case m.codes[i].ext == "" || m.codes[i].ext != req.Ext:
		refuse = "nobody has sent this code yet: send it to the bot first"
	case m.linkOfLocked(app, req.Ext) != nil:
		refuse = "this " + msgAppName(app) + " account is already linked to an Outpost account: send /unlink to the bot from it first"
	default:
		k := m.codes[i]
		m.codes = slices.Delete(m.codes, i, i+1)
		replaced = m.dropLinksLocked(func(l *msgLink) bool { return l.App == app && owns(u.ID, l.User) })
		link = &msgLink{App: app, User: u.ID, Ext: k.ext, To: k.to, Name: k.name, Handle: k.handle, Linked: now}
		if len(replaced) > 0 { // the person's own choice stays with them
			link.Send = replaced[0].Send
		}
		m.st.Links = append(m.st.Links, link)
		_ = m.saveLocked()
	}
	m.mu.Unlock()
	c.messagingSavedNow()
	if refuse != "" {
		writeJSON(w, 409, map[string]string{"error": refuse})
		return
	}
	c.msgFarewell(replaced, "another account took its place")
	if link != nil {
		c.audit(r, "messaging.link", msgAppName(app)+" account "+link.Ext)
		go c.msgTell(*link, msgOut{Title: "Linked to Outpost as " + u.Name, Text: msgHelp})
	}
	c.handleMessaging(w, r)
}

// handleMsgUnlink ends the person's own link, or for an admin anyone's.
func (c *Controller) handleMsgUnlink(w http.ResponseWriter, r *http.Request, app string) {
	var req struct {
		User string `json:"user"` // "" = your own
	}
	if err := readJSONBody(w, r, &req); err != nil {
		writeJSON(w, 400, map[string]string{"error": msgBadRequest})
		return
	}
	u := c.me(r)
	who := firstNonEmpty(req.User, u.ID)
	if !owns(u.ID, who) && !u.isAdmin() {
		writeJSON(w, 403, map[string]string{"error": msgAdminOnly})
		return
	}
	m := &c.msgr
	m.mu.Lock()
	gone := m.dropLinksLocked(func(l *msgLink) bool { return l.App == app && owns(who, l.User) })
	m.mu.Unlock()
	c.msgFarewell(gone, "it was unlinked in Outpost")
	for _, l := range gone {
		c.audit(r, "messaging.unlink", msgAppName(app)+" account "+l.Ext)
	}
	c.handleMessaging(w, r)
}

// handleMsgSend saves what the person's own linked account gets without asking.
func (c *Controller) handleMsgSend(w http.ResponseWriter, r *http.Request, app string) {
	var req struct {
		Send string `json:"send"`
	}
	if err := readJSONBody(w, r, &req); err != nil || req.Send != msgSendNeeds && req.Send != msgSendReplies && req.Send != msgSendAll {
		writeJSON(w, 400, map[string]string{"error": msgBadRequest})
		return
	}
	m := &c.msgr
	m.mu.Lock()
	l := m.linkOfUserLocked(app, c.me(r).ID)
	if l != nil {
		l.Send = req.Send
		_ = m.saveLocked()
	}
	m.mu.Unlock()
	if l == nil {
		writeJSON(w, 409, map[string]string{"error": "link your own " + msgAppName(app) + " account first"})
		return
	}
	c.messagingSavedNow()
	c.handleMessaging(w, r)
}

func (c *Controller) handleMsgTest(w http.ResponseWriter, r *http.Request, app string) {
	m := &c.msgr
	m.mu.Lock()
	var link msgLink
	l, cl := m.linkOfUserLocked(app, c.me(r).ID), m.live[app]
	if l != nil {
		link = *l
	}
	why := m.errs[app]
	m.mu.Unlock()
	if l == nil {
		writeJSON(w, 409, map[string]string{"error": "link your own " + msgAppName(app) + " account first"})
		return
	}
	err := errors.New(firstNonEmpty(why, "the bot is not connected yet: try again in a moment"))
	if cl != nil {
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		_, err = cl.send(ctx, link.To, msgOut{Text: "Test message. " + msgAppName(app) + " is working."})
	}
	if err != nil {
		writeJSON(w, 502, map[string]string{"error": explainErr(err)})
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}
