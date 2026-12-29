package main

// Discord's bot API (https://docs.discord.com/developers): the gateway, one outgoing WebSocket, brings direct messages
// and pressed buttons; everything else is plain HTTPS. Both go through http.DefaultTransport, so local-only mode
// (internal/netguard) refuses them.
//
// The gateway only replays what was missed for a few minutes, so after every connection the messages since the last one
// handled are read from the chats of the people who are linked. Nothing depends on resuming a session.

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"outpost/internal/netguard"
)

const (
	dcEpoch      = 1420070400000 // ms: where the time in Discord's ids begins
	dcMaxText    = 2000
	dcFileLimit  = 10_000_000     // until Discord has said how much it takes here
	dcMaxFile    = 24 << 20       // of a whole request, whatever the limit of one file
	dcDirect     = 1 << 12        // the only intent: direct messages to the bot, readable without the message content right
	dcNoEmbeds   = 1 << 2         // SUPPRESS_EMBEDS: addresses get no preview
	dcStartsLeft = 50             // of Discord's 1,000 sign-ins a day: below it Outpost waits, because Discord cancels the token at 0
	dcSteady     = time.Minute    // a connection that held this long is made again at once
	dcHandled    = 5000           // ids kept to see a message only once
	dcPage       = 50             // messages read at once
	dcPages      = 20             // of missed messages, per chat
	dcSignInGap  = 3              // times discord.again: Discord takes one sign-in in 5 seconds
	dcCatchUp    = 24 * time.Hour // older missed messages are left alone, as Telegram does
)

var dcTokenRe = regexp.MustCompile(`^[A-Za-z0-9_-]{18,60}\.[A-Za-z0-9_-]{4,20}\.[A-Za-z0-9_-]{20,100}$`)

type discord struct {
	base   string
	token  string
	forms  []string
	chats  func() map[string]dcPlace // the chats of the people who are linked, and how far each was read
	skew   atomic.Int64              // Discord's clock less ours, ns
	limits sync.Map                  // chat -> the largest file Discord takes there, int64
	me     atomic.Value              // the bot's own id, string
	signin time.Time                 // the last one; only run's goroutine uses it
	again  time.Duration             // before the next connection, doubled for every one that did not last
}

func newDiscord(token string, chats func() map[string]dcPlace) *discord {
	base, again := "https://discord.com/api/v10", 2*time.Second
	if u := os.Getenv("OUTPOST_DISCORD_URL"); u != "" { // tests: a stand-in server
		base, again = strings.TrimRight(u, "/"), 10*time.Millisecond
	}
	return &discord{base: base, token: token, forms: secretForms(token), chats: chats, again: again}
}

// dcPlace is how far a linked chat was read, and what past that was handled already.
type dcPlace struct {
	read  int64
	ahead []int64
}

// hasChat reports whether somebody linked writes in this chat.
func (d *discord) hasChat(ch string) bool {
	_, ok := d.chats()[ch]
	return ok
}

// dcError is a refusal by Discord.
type dcError struct {
	Status int
	Code   int // Discord's own code; 0: not its words
	Text   string
	After  float64 // seconds to wait, with 429
}

func (e *dcError) Error() string {
	switch {
	case e.Status == 401:
		return "Discord does not accept this bot token: copy it again, or select Reset Token on the Bot page of the Discord developer portal"
	case e.Code == 50007 || e.Code == 50278:
		return "Discord does not let the bot write to this person: they must share a server with the bot, allow direct messages there, and not have blocked it"
	case e.Status == 429:
		return "Discord asks the bot to slow down: it tries again by itself"
	}
	return "Discord refused the request: " + firstNonEmpty(e.Text, httpSays(e.Status))
}

// Is tells msgSend and the alerts what to do about it. That the person cannot be written to is no reason to unlink: it
// also happens while they share no server with the bot.
func (e *dcError) Is(target error) bool { return target == errMsgSlow && e.Status == 429 }

