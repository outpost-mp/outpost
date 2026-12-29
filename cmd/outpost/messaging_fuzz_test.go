package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

// Fuzz tests for what Telegram and Discord send in, and for how text is cut and marked up on the way back.

// fuzzMsgClient stands for an app's bot. It refuses what the real app would refuse for its size.
type fuzzMsgClient struct {
	t    *testing.T
	max  int
	mu   sync.Mutex
	over string
}

func (f *fuzzMsgClient) check(context.Context) (string, string, error)         { return "1", "bot", nil }
func (f *fuzzMsgClient) run(context.Context, int64, func(), func(msgIn)) error { return nil }
func (f *fuzzMsgClient) ack(context.Context, msgIn)                            {}
func (f *fuzzMsgClient) typing(context.Context, string)                        {}
func (f *fuzzMsgClient) maxText() int                                          { return f.max }
func (f *fuzzMsgClient) maxFile(string) int64                                  { return 1 << 20 }
func (f *fuzzMsgClient) sendFile(_ context.Context, _, _ string, r io.Reader, _ int64) error {
	_, err := io.Copy(io.Discard, r)
	return err
}
func (f *fuzzMsgClient) send(_ context.Context, _ string, m msgOut) (string, error) {
	if n := utf16Len(m.Title) + utf16Len(m.Text); n > f.max {
		f.mu.Lock()
		f.over = "a message of " + itoa(n) + " units"
		f.mu.Unlock()
	}
	f.buttons(m.Rows)
	return "1", nil
}
func (f *fuzzMsgClient) setButtons(_ context.Context, _, _ string, rows [][]msgBtn) error {
	f.buttons(rows)
	return nil
}
func (f *fuzzMsgClient) buttons(rows [][]msgBtn) {
	for _, r := range rows {
		for _, b := range r {
			if len(b.Data) > 64 {
				f.mu.Lock()
				f.over = "button data of " + itoa(len(b.Data)) + " bytes: " + b.Data
				f.mu.Unlock()
			}
		}
	}
}

// fuzzMsgRig is a controller with account 77 linked, a plan and two questions waiting, and no network: what a
// message would start through the web UI's routes is only answered.
func fuzzMsgRig(t *testing.T, app string) (*Controller, *fuzzMsgClient) {
	c := chatController(t)
	c.projects = map[string]*Project{}
	c.users = []*User{{ID: adminID, Name: "mia", Role: roleAdmin}}
	plan := &Task{ID: "tplan", Owner: adminID, Title: "A plan", Status: "awaiting_approval", Plan: &Plan{Summary: "do it"}}
	ask := &Task{ID: "task", Owner: adminID, Title: "A question", Status: "awaiting_answers", Messages: []TaskMessage{{ID: "m1", Kind: "questions", Questions: []Question{
		{ID: "a", Question: "Which?", Options: []string{"one", strings.Repeat("long ", 20)}, Multi: true},
		{ID: "b", Question: "And?", Options: []string{"yes", "no"}},
		{ID: "c", Question: "Last?", Options: []string{"yes", "no"}},
	}}}}
	c.tasks = map[string]*Task{plan.ID: plan, ask.ID: ask}
	cl := &fuzzMsgClient{t: t, max: 4096}
	if app == "discord" {
		cl.max = 2000
	}
	m := &c.msgr
	m.st.Bots = map[string]*msgBot{app: {}}
	m.st.Links = []*msgLink{{App: app, User: adminID, Ext: "77", To: "77", Name: "Sam"}}
	m.live = map[string]msgClient{app: cl}
	m.mux = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, map[string]string{"id": "x"}) })
	return c, cl
}

// fuzzMsgDrain waits until everything a message queued is done.
func fuzzMsgDrain(t *testing.T, c *Controller, cl *fuzzMsgClient) {
	m := &c.msgr
	end := time.Now().Add(10 * time.Second)
	for {
		m.mu.Lock()
		idle := len(m.queue) == 0 && len(m.busy) == 0
		m.mu.Unlock()
		if idle {
			break
		}
		if time.Now().After(end) {
			t.Fatal("a message is still being handled after 10 s")
		}
		time.Sleep(200 * time.Microsecond)
	}
	cl.mu.Lock()
	defer cl.mu.Unlock()
	if cl.over != "" {
		t.Fatal("the app would refuse " + cl.over)
	}
}

