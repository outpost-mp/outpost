package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// Tests for chats that mutation testing (testing/mutate) showed were missing: what the list shows, what a new chat or
// message is refused for, what one answer leaves behind, and what is saved.

// newChatRig is a controller with one ready node that echoes, and the people of accountsRig behind the real routes.
type chatRig struct {
	*accountsRig
	mu    sync.Mutex
	specs []InferenceSpec
}

func newChatRig(t *testing.T) *chatRig {
	t.Helper()
	g := &chatRig{accountsRig: newAccountsRig(t)}
	s := chatController(t)
	c := g.c
	c.conns, c.lastHB, c.lastSeen, c.jobs, c.waiters, c.reserved, c.pipelines, c.cooldown, c.nodes, c.chats, c.models = s.conns, s.lastHB, s.lastSeen, s.jobs, s.waiters, s.reserved, s.pipelines, s.cooldown, s.nodes, s.chats, s.models
	c.settings.MemorySuggestOff, c.settings.ChatClusterToolsOff, c.settings.ChatSkillsOff = true, true, true
	c.tasks, c.projects = map[string]*Task{}, map[string]*Project{}
	c.spendLedger() // as at the controller's start; made on first use, it could land in the test's folder while that is removed
	fakeInferNode(t, c, "n", &g.specs, &g.mu)
	return g
}

// ask sends the node's requests so far away and returns what the next answers are asked with.
func (g *chatRig) asked() []InferenceSpec {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := g.specs
	g.specs = nil
	return out
}

// post makes the call and fails the test unless it has the wanted code; it returns the body.
func (g *chatRig) want(t *testing.T, code int, method, path, body, who string) string {
	t.Helper()
	w := g.call(method, path, body, who)
	if w.Code != code {
		t.Errorf("%s %s %.200s: HTTP %d, want %d: %s", method, path, body, w.Code, code, w.Body)
	}
	return w.Body.String()
}

// start makes a chat and waits for its first answer.
func (g *chatRig) start(t *testing.T, body, who string) *Chat {
	t.Helper()
	ch := g.c.getChat(newChatID(t, g.call("POST", "/api/chats", body, who)))
	waitChatIdle(t, ch, 2)
	return ch
}

