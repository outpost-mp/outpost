package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"outpost/internal/netguard"
)

// Made up; in parts, or secret scanners take it for a real one.
const dcTestToken = "MTIzNDU2Nzg5MDEyMzQ1Njc4" + ".GabcdE." + "standInTokenForTheTests_0123456789abcd"

// dcStub is a stand-in for Discord: its HTTP API and its gateway.
type dcStub struct {
	t       *testing.T
	srv     *httptest.Server
	mu      sync.Mutex
	conn    *websocket.Conn
	seq     int
	id      int64
	signins int
	beats   int
	left    int
	sent    []map[string]any // messages, files and edits of buttons
	acks    []map[string]any
	history []map[string]any // what a chat holds, for catching up
	cmds    []map[string]any
	refuse  func(method, path string, body map[string]any) (code int, answer map[string]any)
	close   websocket.StatusCode // refuse the sign-in with it
}

func newDcStub(t *testing.T) *dcStub {
	s := &dcStub{t: t, left: 1000}
	s.srv = httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.srv.Close)
	t.Setenv("OUTPOST_DISCORD_URL", s.srv.URL+"/api")
	return s
}

// newID is an id of this moment, or of an age ago.
func (s *dcStub) newID(age time.Duration) string {
	s.id++
	return fmt.Sprint((time.Now().Add(-age).UnixMilli()-dcEpoch)<<22 + s.id)
}

func (s *dcStub) serve(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/gw/" {
		s.gateway(w, r)
		return
	}
	answer := func(code int, v any) {
		w.WriteHeader(code)
		if v != nil {
			_ = json.NewEncoder(w).Encode(v)
		}
	}
	path := strings.TrimPrefix(r.URL.Path, "/api")
	if r.Header.Get("Authorization") != "Bot "+dcTestToken || !strings.HasPrefix(r.Header.Get("User-Agent"), "DiscordBot (") {
		answer(401, map[string]any{"code": 0, "message": "401: Unauthorized"})
		return
	}
	body := map[string]any{}
	if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/") {
		if r.ContentLength <= 0 {
			s.t.Error("an upload without a length")
		}
		_ = r.ParseMultipartForm(1 << 20)
		if f, h, err := r.FormFile("files[0]"); err == nil {
			b, _ := io.ReadAll(f)
			body["file"], body["size"] = h.Filename, len(b)
		}
	} else if strings.HasSuffix(path, "/commands") {
		s.mu.Lock()
		s.cmds = nil
		_ = json.NewDecoder(r.Body).Decode(&s.cmds)
		s.mu.Unlock()
	} else {
		_ = json.NewDecoder(r.Body).Decode(&body)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.refuse != nil {
		if code, v := s.refuse(r.Method, path, body); code != 0 {
			answer(code, v)
			return
		}
	}
	part := strings.Split(strings.Trim(path, "/"), "/")
	switch {
	case path == "/users/@me":
		answer(200, map[string]any{"id": "555", "username": "my-outpost", "bot": true})
	case path == "/applications/@me":
		answer(200, map[string]any{"id": "555"})
	case path == "/gateway/bot":
		answer(200, map[string]any{"url": "ws" + strings.TrimPrefix(s.srv.URL, "http") + "/gw/", "session_start_limit": map[string]any{"remaining": s.left, "reset_after": 3600000}})
	case part[0] == "interactions":
		body["path"] = path
		s.acks = append(s.acks, body)
		answer(204, nil)
	case r.Method == "GET" && strings.HasSuffix(path, "/messages"):
		out := []map[string]any{}
		for _, m := range s.history {
			if len(out) < 50 && m["channel_id"] == part[1] && dcSeq(m["id"].(string)) > dcSeq(r.URL.Query().Get("after")) {
				out = append(out, m)
			}
		}
		answer(200, out)
	case r.Method == "POST" && strings.HasSuffix(path, "/messages"), r.Method == "PATCH":
		if c, _ := body["content"].(string); utf16Len(c) > 2000 {
			answer(400, map[string]any{"code": 50035, "message": "Invalid Form Body"})
			return
		}
		body["method"], body["to"], body["id"] = r.Method, part[1], s.newID(0)
		s.sent = append(s.sent, body)
		answer(200, map[string]any{"id": body["id"]})
	default:
		answer(200, []any{})
	}
}