func fuzzAskFP(t *testing.T) string {
	c, _ := fuzzMsgRig(t, "telegram")
	task := c.tasks["task"]
	task.mu.Lock()
	defer task.mu.Unlock()
	_, fp := waitingQuestionsLocked(task)
	return fp[:msgFpLen]
}

func FuzzTelegramUpdates(f *testing.F) {
	const me = `"from":{"id":77,"first_name":"Sam"},"chat":{"id":77,"type":"private"}`
	text := func(s string) string {
		b, _ := json.Marshal(s)
		return `[{"update_id":1,"message":{"message_id":2,"date":9999999999,"text":` + string(b) + `,` + me + `}}]`
	}
	press := func(data string) string {
		b, _ := json.Marshal(data)
		return `[{"update_id":1,"callback_query":{"id":"c","data":` + string(b) + `,"from":{"id":77},"message":{"message_id":2,"chat":{"id":77,"type":"private"}}}}]`
	}
	for _, s := range []string{"hello", "/start ABCDEFGHJK", "/tasks", "/stop", "/task", "/task@bot x", "/unlink", "/status", "/new", "/help", "/" + strings.Repeat("é", 100), "/", "  ", "a\x00b"} {
		f.Add([]byte(text(s)))
	}
	fp := "0123456789ab"
	f.Add([]byte(press("a:tplan:" + fp)))
	f.Add([]byte(press("c:tplan:" + fp)))
	for _, d := range []string{"q", "q:task", "q:task::", "q:task:" + fp + ":-1:0", "q:task:" + fp + ":9999999999999999999:0", "x:tplan", "z:task", "g:nothing", "n:", ":::::::::", "a:", "c:task:"} {
		f.Add([]byte(press(d)))
	}
	f.Add([]byte(`[{"update_id":9223372036854775807,"message":{"date":-9223372036854775808,"text":"x",` + me + `}}]`))
	f.Add([]byte(`[{"update_id":1,"message":{"message_id":2,"date":1,"text":"old",` + me + `,"reply_to_message":{"message_id":1,"text":"Plan ready: x"}}}]`))
	f.Add([]byte(`[{"update_id":1,"message":{"photo":[{}],` + me + `}},{"update_id":2,"callback_query":{"id":"c","data":"x","from":{"id":77}}},{"update_id":3},{}]`))
	f.Add([]byte(`[{"message":{"from":{"id":78},"chat":{"id":78,"type":"private"},"text":"/start ABCDEFGHJK"}}]`))
	f.Fuzz(func(t *testing.T, body []byte) {
		var list []tgUpdate
		if json.Unmarshal(body, &list) != nil || len(list) > 4 {
			return
		}
		c, cl := fuzzMsgRig(t, "telegram")
		for i := range list {
			c.msgHandle("telegram", cl, list[i].in(time.Now()))
			fuzzMsgDrain(t, c, cl)
		}
	})
}

// A press with the right fingerprint reaches the questions themselves.
func FuzzTelegramButtons(f *testing.F) {
	for _, s := range []string{"0:0", "0:1", "0:n", "0:d", "0:w", "0:-1", "0:99999999999999999999", "1:0", "3:0", "-1:0", "0:0:0:0", ""} {
		f.Add(s, s, "my own answer")
	}
	f.Fuzz(func(t *testing.T, one, two, typed string) {
		fp := fuzzAskFP(t)
		c, cl := fuzzMsgRig(t, "telegram")
		// The fingerprint holds nothing that changes between two rigs.
		for _, in := range []msgIn{{Button: "q:task:" + fp + ":" + one}, {Text: typed}, {Button: "q:task:" + fp + ":" + two}} {
			in.Ext, in.To, in.Direct, in.Msg = "77", "77", true, "1"
			c.msgHandle("telegram", cl, in)
			fuzzMsgDrain(t, c, cl)
		}
	})
}