func (g *chatRig) list(t *testing.T, query, who string) []map[string]any {
	t.Helper()
	var out []map[string]any
	if err := json.Unmarshal([]byte(g.want(t, 200, "GET", "/api/chats"+query, "", who)), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func listed(list []map[string]any) string {
	var ids []string
	for _, m := range list {
		ids = append(ids, fmt.Sprint(m["id"]))
	}
	return strings.Join(ids, " ")
}

func TestChatListOrderFiltersAndLabels(t *testing.T) {
	g := newChatRig(t)
	c := g.c
	p := testProjectIn(t, c, "proj_a", "Shed")
	p.Owner = "uB"
	testProjectIn(t, c, "proj_x", "Not hers")
	at := time.Now().Add(-time.Hour)
	add := func(ch *Chat) {
		at = at.Add(time.Minute)
		ch.Owner, ch.Updated, ch.dir = firstNonEmpty(ch.Owner, "uB"), at, c.chatsDir()
		c.chats[ch.ID] = ch
	}
	say := func(role, text string) ChatMsg { return ChatMsg{Role: role, Text: text} }
	add(&Chat{ID: "old", Title: "Oldest"})
	add(&Chat{ID: "hidden", Archived: true})
	add(&Chat{ID: "cals", Owner: "uC"})
	add(&Chat{ID: "gone", ProjectID: "deleted"})
	add(&Chat{ID: "main", ProjectID: "proj_a", Created: at})
	add(&Chat{ID: "asks", ProjectID: "proj_a", ParentID: "main", Messages: []ChatMsg{say("user", "x"), say("assistant", "Which **colour?**")}})
	add(&Chat{ID: "busy", ProjectID: "proj_a", ParentID: "main", Busy: "answering", Messages: []ChatMsg{say("user", "x"), say("assistant", "Which?")}})
	add(&Chat{ID: "done", ProjectID: "proj_a", ParentID: "main", Messages: []ChatMsg{say("user", "x"), say("assistant", "Done.")}})
	add(&Chat{ID: "side", ProjectID: "proj_a", Created: at, Messages: []ChatMsg{say("user", "x"), say("assistant", "Shall I?")}})
	add(&Chat{ID: "new", GroupID: "g1", Messages: []ChatMsg{say("user", "x")}})

	for query, want := range map[string]string{"": "new gone old", "?project=none": "new gone old", "?project=all": "new side done busy asks main gone old", "?archived=1": "hidden",
		"?project=proj_a": "side done busy asks main", "?project=proj_a&archived=1": "", "?project=unknown": ""} {
		if got := listed(g.list(t, query, "sB")); got != want {
			t.Errorf("%q: %s, want %s", query, got, want)
		}
	}
	if got := listed(g.list(t, "", "sC")); got != "cals" {
		t.Errorf("Cal sees %s", got)
	}
	marks := map[string]string{}
	for _, m := range g.list(t, "?project=proj_a", "sB") {
		s := ""
		for _, k := range []string{"parent_id", "project_id", "main", "waiting", "archived"} {
			if v, ok := m[k]; ok {
				s += fmt.Sprintf("%s=%v ", k, v)
			}
		}
		marks[m["id"].(string)] = strings.TrimSpace(s)
	}
	for id, want := range map[string]string{"main": "project_id=proj_a main=true", "asks": "parent_id=main project_id=proj_a waiting=true",
		"busy": "parent_id=main project_id=proj_a", "done": "parent_id=main project_id=proj_a", "side": "project_id=proj_a"} {
		if marks[id] != want {
			t.Errorf("%s is shown with %q, want %q", id, marks[id], want)
		}
	}
	plain := g.list(t, "", "sB")
	if m := plain[0]; m["group_id"] != "g1" || m["messages"] != 1.0 || m["archived"] != nil || m["project_id"] != nil || m["parent_id"] != nil {
		t.Errorf("a plain chat: %v", m)
	}
	if m := g.list(t, "?archived=1", "sB")[0]; m["archived"] != true {
		t.Errorf("an archived chat: %v", m)
	}
	for _, m := range g.list(t, "?project=all", "sB") {
		if m["waiting"] != nil {
			t.Errorf("only the page of a project shows who waits: %v", m)
		}
	}
	// Reading one chat.
	if body := g.want(t, 200, "GET", "/api/chats/asks", "", "sB"); !strings.Contains(body, "colour") {
		t.Errorf("one chat: %s", body)
	}
	if !c.chats["asks"].mu.TryLock() {
		t.Fatal("reading a chat left it locked")
	}
	c.chats["asks"].mu.Unlock()
	for _, call := range [][2]string{{"GET", ""}, {"DELETE", ""}, {"POST", "/messages"}, {"POST", "/stop"}, {"GET", "/events"}} {
		if body := g.want(t, 404, call[0], "/api/chats/nothere"+call[1], `{"text":"x"}`, "sA"); !strings.Contains(body, "error") {
			t.Errorf("%v on a chat that is gone: %q", call, body)
		}
	}
	if body := g.want(t, 200, "DELETE", "/api/chats/asks", "", "sB"); !strings.Contains(body, "true") || c.getChat("asks") != nil {
		t.Errorf("deleting: %s", body)
	}
}

func TestNewChatRefusals(t *testing.T) {
	g := newChatRig(t)
	c := g.c
	testProjectIn(t, c, "proj_a", "Shed").Owner = "uB"
	testProjectIn(t, c, "proj_b", "Attic").Owner = "uB"
	c.chats["main"] = &Chat{ID: "main", Owner: "uB", ProjectID: "proj_a", dir: c.chatsDir()}
	c.chats["plain"] = &Chat{ID: "plain", Owner: "uB", dir: c.chatsDir()}
	img := `"images":[{"name":"a.png","type":"image/png","data":"` + onePixelPNG + `"}]`
	for _, tc := range []struct {
		body string
		code int
		say  string
	}{
		{`{"text":`, 400, "could not read this request"},
		{`{"text":" "}`, 400, "type a message first"},
		{`{"text":"` + strings.Repeat("x", maxChatMsgChars+1) + `"}`, 400, "limited to 32000"},
		{`{"text":"help","command":true}`, 400, "starts with /"},
		{`{"text":"hi","node":"planner"}`, 400, "only answers in a project"},
		{`{"text":"hi","skill":"nothere"}`, 400, "no such skill"},
		{`{"text":"hi","project_id":"nothere"}`, 404, "project"},
		{`{"text":"hi","project_id":"proj_b","parent_id":"main"}`, 400, "same project"},
		{`{"text":"hi","parent_id":"plain"}`, 400, "same project"},
		{`{"text":"hi","project_id":"proj_a","parent_id":"nothere"}`, 400, "same project"},
		{`{"text":"hi","docs":[{"name":"a.bin","data":"eA=="}]}`, 400, "a.bin"},
		{`{"text":"hi","node":"n",` + img + `}`, 400, "Vision model"},
	} {
		if body := g.want(t, tc.code, "POST", "/api/chats", tc.body, "sB"); !strings.Contains(body, tc.say) {
			t.Errorf("%.80s: %s", tc.body, body)
		}
		if strings.Contains(tc.body, "project_id") || strings.Contains(tc.body, "parent_id") || strings.Contains(tc.body, "command") {
			continue // for new chats only
		}
		c.chats["plain"].Node = "auto"
		if body := g.want(t, tc.code, "POST", "/api/chats/plain/messages", tc.body, "sB"); !strings.Contains(body, tc.say) {
			t.Errorf("a further message, %.80s: %s", tc.body, body)
		}
	}
	if len(c.chats) != 2 || len(c.chats["plain"].Messages) != 0 {
		t.Errorf("a refused message left something: %d chats, %+v", len(c.chats), c.chats["plain"].Messages)
	}
	// Another person's thread of a project that is hers too.
	c.chats["cals"] = &Chat{ID: "cals", Owner: "uC", ProjectID: "proj_a", dir: c.chatsDir()}
	g.want(t, 400, "POST", "/api/chats", `{"text":"hi","project_id":"proj_a","parent_id":"cals"}`, "sB")
	// The person is at the limit: a clear no, and other chats still work afterwards.
	for i := range maxChats {
		id := fmt.Sprint("c", i)
		c.chats[id] = &Chat{ID: id, Owner: "uB"}
	}
	if body := g.want(t, 400, "POST", "/api/chats", `{"text":"hi"}`, "sB"); !strings.Contains(body, "archive or delete") {
		t.Errorf("at the limit: %s", body)
	}
	done := make(chan struct{})
	go func() { c.getChat("main"); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("after a refused chat no chat can be opened")
	}
}

// onePixelPNG is a whole, tiny picture.
const onePixelPNG = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg=="

func TestNewChatKeepsWhatWasChosen(t *testing.T) {
	g := newChatRig(t)
	c := g.c
	testProjectIn(t, c, "proj_a", "Shed").Owner = "uB"
	long := strings.Repeat("word ", 14)
	ch := g.start(t, `{"text":"  `+long+` ","instructions":"Be brief."}`, "sB")
	if ch.Owner != "uB" || ch.Node != "auto" || ch.Instructions != "Be brief." || ch.RunCode || ch.Agent || ch.NetOpen || ch.ProjectID != "" {
		t.Errorf("a plain chat: %+v", ch)
	}
	if r := []rune(chatTitle(long)); len(r) != 61 || r[60] != '…' || chatTitle(strings.Repeat("é", 60)) != strings.Repeat("é", 60) {
		t.Errorf("a long title: %q", string(r))
	}
	if ch := g.start(t, `{"text":"x","project_id":"inbox"}`, "sB"); ch.ProjectID != "" {
		t.Errorf("the inbox is not a project: %q", ch.ProjectID)
	}
	if ch := g.start(t, `{"text":"x","run_code":true}`, "sB"); !ch.RunCode {
		t.Error("Run code was chosen")
	}
	// Documents without a word: the model is told what to do with them.
	g.asked()
	ch = g.start(t, `{"docs":[{"name":"q.csv","data":"YSxiCjEsMgo="}]}`, "sB")
	if m := ch.Messages[0]; !strings.HasPrefix(m.Text, "Read the attached document") || len(m.Docs) != 1 || m.Docs[0].Name != "q.csv" {
		t.Errorf("only a document: %+v", m)
	}
	if s := g.asked(); len(s) == 0 || !strings.Contains(s[0].Messages[1].Content, "1\t2") {
		t.Errorf("the model did not get the document: %+v", s)
	}
	g.want(t, 200, "POST", "/api/chats/"+ch.ID+"/messages", `{"text":"this too","docs":[{"name":"r.csv","data":"Yyxk"}]}`, "sB")
	waitChatIdle(t, ch, 4)
	if m := ch.Messages[2]; m.Text != "this too" || len(m.Docs) != 1 {
		t.Errorf("a further message with a document: %+v", m)
	}
	// The first conversation of a project is the project chat; threads and later ones are not.
	main := g.start(t, `{"text":"hello","project_id":"proj_a"}`, "sB")
	if main.AutoTitle || c.projects["proj_a"].mainChatID() != main.ID {
		t.Errorf("the project chat: %q, named by the model: %v", c.projects["proj_a"].mainChatID(), main.AutoTitle)
	}
	th := g.start(t, `{"text":"part","project_id":"proj_a","parent_id":"`+main.ID+`"}`, "sB")
	if th.ParentID != main.ID || th.AutoTitle || c.projects["proj_a"].mainChatID() != main.ID {
		t.Errorf("a thread: %+v", th)
	}
	c.removeChat(main.ID)
	if g.start(t, `{"text":"part","project_id":"proj_a"}`, "sB"); c.projects["proj_a"].mainChatID() == main.ID {
		t.Error("a deleted project chat is still the project chat")
	}
}

// A file that cannot be saved is refused with the message, not lost behind it.
func TestAttachingToChatOnAFullDisk(t *testing.T) {
	g := newChatRig(t)
	ch := g.start(t, `{"text":"hello"}`, "sB")
	repair := breakDisk(t, g.c)
	doc := `{"text":"see","docs":[{"name":"q.csv","data":"YSxiCjEsMgo="}]}`
	n := len(g.c.chats)
	for _, path := range []string{"/api/chats", "/api/chats/" + ch.ID + "/messages"} {
		if body := g.want(t, 507, "POST", path, doc, "sB"); !strings.Contains(body, "the attached file cannot be saved now") {
			t.Errorf("%s: %s", path, body)
		}
	}
	if len(g.c.chats) != n || len(ch.Messages) != 2 {
		t.Error("the refused message was kept")
	}
	// Without a file the chat goes on.
	g.want(t, 200, "POST", "/api/chats/"+ch.ID+"/messages", `{"text":"still there?"}`, "sB")
	waitChatIdle(t, ch, 4)
	_ = os.RemoveAll(g.c.dataDir) // what the answer could not put in the old place
	repair()
}

func TestSendingMoreToAChat(t *testing.T) {
	g := newChatRig(t)
	c := g.c
	ch := g.start(t, `{"text":"hello"}`, "sB")
	ch.mu.Lock()
	ch.Archived = true
	ch.mu.Unlock()
	if body := g.want(t, 200, "POST", "/api/chats/"+ch.ID+"/messages", `{"text":"more","node":"n","need":"coding","reply_to":"not a message"}`, "sB"); !strings.Contains(body, "true") {
		t.Errorf("answer %s", body)
	}
	waitChatIdle(t, ch, 4)
	if ch.Node != "n" || ch.Messages[2].ReplyTo != "" || ch.Archived {
		t.Errorf("node %q, reply to %q, archived %v", ch.Node, ch.Messages[2].ReplyTo, ch.Archived)
	}
	g.want(t, 200, "POST", "/api/chats/"+ch.ID+"/messages", `{"text":"and more","reply_to":"`+ch.Messages[0].ID+`"}`, "sB")
	waitChatIdle(t, ch, 6)
	if ch.Node != "n" || ch.Messages[4].ReplyTo != ch.Messages[0].ID {
		t.Errorf("no choice keeps the node: %q; reply to %q", ch.Node, ch.Messages[4].ReplyTo)
	}
	// While an answer is being written the choices of a message that is refused change nothing.
	ch.mu.Lock()
	ch.Busy = "answering"
	ch.mu.Unlock()
	if body := g.want(t, 409, "POST", "/api/chats/"+ch.ID+"/messages", `{"text":"now","node":"auto","need":"coding"}`, "sB"); !strings.Contains(body, "still being written") {
		t.Errorf("busy: %s", body)
	}
	ch.mu.Lock()
	node, need := ch.Node, ch.needOverride
	ch.Busy = ""
	ch.mu.Unlock()
	if node != "n" || need != "" || len(ch.Messages) != 6 {
		t.Errorf("a refused message changed the chat: node %q, need %q, %d messages", node, need, len(ch.Messages))
	}
	// What is on disk is what the page shows.
	c2 := &Controller{dataDir: c.dataDir}
	_ = os.WriteFile(filepath.Join(c.chatsDir(), "notes.txt"), []byte(`{"id":"notes"}`), 0o600)
	_ = os.WriteFile(filepath.Join(c.chatsDir(), "broken.json"), []byte(`{"id":`), 0o600)
	_ = os.WriteFile(filepath.Join(c.chatsDir(), "copy.json"), []byte(`{"id":"`+ch.ID+`"}`), 0o600)
	_ = os.WriteFile(filepath.Join(c.chatsDir(), "empty.json"), []byte(`{"id":"empty","busy":"waiting"}`), 0o600)
	_ = os.Mkdir(filepath.Join(c.chatsDir(), "folder.json"), 0o700)
	c2.loadChats()
	got := c2.getChat(ch.ID)
	if got == nil || len(got.Messages) != 6 || got.Messages[5].Text != ch.Messages[5].Text || got.Busy != "" || len(c2.chats) != 2 || len(c2.getChat("empty").Messages) != 0 {
		t.Errorf("after a restart: %d chats, %+v", len(c2.chats), got)
	}
}

func TestAnswerMarksWhatItLeavesBehind(t *testing.T) {
	g := newChatRig(t)
	c := g.c
	c.settings.KeepCalls = 10
	ch := g.start(t, `{"text":"hello"}`, "sB")
	if a := ch.Messages[1]; len(a.Calls) != 1 || a.Outside || a.Error != "" || a.ID == "" || a.At.IsZero() || ch.cancel != nil {
		t.Errorf("an answer: %+v", a)
	}
	if hits := c.captures.list; len(hits) != 1 || hits[0].ID != ch.Messages[1].Calls[0] {
		t.Errorf("the kept call is not the answer's: %d", len(hits))
	}
	// A message whose text came from outside marks its answer, so the next turns still ask before they act.
	next := func(outside bool) ChatMsg {
		ch.mu.Lock()
		n := len(ch.Messages)
		ch.Messages = append(ch.Messages, ChatMsg{ID: newID("m"), Role: "user", Text: "a report", Outside: outside})
		c.beginAnswerLocked(ch, nil, 0)
		waitChatIdle(t, ch, n+2)
		return ch.Messages[n+1]
	}
	if a := next(true); !a.Outside {
		t.Error("the answer to a text from outside is not marked")
	}
	if a := next(false); a.Outside {
		t.Error("the mark copied itself onto the next answer")
	}
	// Each step of the answer reaches an open page.
	seen := make(chan string, 100)
	var once sync.Once
	hold := func(InferenceSpec) string {
		once.Do(func() {
			ch.mu.Lock()
			seen <- ch.Busy
			ch.mu.Unlock()
		})
		return ""
	}
	fakeInferHold.Store(&hold)
	defer fakeInferHold.Store(nil)
	next(false)
	if s := <-seen; s != "answering" {
		t.Errorf("while the node writes, the chat shows %q", s)
	}
	b, _ := os.ReadFile(filepath.Join(c.chatsDir(), ch.ID+".json"))
	var saved Chat
	if err := json.Unmarshal(b, &saved); err != nil || len(saved.Messages) != len(ch.Messages) || saved.Busy != "" {
		t.Errorf("the finished answer is not on disk: %v, %d messages, %q", err, len(saved.Messages), saved.Busy)
	}
}

// Text the answer reads on the way marks it too.
func TestWebPageMarksTheChatAnswer(t *testing.T) {
	g := newChatRig(t)
	g.c.settings.ChatWebSearch, g.c.settings.ChatSearchWith = true, "local"
	useSearchStubs(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, ddgPage) }))
	calls := func(s InferenceSpec) []WireToolCall {
		if s.Messages[len(s.Messages)-1].Role == "tool" {
			return nil
		}
		return []WireToolCall{toolCallOf("1", "web_search", `{"query":"go"}`)}
	}
	fakeInferTools.Store(&calls)
	defer fakeInferTools.Store(nil)
	ch := g.start(t, `{"text":"what is new in Go?"}`, "sB")
	if a := ch.Messages[1]; !a.Outside || !strings.Contains(a.Text, "go.dev") {
		t.Errorf("an answer from the web is not marked: %+v", a)
	}
	for _, s := range g.asked() {
		if s.Tools == nil && s.Messages[len(s.Messages)-1].Content != chatTitleAsk {
			t.Errorf("a call without the tools: %+v", s.Messages)
		}
	}
}