// do sends one request.
func (d *discord) do(ctx context.Context, method, path, ctype string, body io.Reader, size int64, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, d.base+path, body)
	if err != nil {
		return err
	}
	if size > 0 {
		req.ContentLength = size
	}
	req.Header.Set("Content-Type", ctype)
	req.Header.Set("Authorization", "Bot "+d.token)
	req.Header.Set("User-Agent", "DiscordBot (https://github.com/outpost-mp/outpost, "+Version+")")
	resp, err := msgHTTP.Do(req)
	if err != nil {
		return hideSecretsErr(hideAddr(err), d.forms)
	}
	defer resp.Body.Close()
	if t, err := http.ParseTime(resp.Header.Get("Date")); err == nil {
		d.skew.Store(int64(time.Until(t)))
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, msgMaxReply))
	if err != nil {
		return hideSecretsErr(hideAddr(err), d.forms)
	}
	if resp.StatusCode/100 != 2 {
		var e struct {
			Code    int     `json:"code"`
			Message string  `json:"message"`
			After   float64 `json:"retry_after"`
		}
		_ = json.Unmarshal(b, &e)
		return &dcError{Status: resp.StatusCode, Code: e.Code, Text: hideSecrets(clipRunes(e.Message, 300), d.forms), After: e.After}
	}
	if out != nil {
		if err := json.Unmarshal(b, out); err != nil {
			return errors.New("Discord's answer could not be read: Outpost may need an update")
		}
	}
	return nil
}

// call is do with a JSON body and a time limit; it waits once when Discord asks for a short pause.
func (d *discord) call(ctx context.Context, method, path string, body, out any) error {
	var b []byte
	if body != nil {
		b, _ = json.Marshal(body)
	}
	for try := 0; ; try++ {
		c, cancel := context.WithTimeout(ctx, 20*time.Second)
		err := d.do(c, method, path, "application/json", bytes.NewReader(b), 0, out)
		cancel()
		var de *dcError
		if try > 0 || !errors.As(err, &de) || de.Status != 429 || de.After > 30 {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Duration(max(de.After, 0.5) * float64(time.Second))):
		}
	}
}

func (d *discord) check(ctx context.Context) (id, name string, err error) {
	if !dcTokenRe.MatchString(d.token) {
		return "", "", errors.New("this does not look like a bot token: copy it from the Bot page of the Discord developer portal (three parts with dots between them)")
	}
	var me dcUser
	if err := d.call(ctx, "GET", "/users/@me", nil, &me); err != nil {
		return "", "", err
	}
	if !me.Bot || !isDigits(me.ID) {
		return "", "", errors.New("this token does not belong to a bot")
	}
	var app struct {
		ID string `json:"id"`
	}
	if err := d.call(ctx, "GET", "/applications/@me", nil, &app); err != nil {
		return "", "", err
	}
	if !isDigits(app.ID) {
		return "", "", errors.New("Discord's answer could not be read: Outpost may need an update")
	}
	if app.ID != me.ID { // as with applications from before 2016: the links to the bot would be wrong
		return "", "", errors.New("this bot belongs to a very old Discord application: make a new application for Outpost")
	}
	// The menu behind "/", in the chat with the bot only.
	cmds := []map[string]any{{"name": "start", "description": "Link this account with the code from Outpost", "contexts": []int{1},
		"options": []map[string]any{{"type": 3, "name": "code", "description": "The code Outpost shows", "required": true}}}}
	for _, k := range msgCommands {
		cmd := map[string]any{"name": k[0], "description": k[1], "contexts": []int{1}}
		if k[0] == "task" {
			cmd["options"] = []map[string]any{{"type": 3, "name": "what", "description": "What to do", "required": true}}
		}
		cmds = append(cmds, cmd)
	}
	return app.ID, me.Name, d.call(ctx, "PUT", "/applications/"+app.ID+"/commands", cmds, nil)
}

func isDigits(s string) bool {
	return s != "" && len(s) < 25 && strings.Trim(s, "0123456789") == ""
}

type dcUser struct {
	ID     string `json:"id"`
	Name   string `json:"username"`
	Global string `json:"global_name"`
	Bot    bool   `json:"bot"`
}

type dcMessage struct {
	ID      string `json:"id"`
	Channel string `json:"channel_id"`
	Guild   string `json:"guild_id"`
	Webhook string `json:"webhook_id"`
	Type    int    `json:"type"`
	Content string `json:"content"`
	Author  dcUser `json:"author"`
	Ref     *struct {
		ID string `json:"message_id"`
	} `json:"message_reference"`
	Replied *struct {
		Content string `json:"content"`
	} `json:"referenced_message"`
}