// FuzzDiscordEvent does with one message of the gateway what a session does with it, and with a page of a chat's
// history what catching up does.
func FuzzDiscordEvent(f *testing.F) {
	msg := `"id":"1300000000000000000","channel_id":"77","author":{"id":"77","username":"sam"},"type":0`
	for _, s := range []string{
		`{"op":0,"t":"MESSAGE_CREATE","s":1,"d":{` + msg + `,"content":"hello"}}`,
		`{"op":0,"t":"MESSAGE_CREATE","d":{` + msg + `,"content":"/task x","message_reference":{"message_id":"1"},"referenced_message":{"content":"**Plan ready: x"}}}`,
		`{"op":0,"t":"MESSAGE_CREATE","d":{"id":"18446744073709551615","channel_id":"77","author":{"id":"77"},"content":""}}`,
		`{"op":0,"t":"INTERACTION_CREATE","d":{"id":"1300000000000000000","token":"a/b","type":2,"channel_id":"77","context":1,"user":{"id":"77"},"attachment_size_limit":-1,"data":{"name":"task","options":[{"value":"x"},{"value":1},{}]}}}`,
		`{"op":0,"t":"INTERACTION_CREATE","d":{"id":"1300000000000000000","token":"t","type":3,"channel_id":"77","user":{"id":"77"},"message":{"id":"2"},"data":{"custom_id":"a:tplan:0123456789ab"}}}`,
		`{"op":0,"t":"INTERACTION_CREATE","d":{"id":"1","type":3,"user":null,"data":null}}`,
		`[{"id":"1300000000000000000","author":{"id":"77"},"content":"missed"},{"id":"x","content":null},null]`,
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, frame []byte) {
		c, cl := fuzzMsgRig(t, "discord")
		d := newDiscord("x", func() map[string]dcPlace { return map[string]dcPlace{"77": {}} })
		var ins []msgIn
		add := func(in msgIn, ok bool) {
			if ok {
				ins = append(ins, in)
			}
		}
		var e dcEvent
		var page []dcMessage
		if json.Unmarshal(frame, &e) == nil {
			var m dcMessage
			var i dcInteraction
			switch {
			case e.Type == "MESSAGE_CREATE" && json.Unmarshal(e.Data, &m) == nil:
				add(d.fromMessage(&m))
			case e.Type == "INTERACTION_CREATE" && json.Unmarshal(e.Data, &i) == nil:
				add(d.fromInteraction(&i))
			}
		} else if json.Unmarshal(frame, &page) == nil && len(page) <= 4 {
			for i := range page {
				add(d.fromMessage(&page[i]))
			}
		}
		for _, in := range ins {
			c.msgHandle("discord", cl, in)
			fuzzMsgDrain(t, c, cl)
		}
	})
}

// FuzzMessagingText cuts and marks up a text as an answer of a model is: every part must be small enough for its app.
func FuzzMessagingText(f *testing.F) {
	for _, s := range []string{
		"hello", "```go\nx := 1\n```", "```" + strings.Repeat("😀", 60) + "\n" + strings.Repeat("line\n", 2000),
		strings.Repeat("a", 20000), "x" + strings.Repeat("\u0301", 9000), strings.Repeat("\u200d😀", 4000), strings.Repeat("🇫🇷", 5000),
		strings.Repeat("<", 9000), strings.Repeat("*_`[](", 2000), strings.Repeat("http://a ", 900), strings.Repeat("[a](javascript:b) ", 300),
		strings.Repeat("```\n", 3000), strings.Repeat("\n", 9000), "# **x** `y` [z](w)",
	} {
		f.Add(s, "title", true)
	}
	f.Fuzz(func(t *testing.T, text, title string, md bool) {
		if len(text) > 100_000 || len(title) > 2000 {
			return
		}
		start := time.Now()
		for _, p := range msgSplit(text, msgPart, md) {
			if n := utf16Len(p); n > msgPart+100 {
				t.Fatalf("a part of %d units", n)
			}
		}
		for _, p := range dcParts(msgOut{Title: title, Text: text, MD: md}) {
			if n := utf16Len(dcBody(p)["content"].(string)); n > dcMaxText {
				t.Fatalf("a Discord part of %d units", n)
			}
		}
		tgHTML(text)
		if took := time.Since(start); took > 5*time.Second {
			t.Fatalf("took %s", took)
		}
	})
}