func TestQuotedMessages(t *testing.T) {
	msgs := []ChatMsg{{ID: "u", Role: "user", Text: "two\nlines"}, {ID: "a", Role: "assistant", Text: "said" + cutOffMark}, {ID: "e", Role: "assistant", Text: " " + cutOffMark}, {ID: "l", Role: "user", Text: strings.Repeat("é", 600)}, {ID: "m", Role: "user", Text: strings.Repeat("é", 601)}}
	for id, want := range map[string]string{"": "", "gone": "", "e": "",
		"u": "(Replying to the user's earlier message:)\n> two\n> lines\n\n",
		"a": "(Replying to the assistant's earlier message:)\n> said\n\n",
		"l": "(Replying to the user's earlier message:)\n> " + strings.Repeat("é", 600) + "\n\n",
		"m": "(Replying to the user's earlier message:)\n> " + strings.Repeat("é", 600) + "…\n\n"} {
		if got := quoteReply(msgs, id); got != want {
			t.Errorf("%q: %q", id, got)
		}
	}
}

func TestHistorySentToTheModel(t *testing.T) {
	load := func(s string) string {
		if s == "lost" {
			return ""
		}
		return "uri:" + s
	}
	doc := func(d DocInfo) string { return "text of " + d.Name }
	show := func(msgs []ChatMsg) string {
		var out []string
		for _, m := range chatHistoryDocs(msgs, load, doc)[1:] {
			out = append(out, fmt.Sprintf("%s:%s%v", m.Role[:1], m.Content, m.Images))
		}
		return strings.Join(out, "|")
	}
	for _, tc := range []struct {
		name string
		msgs []ChatMsg
		want string
	}{
		{"failed and empty answers are left out", []ChatMsg{{Role: "user", Text: "q"}, {Role: "assistant", Text: "half", Error: "stopped"}, {Role: "assistant"}, {Role: "assistant", Text: "a" + cutOffMark}}, "u:q[]|a:a[]"},
		{"a picture without words", []ChatMsg{{Role: "user", Images: []string{"1", "lost", "2"}}}, "u:Describe this image.[uri:1 uri:2]"},
		{"a picture of a failed message takes no place", []ChatMsg{{Role: "user", Text: "q", Images: []string{"1"}}, {Role: "assistant", Text: "x", Error: "e", Images: []string{"a", "b", "c", "d", "e", "f", "g", "h"}}}, "u:q[uri:1]"},
		{"a message that became a task", []ChatMsg{{Role: "user", Text: "build", Tasks: []string{"t"}}, {Role: "assistant", Text: "ok", Tasks: []string{"t"}}},
			"u:build[]|a:(Started as a task; its plan and result are shown to the user below this message.)[]|a:ok[]"},
	} {
		if got := show(tc.msgs); got != tc.want {
			t.Errorf("%s:\n got %s\nwant %s", tc.name, got, tc.want)
		}
	}
	got := show([]ChatMsg{{Role: "user", Text: "q", Docs: []DocInfo{{Name: "a.txt"}}}})
	if !strings.HasPrefix(got, "u:q\n\n") || !strings.Contains(got, "text of a.txt") {
		t.Errorf("a document: %s", got)
	}
	// Only the newest pictures go along.
	var many []ChatMsg
	for i := range chatHistoryImages + 2 {
		many = append(many, ChatMsg{Role: "user", Text: "p", Images: []string{fmt.Sprint(i)}})
	}
	n := 0
	for i, m := range chatHistoryDocs(many, load, doc)[1:] {
		n += len(m.Images)
		if len(m.Images) == 0 != (i < 2) {
			t.Errorf("picture %d: %v", i, m.Images)
		}
	}
	if n != chatHistoryImages {
		t.Errorf("%d pictures sent", n)
	}
	if h := chatHistoryDocs([]ChatMsg{{Role: "user", Text: "q", Docs: []DocInfo{{Name: "a"}}, Images: []string{"1"}}}, nil, nil); h[1].Content != "q" || h[1].Images != nil {
		t.Errorf("without a store: %+v", h[1])
	}
}

