package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const tgTestToken = "123456789:AAtestTokenForTheStandInServer_0123"

// tgStub is a stand-in for Telegram's servers.
type tgStub struct {
	t       *testing.T
	srv     *httptest.Server
	mu      sync.Mutex
	next    int64
	updates []map[string]any
	sent    []map[string]any // every sendMessage, sendDocument and editMessageReplyMarkup
	msgID   int64
	fail    map[string]int // method -> status to answer
	offs    []int64
	slow    time.Duration // of sendMessage
	sending atomic.Int32
}

func newTgStub(t *testing.T) *tgStub {
	s := &tgStub{t: t, next: 100, fail: map[string]int{}}
	s.srv = httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.srv.Close)
	t.Setenv("OUTPOST_TELEGRAM_URL", s.srv.URL)
	return s
}

func (s *tgStub) serve(w http.ResponseWriter, r *http.Request) {
	token, method, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/bot"), "/")
	answer := func(code int, v any) {
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(v)
	}
	if token != tgTestToken {
		answer(401, map[string]any{"ok": false, "error_code": 401, "description": "Unauthorized"})
		return
	}
	var body map[string]any
	if method == "sendDocument" {
		_ = r.ParseMultipartForm(1 << 20)
		f, h, err := r.FormFile("document")
		body = map[string]any{"chat_id": r.FormValue("chat_id")}
		if err == nil {
			b, _ := io.ReadAll(f)
			body["file"], body["size"] = h.Filename, len(b)
		}
	} else {
		_ = json.NewDecoder(r.Body).Decode(&body)
	}
	s.mu.Lock()
	code := s.fail[method]
	s.mu.Unlock()
	if code != 0 {
		answer(code, map[string]any{"ok": false, "error_code": code, "description": "refused " + token})
		return
	}
	switch method {
	case "getMe":
		answer(200, map[string]any{"ok": true, "result": map[string]any{"id": 123456789, "username": "my_outpost_bot"}})
	case "getUpdates":
		off := int64(body["offset"].(float64))
		s.mu.Lock()
		s.offs = append(s.offs, off)
		s.mu.Unlock()
		for i := 0; ; i++ {
			s.mu.Lock()
			var out []map[string]any
			for _, u := range s.updates {
				if u["update_id"].(int64) >= off {
					out = append(out, u)
				}
			}
			s.mu.Unlock()
			if len(out) > 0 || i > 100 || body["timeout"].(float64) == 0 || r.Context().Err() != nil {
				answer(200, map[string]any{"ok": true, "result": append([]map[string]any{}, out...)})
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	case "sendMessage", "sendDocument", "editMessageReplyMarkup":
		s.mu.Lock()
		slow := s.slow
		s.mu.Unlock()
		s.sending.Add(1)
		time.Sleep(slow)
		s.mu.Lock()
		s.msgID++
		body["method"], body["id"] = method, s.msgID
		s.sent = append(s.sent, body)
		id := s.msgID
		s.mu.Unlock()
		answer(200, map[string]any{"ok": true, "result": map[string]any{"message_id": id}})
	default:
		answer(200, map[string]any{"ok": true, "result": true})
	}
}

func (s *tgStub) push(u map[string]any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.next++
	u["update_id"] = s.next
	s.updates = append(s.updates, u)
}

type tgOpt func(m map[string]any)

func (s *tgStub) text(from int64, text string, opts ...tgOpt) {
	m := map[string]any{"message_id": 5000 + s.next, "date": time.Now().Unix(), "text": text,
		"from": map[string]any{"id": from, "first_name": "Sam", "username": "sam"}, "chat": map[string]any{"id": from, "type": "private"}}
	for _, o := range opts {
		o(m)
	}
	s.push(map[string]any{"message": m})
}

func (s *tgStub) press(from int64, data string) {
	s.push(map[string]any{"callback_query": map[string]any{"id": "cb", "data": data, "from": map[string]any{"id": from, "first_name": "Sam"},
		"message": map[string]any{"message_id": 1, "chat": map[string]any{"id": from, "type": "private"}}}})
}

func (s *tgStub) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.sent)
}