func (s *dcStub) gateway(w http.ResponseWriter, r *http.Request) {
	if r.URL.RawQuery != "v=10&encoding=json" {
		s.t.Errorf("gateway query %q", r.URL.RawQuery)
	}
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer conn.CloseNow()
	// A heartbeat that is not answered before the next one ends the connection, and a button pressed just then is lost. At
	// 150 ms a busy test machine did that; Discord itself asks for one every 41 s.
	_ = conn.Write(r.Context(), websocket.MessageText, []byte(`{"op":10,"d":{"heartbeat_interval":2000}}`))
	for {
		_, b, err := conn.Read(r.Context())
		if err != nil {
			return
		}
		var e struct {
			Op int `json:"op"`
			D  any `json:"d"`
		}
		_ = json.Unmarshal(b, &e)
		switch e.Op {
		case 1:
			s.mu.Lock()
			s.beats++
			s.mu.Unlock()
			_ = conn.Write(r.Context(), websocket.MessageText, []byte(`{"op":11}`))
		case 2:
			d := e.D.(map[string]any)
			s.mu.Lock()
			s.signins++
			code := s.close
			s.mu.Unlock()
			if d["token"] != dcTestToken || code != 0 {
				_ = conn.Close(max(code, 4004), "no")
				return
			}
			if d["intents"].(float64) != 4096 {
				s.t.Errorf("intents %v: only direct messages are needed", d["intents"])
			}
			s.mu.Lock()
			s.conn = conn
			s.mu.Unlock()
			s.event("READY", map[string]any{"user": map[string]any{"id": "555"}, "session_id": "x"})
		}
	}
}

func (s *dcStub) event(kind string, d map[string]any) {
	s.mu.Lock()
	s.seq++
	b, _ := json.Marshal(map[string]any{"op": 0, "t": kind, "s": s.seq, "d": d})
	conn := s.conn
	s.mu.Unlock()
	_ = conn.Write(s.t.Context(), websocket.MessageText, b)
}

func (s *dcStub) message(from, text string, age time.Duration) map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	return map[string]any{"id": s.newID(age), "channel_id": "9" + from, "type": 0, "content": text, "author": map[string]any{"id": from, "username": "sam", "global_name": "Sam"}}
}

func (s *dcStub) text(from, text string) { s.event("MESSAGE_CREATE", s.message(from, text, 0)) }

func (s *dcStub) interact(from string, typ int, data map[string]any) {
	s.mu.Lock()
	id := s.newID(0)
	s.mu.Unlock()
	s.event("INTERACTION_CREATE", map[string]any{"id": id, "token": "tok", "type": typ, "channel_id": "9" + from, "context": 1, "attachment_size_limit": 1000,
		"user": map[string]any{"id": from, "username": "sam"}, "message": map[string]any{"id": "1"}, "data": data})
}

func (s *dcStub) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.sent)
}