func TestHistoryCutToFit(t *testing.T) {
	mk := func(n, size int) []ChatMessage {
		msgs := []ChatMessage{{Role: "system", Content: strings.Repeat("s", 100)}}
		for i := range n {
			msgs = append(msgs, ChatMessage{Role: []string{"user", "assistant"}[i%2], Content: strings.Repeat("x", size)})
		}
		return msgs
	}
	each := 84 + 16
	for _, tc := range []struct{ n, budget, want int }{
		{1, 0, 1}, // the only message always goes
		{21, 100 + 21*each, 1},
		{21, 100 + 21*each - 1, 9}, // one byte short: a whole step of eight goes
		{21, 100 + 13*each, 9},
		{21, 100 + 13*each - 1, 17},
		{21, 100 + 5*each, 17},
		{21, 100 + 5*each - 1, 19}, // the grid would be past the end, so it is finer and the last exchange stays
		{21, 0, 21},
		{4, 0, 3 + 1}, // the last one is an answer: still sent
	} {
		msgs := mk(tc.n, 84)
		if got := fitStart(msgs, tc.budget, tc.budget); got != tc.want {
			t.Errorf("%d messages, room %d: from %d, want %d", tc.n, tc.budget, got, tc.want)
		}
		if got := fitHistory(msgs, tc.budget); len(got) != len(msgs)-tc.want+1 || got[0].Role != "system" {
			t.Errorf("%d messages, room %d: %d sent", tc.n, tc.budget, len(got))
		}
	}
	// Two answers in a row where the cut falls: it starts with the next question.
	msgs := mk(21, 84)
	msgs[9].Role = "assistant"
	if got := fitStart(msgs, 100+20*each, 100+20*each); got != 11 {
		t.Errorf("starts at %d", got)
	}
}