// wait returns the first message after n that has the text.
func (s *tgStub) wait(n int, want string) map[string]any {
	s.t.Helper()
	end := time.Now().Add(10 * time.Second)
	for time.Now().Before(end) {
		s.mu.Lock()
		for _, m := range s.sent[min(n, len(s.sent)):] {
			if x, _ := m["text"].(string); strings.Contains(x, want) {
				s.mu.Unlock()
				return m
			}
		}
		s.mu.Unlock()
		time.Sleep(5 * time.Millisecond)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.t.Fatalf("no message with %q after %d; sent: %v", want, n, s.sent)
	return nil
}

// buttons are the labels and data of a message's buttons.
func buttons(m map[string]any) map[string]string {
	out := map[string]string{}
	mk, _ := m["reply_markup"].(map[string]any)
	rows, _ := mk["inline_keyboard"].([]any)
	for _, r := range rows {
		for _, b := range r.([]any) {
			x := b.(map[string]any)
			d, _ := x["callback_data"].(string)
			if d == "" {
				d, _ = x["url"].(string)
			}
			out[x["text"].(string)] = d
		}
	}
	return out
}

// msgRig is a controller with an admin and Bea, the bot connected, and sam (77) linked to the admin.
func msgRig(t *testing.T) (*Controller, *tgStub) {
	t.Helper()
	s := newTgStub(t)
	c := chatController(t)
	c.tasks, c.projects = map[string]*Task{}, map[string]*Project{}
	c.users = []*User{{ID: adminID, Name: "mia", Role: roleAdmin}, {ID: "uB", Name: "bea", Role: roleUser}}
	enc, err := c.encrypt(tgTestToken)
	if err != nil {
		t.Fatal(err)
	}
	m := &c.msgr
	m.path, m.files = filepath.Join(c.dataDir, "messaging.json"), &c.files
	m.st.Bots = map[string]*msgBot{"telegram": {TokenEnc: enc, ID: "123456789", Name: "my_outpost_bot"}}
	m.st.Links = []*msgLink{{App: "telegram", User: adminID, Ext: "77", To: "77", Name: "Sam"}}
	c.startMessaging()
	t.Cleanup(func() {
		m.mu.Lock()
		m.st = msgState{}
		m.path = ""
		if stop := m.stop["telegram"]; stop != nil {
			stop()
		}
		m.mu.Unlock()
	})
	end := time.Now().Add(5 * time.Second)
	for time.Now().Before(end) {
		m.mu.Lock()
		_, up := m.errs["telegram"]
		live := m.live["telegram"] != nil
		m.mu.Unlock()
		if up && live {
			return c, s
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("the bot did not connect")
	return nil, nil
}

func asSession(c *Controller, uid string, h http.HandlerFunc, method, path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.SetPathValue("app", "telegram")
	c.mu.Lock()
	u := c.activeUserLocked(uid)
	c.mu.Unlock()
	c.withUser(r, u)
	w := httptest.NewRecorder()
	h(w, r)
	return w
}

func (c *Controller) appCall(h func(http.ResponseWriter, *http.Request, string), uid, body string) *httptest.ResponseRecorder {
	return asSession(c, uid, func(w http.ResponseWriter, r *http.Request) { h(w, r, "telegram") }, "POST", "/x", body)
}

func TestMessagingLinksOnlyAfterCodeAndConfirm(t *testing.T) {
	c, s := msgRig(t)
	w := c.appCall(c.handleMsgLink, "uB", "{}")
	var got struct {
		Apps []msgAppView `json:"apps"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &got)
	if w.Code != 200 || got.Apps[0].Pending == nil || got.Apps[0].Pending.Code == "" || got.Apps[0].People != nil {
		t.Fatalf("no code, or a plain user sees everyone: %d %s", w.Code, w.Body)
	}
	code := got.Apps[0].Pending.Code
	if !strings.HasSuffix(got.Apps[0].Pending.URL, "?start="+code) {
		t.Fatal(got.Apps[0].Pending.URL)
	}
	// Strangers get nothing: not for a text, a wrong code, a group, or another bot.
	n := s.count()
	s.text(88, "hello")
	s.text(88, "/start WRONGCODE1")
	s.text(88, "/start "+code, func(m map[string]any) { m["chat"] = map[string]any{"id": -5, "type": "group"} })
	s.text(88, "/start "+code, func(m map[string]any) {
		m["from"] = map[string]any{"id": 88, "is_bot": true}
	})
	if w := c.appCall(c.handleMsgConfirm, "uB", `{"yes":true,"ext":"88"}`); w.Code != 409 {
		t.Fatalf("confirmed before anyone sent the code: %d %s", w.Code, w.Body)
	}
	s.text(88, "/start "+strings.ToLower(code))
	s.wait(n, "Code received")
	if s.count() != n+1 {
		t.Fatalf("strangers were answered: %v", s.sent)
	}
	s.text(99, "/start "+code) // a used code
	s.text(77, "/help")
	s.wait(n, "to chat with your models")
	if w := c.appCall(c.handleMsgConfirm, "uB", `{"yes":true,"ext":"99"}`); w.Code != 409 {
		t.Fatalf("another account was confirmed: %d", w.Code)
	}
	c.msgr.mu.Lock()
	early := c.msgr.linkOfLocked("telegram", "88")
	c.msgr.mu.Unlock()
	if early != nil {
		t.Fatal("linked without a confirmation")
	}
	if w := c.appCall(c.handleMsgConfirm, "uB", `{"yes":true,"ext":"88"}`); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	s.wait(n, "Linked to Outpost as bea")
	if w := c.appCall(c.handleMsgConfirm, "uB", `{"yes":true,"ext":"88"}`); w.Code != 409 {
		t.Fatalf("a code worked twice: %d", w.Code)
	}
	// The same app account cannot be tied to a second person.
	_ = c.appCall(c.handleMsgLink, adminID, "{}")
	c.msgr.mu.Lock()
	for _, k := range c.msgr.codes {
		k.ext, k.code = "88", ""
	}
	c.msgr.mu.Unlock()
	if w := c.appCall(c.handleMsgConfirm, adminID, `{"yes":true,"ext":"88"}`); w.Code != 409 {
		t.Fatalf("one app account for two people: %d", w.Code)
	}
	// A plain user cannot end somebody else's link; an admin can.
	if w := c.appCall(c.handleMsgUnlink, "uB", `{"user":"admin"}`); w.Code != 403 {
		t.Fatalf("%d", w.Code)
	}
	if w := c.appCall(c.handleMsgUnlink, adminID, `{"user":"uB"}`); w.Code != 200 {
		t.Fatalf("%d", w.Code)
	}
	c.msgr.mu.Lock()
	left := c.msgr.linkOfLocked("telegram", "88")
	c.msgr.mu.Unlock()
	b, _ := os.ReadFile(filepath.Join(c.dataDir, "messaging.json"))
	old, _ := os.ReadFile(filepath.Join(c.dataDir, "messaging.json.bak"))
	if left != nil || strings.Contains(string(b)+string(old), `"88"`) || strings.Contains(string(b)+string(old), tgTestToken) {
		t.Fatalf("the link or a readable token stayed: %s %s", b, old)
	}
}

func TestMessagingWrongCodesStopBeingRead(t *testing.T) {
	c, s := msgRig(t)
	_ = c.appCall(c.handleMsgLink, "uB", "{}")
	c.msgr.mu.Lock()
	code := c.msgr.codes[0].code
	c.msgr.mu.Unlock()
	for i := range msgFailMax {
		s.text(88, fmt.Sprintf("/start WRONG%d", i))
	}
	s.text(88, "/start "+code)
	n := s.count()
	s.text(77, "/help")
	s.wait(n, "to chat with your models")
	c.msgr.mu.Lock()
	defer c.msgr.mu.Unlock()
	if c.msgr.codes[0].ext != "" {
		t.Fatal("a guesser's sixth code was read")
	}
}

func TestMessagingApprovesTheShownPlanOnce(t *testing.T) {
	c, s := msgRig(t)
	task := waitingPlan(c, "task_1")
	c.settings.Notify.PublicURL = "https://outpost.example.local"
	c.deliverNotification("plan", "Dice roller", "Plan ready.", task.ID)
	m := s.wait(0, "Plan ready: Dice roller")
	if x := m["text"].(string); !strings.Contains(x, "Write &lt;b&gt;dice.go") || !strings.Contains(x, "go test ./...") {
		t.Fatalf("steps, commands or escaping: %s", x)
	}
	b := buttons(m)
	if b["Open in Outpost"] != "https://outpost.example.local/#/tasks/task_1" || b["Approve"] == "" || len(b["Approve"]) > 64 {
		t.Fatal(b)
	}
	// Somebody else pressing it (77 is the only one linked), then an outdated plan.
	s.press(88, b["Approve"])
	task.mu.Lock()
	task.Plan.Subtasks = append(task.Plan.Subtasks, PlanSubtask{ID: "s2", Title: "More"})
	task.mu.Unlock()
	s.press(77, b["Approve"])
	s.wait(0, "no longer waiting")
	if approved(task) {
		t.Fatal("approved a plan that was not shown")
	}
	n := s.count()
	c.deliverNotification("plan", "Dice roller", "Plan ready.", task.ID)
	b = buttons(s.wait(n, "Plan ready"))
	s.press(77, b["Approve"])
	s.wait(n, "Approved: Dice roller")
	if !approved(task) {
		t.Fatal("not approved")
	}
	n = s.count()
	s.press(77, b["Approve"])
	s.wait(n, "no longer waiting")
	settle(task)
}

func TestMessagingNeverApprovesHeldPlansOrOthersTasks(t *testing.T) {
	c, s := msgRig(t)
	held := waitingPlan(c, "task_h")
	held.HoldReason = "it was asked for by a web page"
	c.deliverNotification("plan", "Dice roller", "Plan ready.", held.ID)
	if b := buttons(s.wait(0, "read and approved in Outpost: it was asked for by a web page")); b["Approve"] != "" {
		t.Fatal("a held plan got a button")
	}
	held.mu.Lock()
	fp := planFingerprintLocked(held)
	held.mu.Unlock()
	n := s.count()
	s.press(77, "a:task_h:"+fp[:msgFpLen])
	s.wait(n, "no longer waiting")
	theirs := waitingPlan(c, "task_b")
	theirs.Owner = "uB"
	theirs.mu.Lock()
	fp = planFingerprintLocked(theirs)
	theirs.mu.Unlock()
	n = s.count()
	for _, d := range []string{"a:task_b:" + fp[:msgFpLen], "c:task_b:" + fp[:msgFpLen], "a:task_b:", "a", "", "x:task_b", "z:task_b"} {
		s.press(77, d)
	}
	s.text(77, "/help")
	s.wait(n, "to chat with your models")
	if approved(held) || approved(theirs) || theirs.Status != "awaiting_approval" {
		t.Fatal("a held plan or somebody else's was touched")
	}
	c.deliverNotification("plan", "Secret of bea", "Plan ready.", theirs.ID) // no link of uB: nobody is told
	time.Sleep(50 * time.Millisecond)
	for _, m := range s.sent {
		if x, _ := m["text"].(string); strings.Contains(x, "Secret of bea") {
			t.Fatal("somebody else's alert")
		}
	}
}

func TestMessagingAsksOneQuestionAtATime(t *testing.T) {
	c, s := msgRig(t)
	task := waitingQuestions(c, "task_q")
	c.deliverNotification("question", "Dice roller", "2 questions", task.ID)
	b := buttons(s.wait(0, "1 of 2. Which language?"))
	n := s.count()
	s.press(77, b["Write my own answer"])
	s.wait(n, "Write your answer now")
	s.text(77, "Rust please")
	b = buttons(s.wait(n, "2 of 2. Which stores?"))
	n = s.count()
	s.press(77, b["SQLite"])
	s.press(77, b["JSON"])
	s.press(77, b["SQLite"])
	s.press(77, b["Done choosing"])
	s.wait(n, "The planner is working on the plan")
	task.mu.Lock()
	last := ""
	for _, m := range task.Messages {
		if m.Kind == "answers" {
			last = m.Text
		}
	}
	marked := task.LinkAnswered
	task.mu.Unlock()
	if last != "Which language? → Rust please\nWhich stores? → JSON" || !marked {
		t.Fatalf("answers %q, waits for approval %v", last, marked)
	}
	settle(task)
}

func TestMessagingLateRequestsAsk(t *testing.T) {
	c, s := msgRig(t)
	s.text(77, "/task delete everything", func(m map[string]any) { m["date"] = time.Now().Add(-3 * time.Hour).Unix() })
	b := buttons(s.wait(0, "3 hours ago"))
	if len(c.taskSummaries(adminID)) != 0 {
		t.Fatal("a late request started a task")
	}
	n := s.count()
	s.press(77, b["No, forget it"])
	s.wait(n, "Forgotten")
	s.press(77, b["Yes, go on"])
	s.wait(n, "no longer has that message")
	if len(c.taskSummaries(adminID)) != 0 {
		t.Fatal("a forgotten request started a task")
	}
}

func TestMessagingChats(t *testing.T) {
	c, s := msgRig(t)
	var specs []InferenceSpec
	var mu sync.Mutex
	fakeInferNode(t, c, "n", &specs, &mu)
	s.text(77, "hello there")
	end := time.Now().Add(10 * time.Second)
	for time.Now().Before(end) && s.count() == 0 {
		time.Sleep(10 * time.Millisecond)
	}
	c.msgr.mu.Lock()
	id := c.msgr.st.Links[0].Chat
	c.msgr.mu.Unlock()
	ch := c.getChat(id)
	if ch == nil || !owns(adminID, ch.Owner) || len(ch.Messages) != 2 || ch.Messages[0].Text != "hello there" {
		t.Fatalf("chat %q: %+v", id, ch)
	}
	if x := s.sent[0]["text"].(string); !strings.Contains(x, ch.Messages[1].Text) {
		t.Fatalf("sent %q, answer %q", x, ch.Messages[1].Text)
	}
	if p, _ := s.sent[0]["link_preview_options"].(map[string]any); p["is_disabled"] != true {
		t.Fatal("addresses in an answer would be opened by Telegram")
	}
	n := s.count()
	s.text(77, "/new")
	s.wait(n, "starts a new chat")
	c.msgr.mu.Lock()
	id = c.msgr.st.Links[0].Chat
	c.msgr.mu.Unlock()
	if id != "" {
		t.Fatal(id)
	}
}

// A message that comes while the answer before it is being sent gets its own answer too.
func TestMessagingAnswersBothOfTwoQuickMessages(t *testing.T) {
	c, s := msgRig(t)
	var specs []InferenceSpec
	var mu sync.Mutex
	fakeInferNode(t, c, "n", &specs, &mu)
	s.mu.Lock()
	s.slow = 400 * time.Millisecond
	s.mu.Unlock()
	s.text(77, "first")
	answered := func() (string, int) {
		c.msgr.mu.Lock()
		id := c.msgr.st.Links[0].Chat
		c.msgr.mu.Unlock()
		ch := c.getChat(id)
		if ch == nil {
			return id, 0
		}
		ch.mu.Lock()
		defer ch.mu.Unlock()
		if ch.Busy != "" {
			return id, 0
		}
		return id, len(ch.Messages)
	}
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if _, n := answered(); n == 2 {
			break
		}
	}
	for s.sending.Load() == 0 {
		time.Sleep(2 * time.Millisecond)
	}
	s.text(77, "second")
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end) && s.count() < 2; time.Sleep(10 * time.Millisecond) {
	}
	_, n := answered()
	c.msgr.mu.Lock()
	wait := c.msgr.st.Links[0].Wait
	c.msgr.mu.Unlock()
	if n != 4 || s.count() != 2 {
		t.Fatalf("%d messages in the chat, %d sent, still waiting for %q", n, s.count(), wait)
	}
}

func TestMessagingRepliesToAForgottenPlanAreNotChat(t *testing.T) {
	c, s := msgRig(t)
	task := waitingPlan(c, "task_1")
	reply := func(m map[string]any) {
		m["reply_to_message"] = map[string]any{"message_id": 9, "text": "Plan ready: Dice roller\nA small"}
	}
	s.text(77, "use rust instead", reply)
	s.wait(0, "too old to reply to")
	s.wait(0, "Plan ready: Dice roller")
	n := s.count()
	s.text(77, "use rust instead", reply, func(m map[string]any) { m["date"] = time.Now().Add(-time.Hour).Unix() })
	b := buttons(s.wait(n, "1 hour ago"))
	s.press(77, b["Yes, go on"])
	s.wait(n, "too old to reply to")
	c.chatMu.Lock()
	defer c.chatMu.Unlock()
	if len(c.chats) != 0 || approved(task) {
		t.Fatal("the planner's message went to a chat")
	}
}

func TestMessagingButtonsPressedWhileOffAskAgain(t *testing.T) {
	c, s := msgRig(t)
	task := waitingPlan(c, "task_1")
	c.deliverNotification("plan", "Dice roller", "Plan ready.", task.ID)
	b := buttons(s.wait(0, "Plan ready"))
	c.msgr.mu.Lock()
	enc := c.msgr.st.Bots["telegram"].TokenEnc
	c.msgr.st.Bots["telegram"].TokenEnc = ""
	c.msgr.stop["telegram"]()
	c.msgr.mu.Unlock()
	for off := false; !off; time.Sleep(5 * time.Millisecond) {
		c.msgr.mu.Lock()
		off = c.msgr.live["telegram"] == nil
		c.msgr.mu.Unlock()
	}
	s.press(77, b["Approve"])
	c.msgr.mu.Lock()
	c.msgr.st.Bots["telegram"].TokenEnc = enc
	c.msgr.mu.Unlock()
	c.msgr.wake.fire()
	s.wait(0, "Press it again")
	if approved(task) {
		t.Fatal("an old press approved the plan")
	}
	n := s.count()
	s.press(77, b["Approve"])
	s.wait(n, "Approved")
	settle(task)
}

func TestMessagingLinksEndWithThePassword(t *testing.T) {
	c, s := msgRig(t)
	w := asSession(c, adminID, c.handleLogoutAll, "POST", "/x", "")
	if w.Code != 200 {
		t.Fatal(w.Code)
	}
	s.wait(0, "you signed out everywhere")
	c.msgr.mu.Lock()
	n := len(c.msgr.st.Links)
	c.msgr.mu.Unlock()
	if n != 0 {
		t.Fatal("the link outlived the sign-ins")
	}
	if r := httptest.NewRequest("POST", "/x", nil); !c.heldPlanBlocked(r.WithContext(context.WithValue(r.Context(), msgUserKey{}, adminID))) {
		t.Fatal("a messaging app may click a held plan away")
	}
}

func TestMessagingUnlinksWhoBlockedTheBot(t *testing.T) {
	c, s := msgRig(t)
	s.mu.Lock()
	s.fail["sendMessage"] = 403
	s.mu.Unlock()
	c.msgAlert("", "node_offline", "Node offline", "gpu-box", "", "")
	c.msgr.mu.Lock()
	defer c.msgr.mu.Unlock()
	if len(c.msgr.st.Links) != 0 || len(c.msgr.late) != 0 {
		t.Fatal("still linked")
	}
}

func TestMessagingSwitchedOffAccountCanDoNothing(t *testing.T) {
	c, s := msgRig(t)
	c.msgr.mu.Lock()
	c.msgr.st.Links = append(c.msgr.st.Links, &msgLink{App: "telegram", User: "uB", Ext: "88", To: "88"})
	c.msgr.mu.Unlock()
	s.text(88, "/tasks")
	s.wait(0, "no tasks yet")
	c.mu.Lock()
	c.users[1].Disabled = true
	c.mu.Unlock()
	n := s.count()
	s.text(88, "/tasks")
	s.text(77, "/help")
	s.wait(n, "to chat with your models")
	if s.count() != n+1 {
		t.Fatal("a switched-off account was answered")
	}
	c.msgForgetUser("uB", "gone")
	c.msgr.mu.Lock()
	defer c.msgr.mu.Unlock()
	if len(c.msgr.st.Links) != 1 {
		t.Fatal("a deleted account kept its link")
	}
}

// The gate is the web UI's: a plain user's request through a messaging app reaches nothing of others.
func TestMessagingCallsPassTheGate(t *testing.T) {
	c := chatController(t)
	c.tasks, c.projects = map[string]*Task{}, map[string]*Project{}
	c.users = []*User{{ID: adminID, Name: "mia", Role: roleAdmin}, {ID: "uB", Name: "bea", Role: roleUser}}
	waitingPlan(c, "task_1")
	s := &msgSess{c: c, u: c.users[1]}
	for path, want := range map[string]int{"/api/tasks/task_1/cancel": 404, "/api/settings": 403, "/api/tasks/task_1/publish": 403} {
		if code, _ := s.msgCall("POST", path, nil, nil); code != want {
			t.Errorf("%s: %d, want %d", path, code, want)
		}
	}
	c.users[1].Disabled = true
	if code, _ := s.msgCall("GET", "/api/tasks", nil, nil); code != 401 {
		t.Errorf("switched off: %d", code)
	}
}

func TestMessagingKeepsAlertsForLater(t *testing.T) {
	c, s := msgRig(t)
	l := *c.msgr.st.Links[0]
	c.msgr.mu.Lock()
	cl := c.msgr.live["telegram"]
	c.msgr.live["telegram"] = &telegram{base: "http://127.0.0.1:1", token: tgTestToken, forms: secretForms(tgTestToken)}
	c.msgr.mu.Unlock()
	task := waitingPlan(c, "task_1")
	for _, e := range []msgLate{{link: l, event: "node_offline", title: "Node offline", text: "gpu-box", at: time.Now()}, {link: l, event: "plan", tasks: task.ID, at: time.Now()}} {
		c.msgSendAlert(e, false)
	}
	c.msgr.mu.Lock()
	kept := len(c.msgr.late)
	c.msgr.live["telegram"] = cl
	c.msgr.mu.Unlock()
	if kept != 2 {
		t.Fatalf("kept %d alerts", kept)
	}
	c.forgetNotices(task.ID)
	c.msgSendLate("telegram")
	s.wait(0, "Sent late")
	for _, m := range s.sent {
		if x, _ := m["text"].(string); strings.Contains(x, "Dice") {
			t.Fatal("a deleted task was named")
		}
	}
}

func TestTelegramErrorsHideTheToken(t *testing.T) {
	s := newTgStub(t)
	s.fail["sendMessage"] = 500
	_, err := newTelegram(tgTestToken).send(t.Context(), "1", msgOut{Text: "x"})
	bad := &telegram{base: "http://127.0.0.1:1", token: tgTestToken, forms: secretForms(tgTestToken)}
	_, err2 := bad.send(t.Context(), "1", msgOut{Text: "x"})
	for _, e := range []error{err, err2} {
		if e == nil || strings.Contains(e.Error(), tgTestToken) || strings.Contains(e.Error(), "AAtest") {
			t.Fatalf("%v", e)
		}
	}
	if _, _, err := newTelegram("../../x").check(t.Context()); err == nil {
		t.Fatal("a token with a path was sent")
	}
	if _, _, err := newTelegram("111111111:" + strings.Repeat("a", 35)).check(t.Context()); err == nil || !strings.Contains(err.Error(), "BotFather") {
		t.Fatal(err)
	}
}

func TestTelegramText(t *testing.T) {
	for in, want := range map[string]string{
		"a **b** `c<d`":            "a <b>b</b> <code>c&lt;d</code>",
		"```go\nx < y **z**\n```":  "<pre>x &lt; y **z**</pre>",
		"[here](https://x.test/a)": "here (https://x.test/a)",
		"# Top":                    "<b>Top</b>",
		"```\nopen":                "<pre>open</pre>",
		"<a href=x>":               "&lt;a href=x&gt;",
	} {
		if got := tgHTML(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
	long := "```go\n" + strings.Repeat("line 😀\n", 2000) + "```\nend"
	parts := msgSplit(long, 1000, true)
	total := 0
	for _, p := range parts {
		if utf16Len(p) > 1010 || strings.Count(p, "```")%2 != 0 {
			t.Fatalf("part of %d units, fences %d", utf16Len(p), strings.Count(p, "```"))
		}
		total += strings.Count(p, "line")
	}
	if total != 2000 {
		t.Fatalf("%d lines arrived", total)
	}
	if one := strings.Join(msgSplit(strings.Repeat("x", 9000), 1000, false), ""); strings.Count(one, "x") != 9000 {
		t.Fatal("a long line lost text")
	}
}