type dcInteraction struct {
	ID      string  `json:"id"`
	Token   string  `json:"token"`
	Type    int     `json:"type"` // 2 a command, 3 a button
	Channel string  `json:"channel_id"`
	Guild   string  `json:"guild_id"`
	Context *int    `json:"context"`
	User    *dcUser `json:"user"` // in a direct chat only
	Limit   int64   `json:"attachment_size_limit"`
	Message *struct {
		ID string `json:"id"`
	} `json:"message"`
	Data struct {
		Name    string `json:"name"`
		Custom  string `json:"custom_id"`
		Options []struct {
			Value any `json:"value"`
		} `json:"options"`
	} `json:"data"`
}

func dcSeq(id string) int64 { n, _ := strconv.ParseInt(id, 10, 64); return n }

// age is how long ago an id was made, by Discord's clock.
func (d *discord) age(id string) time.Duration {
	return time.Until(time.UnixMilli(dcSeq(id)>>22+dcEpoch))*-1 + time.Duration(d.skew.Load())
}

func (d *discord) fromMessage(m *dcMessage) (in msgIn, ok bool) {
	if m.Type != 0 && m.Type != 19 || dcSeq(m.ID) == 0 { // a text or a reply; not "pinned a message" and the like
		return in, false
	}
	in = msgIn{Seq: dcSeq(m.ID), Ext: m.Author.ID, To: m.Channel, Msg: m.ID, Name: firstNonEmpty(m.Author.Global, m.Author.Name), Handle: m.Author.Name,
		Text: m.Content, Other: m.Content == "", Age: d.age(m.ID),
		Direct: m.Guild == "" && m.Webhook == "" && !m.Author.Bot && isDigits(m.Author.ID) && isDigits(m.Channel)}
	if m.Ref != nil {
		in.ReplyTo = m.Ref.ID
	}
	if m.Replied != nil {
		in.ReplyText = clipRunes(strings.TrimPrefix(m.Replied.Content, "**"), 40)
	}
	return in, true
}

func (d *discord) fromInteraction(i *dcInteraction) (in msgIn, ok bool) {
	if i.User == nil || dcSeq(i.ID) == 0 || i.Type != 2 && i.Type != 3 {
		return in, false
	}
	in = msgIn{Seq: dcSeq(i.ID), Ext: i.User.ID, To: i.Channel, Name: firstNonEmpty(i.User.Global, i.User.Name), Handle: i.User.Name,
		Ack: i.ID + "/" + i.Token, Direct: i.Guild == "" && (i.Context == nil || *i.Context == 1) && !i.User.Bot && isDigits(i.User.ID) && isDigits(i.Channel)}
	if i.Limit > 0 && in.Direct && d.hasChat(i.Channel) {
		d.limits.Store(i.Channel, i.Limit)
	}
	if i.Type == 2 {
		in.Text = "/" + i.Data.Name
		for _, o := range i.Data.Options {
			if s, ok := o.Value.(string); ok {
				in.Text += " " + s
			}
		}
		return in, true
	}
	if in.Button = i.Data.Custom; i.Message != nil {
		in.Msg = i.Message.ID
	}
	return in, in.Button != ""
}

// dcEvent is one message of the gateway.
type dcEvent struct {
	Op   int             `json:"op"`
	Data json.RawMessage `json:"d"`
	Seq  *int64          `json:"s"`
	Type string          `json:"t"`
}

// errDcAgain means: connect again now, nothing is wrong.
var errDcAgain = errors.New("Discord ended the connection")

// dcInbox gives each message on once, whether it came over the gateway or was read afterwards.
type dcInbox struct {
	mu     sync.Mutex
	got    func(msgIn)
	last   int64 // the newest id handled
	seen   map[int64]bool
	order  []int64
	unread map[string]int64 // chat -> the id after which it still has to be read
	begun  bool             // there was a connection before in this run
}

// noteLocked remembers that a message was handled. x.mu must be held.
func (x *dcInbox) noteLocked(id int64) {
	if x.seen[id] {
		return
	}
	x.seen[id] = true
	if x.order = append(x.order, id); len(x.order) > dcHandled {
		delete(x.seen, x.order[0])
		x.order = slices.Clone(x.order[1:])
	}
}