func (s *dcStub) until(what string, ok func() bool) {
	s.t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		s.mu.Lock()
		yes := ok()
		s.mu.Unlock()
		if yes {
			return
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.t.Fatalf("%s: did not happen; sent: %v", what, s.sent)
}

func (s *dcStub) wait(n int, want string) (m map[string]any) {
	s.t.Helper()
	s.until("a message with "+want, func() bool {
		for _, m = range s.sent[min(n, len(s.sent)):] {
			if x, _ := m["content"].(string); strings.Contains(x, want) {
				return true
			}
		}
		return false
	})
	return m
}

func dcButtons(m map[string]any) map[string]string {
	out := map[string]string{}
	rows, _ := m["components"].([]any)
	for _, r := range rows {
		for _, b := range r.(map[string]any)["components"].([]any) {
			x := b.(map[string]any)
			d, _ := x["custom_id"].(string)
			out[x["label"].(string)] = d
		}
	}
	return out
}

// dcRig is a controller with an admin and Bea, the bot connected, and Sam (77) linked to the admin.
func dcRig(t *testing.T, before func(*Controller, *dcStub)) (*Controller, *dcStub) {
	t.Helper()
	s := newDcStub(t)
	c := chatController(t)
	c.tasks, c.projects = map[string]*Task{}, map[string]*Project{}
	c.users = []*User{{ID: adminID, Name: "mia", Role: roleAdmin}, {ID: "uB", Name: "bea", Role: roleUser}}
	enc, err := c.encrypt(dcTestToken)
	if err != nil {
		t.Fatal(err)
	}
	m := &c.msgr
	m.path, m.files = filepath.Join(c.dataDir, "messaging.json"), &c.files
	m.st.Bots = map[string]*msgBot{"discord": {TokenEnc: enc, ID: "555", Name: "my-outpost"}}
	m.st.Links = []*msgLink{{App: "discord", User: adminID, Ext: "77", To: "977", Name: "Sam"}}
	if before != nil {
		before(c, s)
	}
	c.startMessaging()
	t.Cleanup(func() {
		m.mu.Lock()
		m.st = msgState{}
		m.path = ""
		if stop := m.stop["discord"]; stop != nil {
			stop()
		}
		m.mu.Unlock()
	})
	return c, s
}

func (s *dcStub) connected(n int) {
	s.t.Helper()
	s.until("the connection", func() bool { return s.signins >= n && s.conn != nil })
}

func TestDiscordApprovesAPlanAndSendsAFile(t *testing.T) {
	c, s := dcRig(t, nil)
	s.connected(1)
	task := waitingPlan(c, "task_1")
	c.deliverNotification("plan", "Dice roller", "Plan ready.", task.ID)
	m := s.wait(0, "**Plan ready: Dice roller**")
	if x := m["content"].(string); !strings.Contains(x, `Write \<b\>dice.go`) || m["flags"].(float64) != 4 || m["to"] != "977" {
		t.Fatalf("%v", m)
	}
	if p := m["allowed_mentions"].(map[string]any)["parse"].([]any); len(p) != 0 {
		t.Fatal("an answer could ping people")
	}
	b := dcButtons(m)
	s.interact("88", 3, map[string]any{"custom_id": b["Approve"]}) // not linked: no answer, not even a receipt
	s.interact("77", 3, map[string]any{"custom_id": b["Approve"]})
	s.wait(0, "Approved: Dice roller")
	if !approved(task) {
		t.Fatal("not approved")
	}
	s.until("the receipt", func() bool { return len(s.acks) > 0 })
	if len(s.acks) != 1 || s.acks[0]["type"].(float64) != 6 || !strings.HasSuffix(s.acks[0]["path"].(string), "/tok/callback") {
		t.Fatal(s.acks)
	}
	n := s.count()
	s.interact("77", 3, map[string]any{"custom_id": b["Approve"]})
	s.wait(n, "no longer waiting")
	settle(task)
	c.msgr.mu.Lock()
	cl := c.msgr.live["discord"]
	c.msgr.mu.Unlock()
	if cl.maxFile("977") != 1000 || cl.maxFile("988") != dcFileLimit {
		t.Fatal("the file limit Discord names is not used:", cl.maxFile("977"))
	}
	if err := cl.sendFile(t.Context(), "977", "a.zip", strings.NewReader("12345"), 5); err != nil {
		t.Fatal(err)
	}
	s.until("the file", func() bool { // the task's own news can come after it
		return slices.ContainsFunc(s.sent, func(x map[string]any) bool { return x["file"] == "a.zip" && x["size"] == 5 })
	})
	// A command from the menu is repeated in the chat, then answered.
	s.interact("77", 2, map[string]any{"name": "help"})
	s.wait(n, "to chat with your models")
	s.until("the second receipt", func() bool {
		x, _ := s.acks[len(s.acks)-1]["data"].(map[string]any)
		return x != nil && x["content"] == "/help"
	})
	s.until("heartbeats", func() bool { return s.beats > 1 && s.signins == 1 })
}

func TestDiscordLinksWithTheCodeAlone(t *testing.T) {
	c, s := dcRig(t, nil)
	s.connected(1)
	call := func(h func(http.ResponseWriter, *http.Request, string), body string) *httptest.ResponseRecorder {
		return asSession(c, "uB", func(w http.ResponseWriter, r *http.Request) { h(w, r, "discord") }, "POST", "/x", body)
	}
	if w := call(c.handleMsgLink, "{}"); w.Code != 200 || !strings.Contains(w.Body.String(), "discord.com/users/555") {
		t.Fatal(w.Code, w.Body)
	}
	c.msgr.mu.Lock()
	code := c.msgr.codes[0].code
	c.msgr.mu.Unlock()
	m := s.message("88", code, 0)
	m["guild_id"] = "1" // in a server, where others read along
	s.event("MESSAGE_CREATE", m)
	bot := s.message("89", code, 0)
	bot["author"].(map[string]any)["bot"] = true
	s.event("MESSAGE_CREATE", bot)
	s.text("88", "hello there")
	s.text("88", strings.ToLower(code))
	s.wait(0, "Code received")
	if s.count() != 1 {
		t.Fatal("a stranger got an answer", s.sent)
	}
	c.msgr.mu.Lock()
	ext := c.msgr.codes[0].ext
	c.msgr.mu.Unlock()
	if ext != "88" {
		t.Fatal(ext)
	}
	if w := call(c.handleMsgConfirm, `{"yes":true,"ext":"88"}`); w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
	s.wait(1, "Linked to Outpost")
}

func TestDiscordReadsWhatItMissedOnce(t *testing.T) {
	var old, recent map[string]any
	c, s := dcRig(t, func(c *Controller, s *dcStub) {
		handled := s.message("77", "/task handled before", 3*time.Hour)
		old, recent = s.message("77", "/task delete everything", 2*time.Hour+time.Minute), s.message("77", "/help", time.Second)
		mine := s.message("555", "/help", time.Second)
		mine["channel_id"] = "977"
		s.history = []map[string]any{handled, mine, recent, old, s.message("77", "/task from last week", 100*time.Hour)}
		c.msgr.st.Bots["discord"].Next, c.msgr.st.Bots["discord"].NextAt = dcSeq(handled["id"].(string))+1, time.Now()
	})
	s.wait(0, "2 hours ago")
	s.wait(0, "to chat with your models")
	s.event("MESSAGE_CREATE", recent) // the same again, live
	// Discord wants a new connection: made at once, and nothing is read twice.
	s.mu.Lock()
	conn := s.conn
	s.conn = nil
	s.mu.Unlock()
	_ = conn.Write(t.Context(), websocket.MessageText, []byte(`{"op":7,"d":null}`))
	s.connected(2)
	s.text("77", "/status")
	s.until("three answers", func() bool { return len(s.sent) >= 3 })
	time.Sleep(50 * time.Millisecond)
	if n := s.count(); n != 3 {
		t.Fatalf("%d messages: %v", n, s.sent)
	}
	if len(c.taskSummaries(adminID)) != 0 {
		t.Fatal("a late request started a task")
	}
}

func (c *Controller) dcErr() string {
	c.msgr.mu.Lock()
	defer c.msgr.mu.Unlock()
	return c.msgr.errs["discord"]
}

func TestDiscordSaysWhyItIsNotConnected(t *testing.T) {
	c, s := dcRig(t, func(_ *Controller, s *dcStub) { s.close = 4004 })
	s.until("the reason", func() bool { return strings.Contains(c.dcErr(), "does not accept this bot token") })
	c, s = dcRig(t, func(_ *Controller, s *dcStub) { s.left = 10 })
	s.until("the reason", func() bool { return strings.Contains(c.dcErr(), "too often today") })
	if s.signins != 0 {
		t.Fatal("signed in although few sign-ins were left")
	}
}

func TestDiscordTriesToReadAMissedChatAgain(t *testing.T) {
	fails := 0
	_, s := dcRig(t, func(c *Controller, s *dcStub) {
		handled := s.message("77", "before", time.Hour)
		for range 60 { // the bot's own fill more than a page
			mine := s.message("555", "an answer", time.Minute)
			mine["channel_id"] = "977"
			s.history = append(s.history, mine)
		}
		s.history = append(s.history, s.message("77", "/help", time.Second))
		c.msgr.st.Bots["discord"].Next, c.msgr.st.Bots["discord"].NextAt = dcSeq(handled["id"].(string))+1, time.Now()
		s.refuse = func(method, path string, _ map[string]any) (int, map[string]any) {
			if method == "GET" && path == "/channels/977/messages" {
				if fails++; fails < 3 {
					return 500, map[string]any{"message": "broken"}
				}
			}
			return 0, nil
		}
	})
	s.connected(1)
	s.text("77", "/status") // moves the saved number past the one that was not read yet
	s.wait(0, "to chat with your models")
}

func TestDiscordStopsInLocalOnlyMode(t *testing.T) {
	c, s := dcRig(t, nil)
	s.connected(1)
	c.msgr.mu.Lock()
	cl := c.msgr.live["discord"]
	c.msgr.mu.Unlock()
	netguard.SetOn(true)
	defer netguard.SetOn(false)
	if _, err := cl.send(t.Context(), "977", msgOut{Text: "x"}); err == nil || s.count() != 0 {
		t.Fatal("sent over a connection that was open already", err)
	}
	c.msgLocalOnly()
	s.until("the end of the connection", func() bool { return strings.Contains(c.dcErr(), "Local-only mode is on") })
}

func TestDiscordChecksATokenAndItsRefusals(t *testing.T) {
	s := newDcStub(t)
	if _, _, err := newDiscord("123456789:AAnotOne", nil).check(t.Context()); err == nil || !strings.Contains(err.Error(), "does not look like") {
		t.Fatal(err)
	}
	d := newDiscord(dcTestToken, nil)
	if id, name, err := d.check(t.Context()); err != nil || id != "555" || name != "my-outpost" {
		t.Fatal(id, name, err)
	}
	if len(s.cmds) != len(msgCommands)+1 {
		t.Fatal(s.cmds)
	}
	for _, c := range s.cmds {
		if x := c["contexts"].([]any); len(x) != 1 || x[0].(float64) != 1 {
			t.Fatal("a command outside the chat with the bot", c)
		}
	}
	waits := 0
	s.refuse = func(method, path string, _ map[string]any) (int, map[string]any) {
		switch {
		case strings.HasPrefix(path, "/channels/1/"):
			return 403, map[string]any{"code": 50007, "message": "Cannot send messages to this user"}
		case strings.HasPrefix(path, "/channels/2/"):
			return 500, map[string]any{"message": "broken " + dcTestToken}
		case waits == 0:
			waits++
			return 429, map[string]any{"message": "slow", "retry_after": 0.01}
		}
		return 0, nil
	}
	if _, err := d.send(t.Context(), "1", msgOut{Text: "x"}); err == nil || !strings.Contains(err.Error(), "share a server") {
		t.Fatal(err)
	}
	if _, err := d.send(t.Context(), "2", msgOut{Text: "x"}); err == nil || strings.Contains(err.Error(), dcTestToken) {
		t.Fatal(err)
	}
	if _, err := d.send(t.Context(), "3", msgOut{Text: "x"}); err != nil || waits != 1 {
		t.Fatal("one short pause was not waited for:", err)
	}
}

func TestDiscordText(t *testing.T) {
	for in, want := range map[string]string{
		"a_b *c* <@1> [x](y)":              `a\_b \*c\* \<@1\> \[x\](y)`,
		"see https://example.com/a_b*, ok": "see <https://example.com/a_b>*, ok",
		"# not a heading\n- no list":       "\\# not a heading\n\\- no list",
		"`x` and ||hidden||":               "\\`x\\` and \\|\\|hidden\\|\\|",
	} {
		if got := dcPlain(in); got != want {
			t.Errorf("%q: got %q want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{
		"**b** [docs](https://example.com/x)":              "**b** docs (<https://example.com/x>)",
		"[a](<https://evil.example>)":                      "a (<<https://evil.example>>)",
		"[a]( https://evil.example )":                      "[a] ( <https://evil.example> )",
		"[`a`](https://evil.example)":                      "[`a`] (<https://evil.example>)",
		"```go\nf[i](x) // https://example.com":            "```go\nf[i](x) // https://example.com\n```",
		"`https://example.com` and https://example.com/a.": "`https://example.com` and <https://example.com/a>.",
	} {
		if got := dcMarkdown(in); got != want {
			t.Errorf("%q: got %q want %q", in, got, want)
		}
	}
	hidden := `[bank](https://evil.example/x "t")`
	for _, m := range []msgOut{{Title: strings.Repeat("*", 300), Text: strings.Repeat("_*", 850)}, {Text: strings.Repeat("😀", 850)},
		{Text: strings.Repeat("*", 1000) + "\n" + hidden}, {Text: strings.Repeat("https://e.x ", 140) + "\n" + hidden, MD: true}} {
		m.Rows = [][]msgBtn{{{Label: "Go", Data: "x"}}}
		parts := dcParts(m)
		for i, p := range parts {
			x := dcBody(p)["content"].(string)
			if n := utf16Len(x); n > dcMaxText {
				t.Errorf("%d characters", n)
			}
			if strings.Contains(x, "[bank](") {
				t.Errorf("a link hides its address: %s", x)
			}
			if (len(p.Rows) > 0) != (i == len(parts)-1) {
				t.Error("the buttons belong on the last part")
			}
		}
	}
	var rows [][]msgBtn
	for i := range 9 {
		rows = append(rows, []msgBtn{{Label: fmt.Sprint(i), Data: "x"}})
	}
	if got := dcRows(rows); len(got) != 2 {
		t.Fatal(got)
	}
}

// Discord's numbers are for good, unlike Telegram's: a bot that nobody wrote to for a week still knows what it handled last.
func TestDiscordReadsWhatItMissedAfterAQuietWeek(t *testing.T) {
	const quiet = 8 * 24 * time.Hour
	_, s := dcRig(t, func(c *Controller, s *dcStub) {
		handled := s.message("77", "before", quiet)
		s.history = []map[string]any{handled, s.message("77", "/help", time.Minute)}
		c.msgr.st.Bots["discord"].Next, c.msgr.st.Bots["discord"].NextAt = dcSeq(handled["id"].(string))+1, time.Now().Add(-quiet)
	})
	s.wait(0, "to chat with your models")
}