// take gives a message on. read: it came from reading a chat, oldest first.
func (x *dcInbox) take(ctx context.Context, in msgIn, read bool) {
	x.mu.Lock()
	defer x.mu.Unlock() // got only saves and queues
	if ctx.Err() != nil {
		return
	}
	if x.seen[in.Seq] {
		if read { // it came live while older ones were unread: now they are not
			x.got(msgIn{Seq: x.last, Own: in.Seq, Seen: true, Ext: in.Ext, To: in.To, Direct: in.Direct})
		}
		return
	}
	if _, behind := x.unread[in.To]; read || !behind {
		in.Own = in.Seq
	} else {
		in.Ahead = in.Seq
	}
	x.noteLocked(in.Seq)
	// The number that is saved only grows, though messages of two chats can come out of order.
	x.last = max(x.last, in.Seq)
	in.Seq = x.last
	x.got(in)
}

func (d *discord) run(ctx context.Context, from int64, up func(), got func(msgIn)) error {
	box := &dcInbox{got: got, last: max(from-1, 0), seen: map[int64]bool{}, unread: map[string]int64{}}
	short := 0 // connections in a row that did not last
	for {
		began := time.Now()
		err := d.session(ctx, up, box)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !errors.Is(err, errDcAgain) || netguard.On() {
			return err
		}
		// Every sign-in counts towards the day's 1,000, so connections that keep ending are made again more slowly.
		if short++; time.Since(began) > dcSteady {
			short = 0
			continue
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(min(d.again<<min(short, 10), 10*time.Minute)):
		}
	}
}

// session is one connection to the gateway, from the sign-in to its end.
func (d *discord) session(ctx context.Context, up func(), box *dcInbox) error {
	var gw struct {
		URL   string `json:"url"`
		Start struct {
			Left  int   `json:"remaining"`
			Reset int64 `json:"reset_after"` // ms
		} `json:"session_start_limit"`
	}
	if err := d.call(ctx, "GET", "/gateway/bot", nil, &gw); err != nil {
		return err
	}
	if gw.Start.Left < dcStartsLeft {
		return fmt.Errorf("this bot has signed in to Discord too often today, perhaps from another program: Outpost waits so that Discord does not cancel its token (free again in %s)", formatIdleDuration(time.Duration(gw.Start.Reset)*time.Millisecond))
	}
	u, err := url.Parse(gw.URL)
	if err != nil || u.Scheme != "wss" && os.Getenv("OUTPOST_DISCORD_URL") == "" {
		return errors.New("Discord's answer could not be read: Outpost may need an update")
	}
	if h := u.Hostname(); os.Getenv("OUTPOST_DISCORD_URL") == "" && h != "discord.gg" && !strings.HasSuffix(h, ".discord.gg") {
		return errors.New("Discord named a gateway that is not its own, so the bot token was not sent there")
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(time.Until(d.signin.Add(dcSignInGap * d.again))):
	}
	u.RawQuery = "v=10&encoding=json"
	ctx, cancel := context.WithCancel(ctx)
	var reading sync.WaitGroup
	defer reading.Wait()
	defer cancel()
	dctx, dcancel := context.WithTimeout(ctx, 30*time.Second)
	conn, _, err := websocket.Dial(dctx, u.String(), &websocket.DialOptions{HTTPClient: msgHTTP})
	dcancel()
	if err != nil {
		return hideSecretsErr(hideAddr(err), d.forms)
	}
	defer conn.CloseNow()
	conn.SetReadLimit(4 << 20)

	var seq atomic.Int64
	var acked atomic.Bool
	send := func(op int, v any) error {
		b, _ := json.Marshal(map[string]any{"op": op, "d": v})
		c, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		return conn.Write(c, websocket.MessageText, b)
	}
	beat := func() error {
		if n := seq.Load(); n > 0 {
			return send(1, n)
		}
		return send(1, nil)
	}
	quiet := time.Minute // no sign of life for this long: the connection is dead
	ready := false
	for {
		rctx, rcancel := context.WithTimeout(ctx, quiet)
		_, b, err := conn.Read(rctx)
		rcancel()
		if err != nil {
			return dcClosed(err, ready)
		}
		var e dcEvent
		if json.Unmarshal(b, &e) != nil {
			continue
		}
		if e.Seq != nil {
			seq.Store(*e.Seq)
		}
		switch e.Op {
		case 10: // hello
			var h struct {
				Every int64 `json:"heartbeat_interval"`
			}
			if ready || json.Unmarshal(e.Data, &h) != nil || h.Every < 100 || h.Every > 600_000 || quiet != time.Minute {
				return errors.New("Discord's answer could not be read: Outpost may need an update")
			}
			every := time.Duration(h.Every) * time.Millisecond
			quiet = 2*every + 15*time.Second
			acked.Store(true)
			go func() {
				wait := time.Duration(rand.Float64() * float64(every))
				for {
					select {
					case <-ctx.Done():
						return
					case <-time.After(wait):
					}
					wait = every
					if !acked.Swap(false) || netguard.On() || beat() != nil { // the last one was never answered
						conn.CloseNow()
						return
					}
				}
			}()
			d.signin = time.Now()
			if err := send(2, map[string]any{"token": d.token, "intents": dcDirect, "properties": map[string]string{"os": runtime.GOOS, "browser": "outpost", "device": "outpost"}}); err != nil {
				return hideSecretsErr(err, d.forms)
			}
		case 11:
			acked.Store(true)
		case 1:
			if err := beat(); err != nil {
				return dcClosed(err, ready)
			}
		case 7: // it wants a new connection
			return errDcAgain
		case 9:
			if ready {
				return errDcAgain
			}
			return errors.New("Discord did not take the sign-in: it tries again by itself")
		case 0:
			switch e.Type {
			case "READY":
				var r struct {
					User dcUser `json:"user"`
				}
				_ = json.Unmarshal(e.Data, &r)
				d.me.Store(r.User.ID)
				ready = true
				up()
				chats := d.behind(box) // before a live message is taken
				reading.Go(func() { d.catchUp(ctx, box, chats) })
			case "MESSAGE_CREATE":
				var m dcMessage
				if json.Unmarshal(e.Data, &m) == nil && m.Author.ID != d.me.Load() {
					if in, ok := d.fromMessage(&m); ok {
						box.take(ctx, in, false)
					}
				}
			case "INTERACTION_CREATE":
				var i dcInteraction
				if json.Unmarshal(e.Data, &i) == nil {
					if in, ok := d.fromInteraction(&i); ok {
						box.take(ctx, in, false)
					}
				}
			}
		}
	}
}

// dcClosed says why a connection ended. Discord ends them now and then, which is nothing to report.
func dcClosed(err error, ready bool) error {
	switch code := websocket.CloseStatus(err); {
	case code == 4004:
		return &dcError{Status: 401}
	case code >= 4010 && code <= 4014:
		return fmt.Errorf("Discord does not take the connection (code %d): Outpost may need an update", code)
	case ready:
		return errDcAgain
	}
	return hideAddr(err)
}

// behind marks the linked chats as unread from where each was left, and names them. The first connection of a run goes
// by what was saved for each chat: the newest number of all chats may be past messages of one that was not read yet.
func (d *discord) behind(box *dcInbox) (chats []string) {
	saved := d.chats()
	box.mu.Lock()
	defer box.mu.Unlock()
	for ch, place := range saved {
		read := place.read
		if !isDigits(ch) {
			continue
		}
		chats = append(chats, ch)
		for _, id := range place.ahead {
			box.noteLocked(id)
		}
		if _, ok := box.unread[ch]; ok || box.last == 0 { // box.last 0: a new bot, nothing was ever handled
			continue
		}
		if box.begun || read == 0 {
			read = box.last
		}
		box.unread[ch] = read
	}
	box.begun = true
	return chats
}

// catchUp reads what linked people wrote while there was no connection. A chat that cannot be read is tried again, also
// after the next connection.
func (d *discord) catchUp(ctx context.Context, box *dcInbox, chats []string) {
	day := (time.Now().Add(time.Duration(d.skew.Load())).Add(-dcCatchUp).UnixMilli() - dcEpoch) << 22
	for wait := 2 * d.again; ; wait = min(wait*3, 10*time.Minute) {
		left := false
		for _, ch := range chats {
			box.mu.Lock()
			after, ok := box.unread[ch]
			box.mu.Unlock()
			if !ok {
				continue
			}
			err := d.readChat(ctx, ch, max(after, day), box)
			if ctx.Err() != nil {
				return
			}
			var de *dcError
			if err != nil && !(errors.As(err, &de) && (de.Status == 403 || de.Status == 404)) { // not a chat that is gone
				log.Printf("Discord: messages sent while there was no connection could not be read, trying again: %v", explainErr(err))
				left = true
				continue
			}
			box.mu.Lock()
			delete(box.unread, ch)
			box.mu.Unlock()
		}
		if !left {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// readChat reads one chat page by page, oldest first. The bot's own messages are in it too.
func (d *discord) readChat(ctx context.Context, ch string, after int64, box *dcInbox) error {
	for range dcPages {
		var list []dcMessage
		if err := d.call(ctx, "GET", fmt.Sprintf("/channels/%s/messages?limit=%d&after=%d", ch, dcPage, after), nil, &list); err != nil {
			return err
		}
		slices.SortFunc(list, func(a, b dcMessage) int { return cmp.Compare(dcSeq(a.ID), dcSeq(b.ID)) })
		for i := range list {
			list[i].Channel = ch
			after = max(after, dcSeq(list[i].ID))
			if list[i].Author.ID == d.me.Load() {
				continue
			}
			if in, ok := d.fromMessage(&list[i]); ok {
				box.take(ctx, in, true)
			}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		box.mu.Lock()
		box.unread[ch] = after
		box.mu.Unlock()
		if len(list) < dcPage {
			return nil
		}
	}
	return nil
}

// ---- sending ----

func dcRows(rows [][]msgBtn) []any {
	if len(rows) > 5 { // Discord takes five rows of five
		var all []msgBtn
		for _, r := range rows {
			all = append(all, r...)
		}
		rows = nil
		for r := range slices.Chunk(all[:min(len(all), 25)], 5) {
			rows = append(rows, r)
		}
	}
	out := []any{}
	for _, row := range rows {
		var bs []any
		for _, b := range row {
			x := map[string]any{"type": 2, "label": clipRunes(firstNonEmpty(strings.TrimSpace(b.Label), "…"), 75)}
			if b.URL != "" {
				x["style"], x["url"] = 5, b.URL
			} else {
				x["style"], x["custom_id"] = 2, b.Data
				if strings.HasPrefix(b.Data, "a:") { // Approve
					x["style"] = 1
				}
			}
			bs = append(bs, x)
		}
		if len(bs) > 0 {
			out = append(out, map[string]any{"type": 1, "components": bs})
		}
	}
	return out
}

func dcBody(m msgOut) map[string]any {
	text := dcPlain(m.Text)
	if m.MD {
		text = dcMarkdown(m.Text)
	}
	title := ""
	if m.Title != "" {
		title = "**" + dcPlain(m.Title) + "**\n"
	}
	body := map[string]any{"content": strings.TrimSpace(title + text), "flags": dcNoEmbeds, "allowed_mentions": map[string]any{"parse": []string{}}}
	if len(m.Rows) > 0 {
		body["components"] = dcRows(m.Rows)
	}
	return body
}

// dcParts divides a message that is too long once its marks are escaped. The title is on the first part, the buttons are
// on the last.
func dcParts(m msgOut) []msgOut {
	m.Title = clipRunes(m.Title, 200)
	parts := []msgOut{m}
	for n := dcMaxText / 2; n > 200 && slices.ContainsFunc(parts, func(p msgOut) bool { return utf16Len(dcBody(p)["content"].(string)) > dcMaxText }); n /= 2 {
		parts = nil
		for _, t := range msgSplit(m.Text, n, m.MD) {
			parts = append(parts, msgOut{Text: t, MD: m.MD})
		}
		parts[0].Title, parts[len(parts)-1].Rows = m.Title, m.Rows
	}
	return parts
}

func (d *discord) send(ctx context.Context, to string, m msgOut) (id string, err error) {
	for i, p := range dcParts(m) {
		if id, err = d.sendOne(ctx, to, p); err != nil {
			if i > 0 {
				err = msgPartly{err}
			}
			return "", err
		}
	}
	return id, nil
}

func (d *discord) sendOne(ctx context.Context, to string, m msgOut) (string, error) {
	var sent struct {
		ID string `json:"id"`
	}
	path := "/channels/" + url.PathEscape(to) + "/messages"
	body := dcBody(m)
	err := d.call(ctx, "POST", path, body, &sent)
	var de *dcError
	if errors.As(err, &de) && de.Status == 400 && len(m.Rows) > 0 { // a link button it does not take, such as one to a bare host name
		var rows [][]msgBtn
		for _, r := range m.Rows {
			rows = append(rows, slices.DeleteFunc(slices.Clone(r), func(b msgBtn) bool { return b.URL != "" }))
		}
		body["components"] = dcRows(rows)
		err = d.call(ctx, "POST", path, body, &sent)
	}
	return sent.ID, err
}

func (d *discord) setButtons(ctx context.Context, to, id string, rows [][]msgBtn) error {
	return d.call(ctx, "PATCH", "/channels/"+url.PathEscape(to)+"/messages/"+url.PathEscape(id), map[string]any{"components": dcRows(rows)}, nil)
}

// ack must come within three seconds, or Discord shows the person that it failed. A command is answered with its own
// text, so that it stays readable in the chat.
func (d *discord) ack(ctx context.Context, in msgIn) {
	id, token, _ := strings.Cut(in.Ack, "/")
	body := map[string]any{"type": 6}
	if in.Button == "" {
		body = map[string]any{"type": 4, "data": map[string]any{"content": clipRunes(dcPlain(in.Text), 1000), "flags": dcNoEmbeds, "allowed_mentions": map[string]any{"parse": []string{}}}}
	}
	_ = d.call(ctx, "POST", "/interactions/"+url.PathEscape(id)+"/"+url.PathEscape(token)+"/callback", body, nil)
}

func (d *discord) typing(ctx context.Context, to string) {
	_ = d.call(ctx, "POST", "/channels/"+url.PathEscape(to)+"/typing", nil, nil)
}

func (d *discord) maxText() int { return dcMaxText }

func (d *discord) maxFile(to string) int64 {
	if n, ok := d.limits.Load(to); ok {
		return min(n.(int64), dcMaxFile)
	}
	return dcFileLimit
}

func (d *discord) sendFile(ctx context.Context, to, name string, r io.Reader, size int64) error {
	body, ctype, n := msgForm(map[string]string{"payload_json": "{}"}, "files[0]", name, r, size)
	ctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()
	return d.do(ctx, "POST", "/channels/"+url.PathEscape(to)+"/messages", ctype, body, n, nil)
}

var (
	dcMarkRe = regexp.MustCompile("[\\\\*_~`|<>\\[\\]]")
	dcLineRe = regexp.MustCompile(`(?m)^(\s*)(#|-)`)
	dcHidRe  = regexp.MustCompile(`(?i)\]\((\s*<*[a-z][a-z0-9+.-]*:)`) // a link the other patterns missed
	dcURLRe  = regexp.MustCompile(`https?://[^\s<>]+`)
)

// dcPlain escapes the marks Discord reads. An address keeps its characters and stands in < >, which also stops a preview.
func dcPlain(s string) string {
	esc := func(s string) string { return dcLineRe.ReplaceAllString(dcMarkRe.ReplaceAllString(s, `\$0`), `$1\$2`) }
	var b strings.Builder
	at := 0
	for _, m := range dcURLRe.FindAllStringIndex(s, -1) {
		b.WriteString(esc(s[at:m[0]]) + dcURL(s[m[0]:m[1]]))
		at = m[1]
	}
	return b.String() + esc(s[at:])
}

func dcURL(u string) string {
	whole := strings.TrimRight(u, ".,;:!?)]}*_~`'\"|")
	return "<" + whole + ">" + u[len(whole):]
}

// dcMarkdown is a model's Markdown for Discord, which reads most of it. A link shows its address, so no answer can hide
// where one leads, and nothing in it is opened for a preview.
func dcMarkdown(md string) string {
	var out []string
	code := false
	for _, line := range strings.Split(md, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			code = !code
			out = append(out, line)
			continue
		}
		if !code {
			var b strings.Builder
			at := 0
			plain := func(s string) string {
				return dcURLRe.ReplaceAllStringFunc(tgLinkRe.ReplaceAllString(s, "$1 ($2)"), dcURL)
			}
			for _, m := range tgCodeRe.FindAllStringIndex(line, -1) {
				b.WriteString(plain(line[at:m[0]]) + line[m[0]:m[1]])
				at = m[1]
			}
			line = b.String() + plain(line[at:])
		}
		out = append(out, line)
	}
	if code {
		out = append(out, "```")
	}
	return dcHidRe.ReplaceAllString(strings.Join(out, "\n"), "] ($1")
}
