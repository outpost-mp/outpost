package main

import (
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestTakeOffer(t *testing.T) {
	c := chatController(t)
	ch := &Chat{ID: "chat_o", dir: c.chatsDir()}
	s := offerScope{chat: ch}

	// A marked feature that is off: the marker goes, the card comes.
	text, o := c.takeOffer("I could not check that.\n\n[[offer: web_search]]", s)
	if text != "I could not check that." || o == nil || o.Key != "web_search" || !o.Admin || o.Label == "" {
		t.Fatalf("marked: %q %+v", text, o)
	}
	// No Claude key: turning it on uses the free built-in search, and the card says so.
	if !strings.Contains(o.Hint, "free") {
		t.Fatalf("hint %q", o.Hint)
	}
	// A plain "I can't browse" counts too.
	if _, o := c.takeOffer("As an AI, I don't have the ability to browse the internet.", s); o == nil || o.Key != "web_search" {
		t.Fatalf("phrase: %+v", o)
	}
	// Talking about someone else's internet access does not.
	if _, o := c.takeOffer("The node has no internet access, so install the package offline.", s); o != nil {
		t.Fatalf("false phrase: %+v", o)
	}
	// Unknown keys are removed but offer nothing.
	if text, o := c.takeOffer("ok [[offer: nuke_it]]", s); text != "ok" || o != nil {
		t.Fatalf("unknown: %q %+v", text, o)
	}
	// Run code is offered while it is off in the chat, with or without a node that allows commands: with none, the
	// card says so (and the page then shows the way to the Nodes page).
	if text, o := c.takeOffer("ok [[offer: run_code]]", s); text != "ok" || o == nil || o.Key != "run_code" || o.Admin || !strings.Contains(o.Hint, "No online node allows") {
		t.Fatalf("run_code, no node: %q %+v", text, o)
	}
	ch.RunCode = true
	if _, o := c.takeOffer("ok [[offer: run_code]]", s); o != nil {
		t.Fatalf("run_code already on: %+v", o)
	}
	ch.RunCode = false
	// Already on: nothing to offer.
	c.settings.ChatWebSearch = true
	if _, o := c.takeOffer("[[offer: web_search]]", s); o != nil {
		t.Fatalf("on: %+v", o)
	}
	c.settings.ChatWebSearch = false
	// Not now in this chat: not offered again here.
	ch.OffersDeclined = []string{"web_search"}
	if _, o := c.takeOffer("[[offer: web_search]]", s); o != nil {
		t.Fatalf("declined: %+v", o)
	}
	if p := c.offerPrompt(s); strings.Contains(p, "web_search:") {
		t.Fatalf("prompt after decline: %q", p)
	}
	// Projects: no run_code, ever.
	if _, o := c.takeOffer("[[offer: run_code]]", offerScope{project: &Project{dir: t.TempDir()}}); o != nil {
		t.Fatalf("project run_code: %+v", o)
	}
}

// A small model that answers with only the marker gave no answer: with no card
// to show, the chat says so instead of saving a blank message as a good one.
func TestTakeChatOfferMarkerOnly(t *testing.T) {
	c := chatController(t)
	s := offerScope{chat: &Chat{ID: "chat_m", dir: c.chatsDir()}}
	c.settings.ChatWebSearch = true // already on: the marker offers nothing
	m := ChatMsg{Text: "[[offer: web_search]]"}
	if takeChatOffer(c, &m, s); m.Text != "" || m.Offer != nil || m.Error != emptyAnswerError {
		t.Fatalf("marker only: %+v", m)
	}
	m = ChatMsg{Text: "Here it is. [[offer: web_search]]"}
	if takeChatOffer(c, &m, s); m.Text != "Here it is." || m.Error != "" {
		t.Fatalf("with text: %+v", m)
	}
	c.settings.ChatWebSearch = false // the card is something to show
	m = ChatMsg{Text: "[[offer: web_search]]"}
	if takeChatOffer(c, &m, s); m.Offer == nil || m.Error != "" {
		t.Fatalf("card: %+v", m)
	}
	m = ChatMsg{Think: "hm"} // no text to begin with: answerChatOnce already judged it
	if takeChatOffer(c, &m, s); m.Error != "" {
		t.Fatalf("thinking only: %+v", m)
	}
}

// A small model is not told about switched-off features: it copies the example marker instead of answering.
func TestSmallModelGetsNoOfferPrompt(t *testing.T) {
	for model, want := range map[string]bool{"qwen2.5-coder-0.5b-q4km": false, "qwen3-coder-30b": true} {
		c := chatController(t)
		var specs []InferenceSpec
		var mu sync.Mutex
		fakeInferNode(t, c, "n", &specs, &mu)
		c.mu.Lock()
		hb := *c.peekLiveLocked("n").hb
		hb.LoadedModel = model
		c.liveLocked("n").hb = &hb
		c.mu.Unlock()
		id := newChatID(t, chatDo(chatMux(c), "POST", "/api/chats", `{"text":"List five fruits.","instructions":""}`))
		waitChatIdle(t, c.getChat(id), 2)
		mu.Lock()
		sys := specs[0].Messages[0].Content
		mu.Unlock()
		if got := strings.Contains(sys, "[[offer:"); got != want || !strings.HasPrefix(sys, chatBase()) {
			t.Errorf("%s: offers in the system prompt %v, want %v:\n%s", model, got, want, sys)
		}
	}
}

func TestOfferPrompt(t *testing.T) {
	c := chatController(t)
	ch := &Chat{ID: "chat_p", dir: c.chatsDir()}
	p := c.offerPrompt(offerScope{chat: ch})
	if !strings.Contains(p, "- web_search:") || !strings.Contains(p, "- run_code:") || strings.Contains(p, "- memory:") || !strings.Contains(p, "[[offer: web_search]]") {
		t.Fatalf("prompt %q", p)
	}
	if !strings.Contains(p, "- past_chats:") {
		t.Fatalf("past_chats missing while lookups are off: %q", p)
	}
	c.settings.ChatWebSearch = true
	c.settings.ChatRecall = true
	c.settings.ChatClusterToolsOff, c.settings.ChatSkillsOff = false, false
	ch.RunCode = true
	c.conn.mu.Lock()
	c.conn.loaded, c.conn.items = true, []*Connector{{ID: "cn1", Name: "notes"}}
	c.conn.mu.Unlock()
	if p := c.offerPrompt(offerScope{chat: ch}); p != "" {
		t.Fatalf("nothing off, prompt %q", p)
	}
	// Run code off in the chat: offered, and with a node that allows commands the card has the plain hint.
	ch.RunCode = false
	c.liveLocked("n").conn = &nodeConn{}
	c.nodes["n"].ExecEnabled = true
	if p := c.offerPrompt(offerScope{chat: ch}); !strings.Contains(p, "- run_code:") {
		t.Fatalf("run_code missing: %q", p)
	}
	if _, o := c.takeOffer("[[offer: run_code]]", offerScope{chat: ch}); o == nil || strings.Contains(o.Hint, "No online node") {
		t.Fatalf("run_code with a node: %+v", o)
	}
}

func TestSettingOfferApplyRetriesChat(t *testing.T) {
	c := chatController(t)
	var specs []InferenceSpec
	var mu sync.Mutex
	fakeInferNode(t, c, "n", &specs, &mu)
	c.settings.ChatWebSearch = true // keep the prompt to the one feature under test
	c.settings.MemoryOff = true
	m := mux2(c)
	m.HandleFunc("POST /api/setting-offer", c.handleSettingOffer)
	do := func(path, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		m.ServeHTTP(rec, httptest.NewRequest("POST", path, strings.NewReader(body)))
		return rec
	}
	// The fake node echoes the owner's message, so the marker comes back in the answer.
	rec := do("/api/chats", `{"text":"remember I use Go [[offer: memory]]"}`)
	if rec.Code != 200 {
		t.Fatalf("new chat %d %s", rec.Code, rec.Body)
	}
	id := strings.Split(strings.Split(rec.Body.String(), `"id":"`)[1], `"`)[0]
	ch := c.getChat(id)
	wait := func() {
		for i := 0; i < 300; i++ {
			ch.mu.Lock()
			done := ch.Busy == "" && len(ch.Messages) == 2
			ch.mu.Unlock()
			if done {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("no answer")
	}
	wait()
	mu.Lock()
	sys := specs[0].Messages[0].Content
	mu.Unlock()
	if !strings.Contains(sys, "- memory:") {
		t.Fatalf("system prompt lacks the offer list: %q", sys)
	}
	ans := ch.Messages[1]
	if ans.Offer == nil || ans.Offer.Key != "memory" || strings.Contains(ans.Text, "[[") {
		t.Fatalf("answer %+v", ans)
	}
	// Bad requests change nothing.
	if rec := do("/api/setting-offer", `{"chat":"`+id+`","msg":"`+ans.ID+`","key":"pooling","act":"apply"}`); rec.Code != 400 {
		t.Fatalf("unknown key %d", rec.Code)
	}
	if rec := do("/api/setting-offer", `{"chat":"`+id+`","msg":"`+ans.ID+`","key":"memory","act":"maybe"}`); rec.Code != 400 || !c.settings.MemoryOff {
		t.Fatalf("bad act %d", rec.Code)
	}
	// Apply: memory goes on, the answer is written again with the old one kept as a version.
	rec = do("/api/setting-offer", `{"chat":"`+id+`","msg":"`+ans.ID+`","key":"memory","act":"apply"}`)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"retried":true`) {
		t.Fatalf("apply %d %s", rec.Code, rec.Body)
	}
	if c.settings.MemoryOff {
		t.Fatal("memory still off")
	}
	wait()
	ch.mu.Lock()
	again := ch.Messages[1]
	ch.mu.Unlock()
	if again.ID == ans.ID || again.Offer != nil || len(again.Alts) != 1 || again.Alts[0].Msgs[0].Offer != nil {
		t.Fatalf("retried answer %+v", again)
	}
}

func TestSettingOfferDismissAndProjectApply(t *testing.T) {
	c := chatController(t)
	c.projects = map[string]*Project{}
	ch := &Chat{ID: "chat_d", dir: c.chatsDir(), Messages: []ChatMsg{{ID: "u1", Role: "user", Text: "news?"}, {ID: "a1", Role: "assistant", Text: "off", Offer: &SettingOffer{Key: "web_search"}}}}
	c.chats[ch.ID] = ch
	call := func(body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		c.handleSettingOffer(rec, httptest.NewRequest("POST", "/api/setting-offer", strings.NewReader(body)))
		return rec
	}
	if rec := call(`{"chat":"chat_d","msg":"a1","key":"web_search","act":"dismiss"}`); rec.Code != 200 {
		t.Fatalf("dismiss %d %s", rec.Code, rec.Body)
	}
	if ch.Messages[1].Offer != nil || len(ch.OffersDeclined) != 1 || c.settings.ChatWebSearch {
		t.Fatalf("after dismiss %+v %v", ch.Messages[1], ch.OffersDeclined)
	}
	if rec := call(`{"chat":"nope","msg":"a1","key":"web_search","act":"dismiss"}`); rec.Code != 404 {
		t.Fatalf("no chat %d", rec.Code)
	}

	// A project answer that started a task is not replaced; the setting still goes on.
	p := &Project{ID: "proj_x", dir: t.TempDir()}
	c.projects[p.ID] = p
	pcv := c.projectConvChat(p, true) // the card is on a message of the project's conversation chat
	pcv.Messages = []ChatMsg{{ID: "u", Role: "user", Text: "what is hermes?"}, {ID: "a", Role: "assistant", Text: "off", Tasks: []string{"t1"}, Offer: &SettingOffer{Key: "web_search"}}}
	if rec := call(`{"project":"proj_x","msg":"a","key":"run_code","act":"apply"}`); rec.Code != 400 {
		t.Fatalf("run_code in a project %d", rec.Code)
	}
	rec := call(`{"project":"proj_x","msg":"a","key":"web_search","act":"apply"}`)
	if rec.Code != 200 || strings.Contains(rec.Body.String(), `"retried":true`) {
		t.Fatalf("project apply %d %s", rec.Code, rec.Body)
	}
	if !c.settings.ChatWebSearch || c.settings.ChatSearchWith != "local" || pcv.Messages[1].Offer != nil || len(pcv.Messages) != 2 {
		t.Fatalf("after project apply: %+v %q %+v", c.settings.ChatWebSearch, c.settings.ChatSearchWith, pcv.Messages)
	}
}

// Mark's example (2026-12-12): a node model said it cannot look at previous chats; the card must come up.
func TestPastChatsOffer(t *testing.T) {
	c, _, u := clusterFixture(t)
	s := offerScope{chat: u}
	said := "I **cannot** look at your previous chats — I don't have access to chat history. Each conversation with me starts fresh."
	if _, o := c.takeOffer(said, s); o == nil || o.Key != offerPastChats || o.Admin {
		t.Fatalf("offer for %q: %+v", said, o)
	}
	for _, x := range []string{"I don’t have access to chat history.", "I can’t see our previous conversations.", "Each new conversation starts fresh, so I need the details again.", "I have no memory of our previous conversations."} {
		if _, o := c.takeOffer(x, s); o == nil || o.Key != offerPastChats {
			t.Fatalf("no offer for %q", x)
		}
	}
	for _, x := range []string{"Git keeps the history of previous commits, so look there.", "Each session starts fresh, so put the export in ~/.bashrc.",
		"The server keeps no record of previous sessions after a restart.", "I can't see your other sessions' cookies from here.",
		"I can't access your machine, so check the earlier sessions in journalctl."} {
		if _, o := c.takeOffer(x, s); o != nil {
			t.Fatalf("false phrase %q: %+v", x, o)
		}
	}
	// The project chat path has no chat in its scope, only the person's conversation chat.
	if _, o := c.takeOffer(said, offerScope{project: &Project{dir: t.TempDir()}, declinedFrom: u}); o == nil || o.Key != offerPastChats {
		t.Fatalf("project path: %+v", o)
	}
	m := mux2(c)
	m.HandleFunc("POST /api/setting-offer", c.handleSettingOffer)
	// The card's answer is not the latest, so a click does not start a new answer that outlives the test.
	u.Messages = []ChatMsg{{ID: "m1", Role: "user", Text: "q"}, {ID: "m2", Role: "assistant", Text: "a", Offer: &SettingOffer{Key: offerPastChats}}, {ID: "m3", Role: "user", Text: "later"}}
	click := func(who *User) int {
		r := httptest.NewRequest("POST", "/api/setting-offer", strings.NewReader(`{"chat":"`+u.ID+`","msg":"m2","key":"past_chats","act":"apply"}`))
		c.withUser(r, who)
		rec := httptest.NewRecorder()
		m.ServeHTTP(rec, r)
		return rec.Code
	}
	// An admin cannot switch on someone else's lookups, not even through a card in that person's chat.
	if code := click(c.users[0]); code != 403 || c.chatRecallOn("u1") || c.chatRecallOn(adminID) {
		t.Fatalf("admin click: %d u1=%v admin=%v", code, c.chatRecallOn("u1"), c.chatRecallOn(adminID))
	}
	if code := click(c.users[1]); code != 200 || !c.chatRecallOn("u1") || c.chatRecallOn(adminID) {
		t.Fatalf("owner click: %d u1=%v admin=%v", code, c.chatRecallOn("u1"), c.chatRecallOn(adminID))
	}
	if _, o := c.takeOffer(said, s); o != nil {
		t.Fatalf("offered while on: %+v", o)
	}
}

// Plain users may answer cards in their own conversations: Run code and their own lookups, never a cluster setting,
// and never in someone else's chat. Cluster settings are not even offered in their chats.
func TestSettingOfferWhoMayClick(t *testing.T) {
	c, a, u := clusterFixture(t)
	c.settings.ChatSkillsOff = true
	if _, o := c.takeOffer("[[offer: skills]]", offerScope{chat: u}); o != nil {
		t.Fatalf("a cluster setting offered in a plain user's chat: %+v", o)
	}
	if _, o := c.takeOffer("[[offer: skills]]", offerScope{chat: a}); o == nil || !o.Admin {
		t.Fatalf("skills not offered to the admin: %+v", o)
	}
	m := mux2(c)
	m.HandleFunc("POST /api/setting-offer", c.handleSettingOffer)
	click := func(who *User, chat, key string) int {
		r := httptest.NewRequest("POST", "/api/setting-offer", strings.NewReader(`{"chat":"`+chat+`","msg":"m","key":"`+key+`","act":"apply"}`))
		c.withUser(r, who)
		rec := httptest.NewRecorder()
		m.ServeHTTP(rec, r)
		return rec.Code
	}
	sam := c.users[1]
	if code := click(sam, u.ID, "skills"); code != 403 || !c.settings.ChatSkillsOff {
		t.Fatalf("plain user changed a cluster setting: %d", code)
	}
	if code := click(sam, a.ID, "run_code"); code != 404 || a.RunCode {
		t.Fatalf("plain user answered a card in the admin's chat: %d", code)
	}
	if code := click(sam, u.ID, "run_code"); code != 200 || !u.RunCode {
		t.Fatalf("plain user's own Run code: %d", code)
	}
	if code := click(c.users[0], a.ID, "skills"); code != 200 || c.settings.ChatSkillsOff {
		t.Fatalf("admin turning skills on: %d", code)
	}
}

// Mark (2026-12-12): no card for a tool feature when a small model answered, since it gets no tools anyway; and
// settings a click cannot choose get a card that links to them instead.
func TestOfferSmallModelAndLinkOnly(t *testing.T) {
	c, a, u := clusterFixture(t)
	said := "I cannot look at your previous chats."
	if _, o := c.takeOffer(said, offerScope{chat: u, model: "qwen2.5-1.5b-instruct-q4_k_m.gguf"}); o != nil && o.Key == offerPastChats {
		t.Fatalf("past_chats offered for a small model: %+v", o)
	}
	if _, o := c.takeOffer(said, offerScope{chat: u, model: "qwen3-30b-a3b-q4_k_m.gguf"}); o == nil || o.Key != offerPastChats || o.Link != "set-mem#pref-recall" {
		t.Fatalf("past_chats for a big model: %+v", o)
	}
	c.settings.ChatSkillsOff = false
	if _, o := c.takeOffer("[[offer: connectors]]", offerScope{chat: a}); o == nil || !o.LinkOnly || o.Link == "" {
		t.Fatalf("connectors link card for the admin: %+v", o)
	}
	if _, o := c.takeOffer("[[offer: connectors]]", offerScope{chat: u}); o != nil {
		t.Fatalf("a cluster link card in a plain user's chat: %+v", o)
	}
	c.setSkillOff("u1", "sk1", true)
	if _, o := c.takeOffer("[[offer: skill_off]]", offerScope{chat: u}); o == nil || !o.LinkOnly || o.Link != "#/skills" {
		t.Fatalf("skill_off card: %+v", o)
	}
	m := mux2(c)
	m.HandleFunc("POST /api/setting-offer", c.handleSettingOffer)
	r := httptest.NewRequest("POST", "/api/setting-offer", strings.NewReader(`{"chat":"`+a.ID+`","msg":"m","key":"connectors","act":"apply"}`))
	c.withUser(r, c.users[0])
	rec := httptest.NewRecorder()
	m.ServeHTTP(rec, r)
	if rec.Code != 400 {
		t.Fatalf("a link-only card was applied: %d", rec.Code)
	}
}

// An offer's link names a Settings section and an element in it ("set-chat#set-chatweb"). Settings shows
// one section at a time, so the element must sit inside that section or the link lands on a page without it.
func TestOfferLinksPointIntoTheirSection(t *testing.T) {
	b, err := webFS.ReadFile("web/index.html")
	if err != nil {
		t.Fatal(err)
	}
	html := string(b)
	for _, o := range settingOffers {
		sec, el, ok := strings.Cut(o.link, "#")
		if !ok || sec == "" {
			continue // a page link such as "#/skills"
		}
		at := strings.Index(html, `id="`+sec+`"`)
		if at < 0 {
			t.Errorf("%s: no section %q in index.html", o.key, sec)
			continue
		}
		rest := html[at:]
		if end := strings.Index(rest[1:], `<section class="set-sec"`); end >= 0 {
			rest = rest[:end+1]
		}
		if !strings.Contains(rest, `id="`+el+`"`) {
			t.Errorf("%s: %q is not inside section %q", o.key, el, sec)
		}
	}
}

// Chats made before a person's instructions applied to every chat hold a copy of them. When the person
// changes theirs, the copies are cleared so the old text is not sent as well; a chat's own text stays.
func TestChangedInstructionsDropOldCopies(t *testing.T) {
	c := testController(t)
	copyCh := &Chat{ID: "c_copy", Instructions: "Answer in German."}
	ownCh := &Chat{ID: "c_own", Instructions: "Use short sentences."}
	c.chats = map[string]*Chat{copyCh.ID: copyCh, ownCh.ID: ownCh}
	c.dropCopiedChatInstr("", "Answer in German.")
	if copyCh.Instructions != "" || ownCh.Instructions != "Use short sentences." {
		t.Fatalf("copy %q, own %q", copyCh.Instructions, ownCh.Instructions)
	}
}

// An answer that started a task or wrote to a thread is not made again when its card is clicked: it would do so twice.
func TestSettingOfferDoesNotRepeatWork(t *testing.T) {
	for name, m := range map[string]ChatMsg{
		"task":    {Tasks: []string{"t1"}},
		"thread":  {Threads: []string{"chat_t"}},
		"sent to": {Threads: []string{"chat_t"}, SentTo: []string{"chat_t"}},
		"neither": {},
	} {
		c := chatController(t)
		c.lives = hbLives(map[string]*Heartbeat{}) // an answer that is made again ends at once
		m.ID, m.Role, m.Text, m.Offer = "a", "assistant", "Started:", &SettingOffer{Key: "web_search"}
		ch := &Chat{ID: "chat_a", Owner: "admin", dir: t.TempDir(), Messages: []ChatMsg{{ID: "u", Role: "user", Text: "Review the parser."}, m}}
		c.chats[ch.ID] = ch
		if again := c.chatOfferDone(ch, "a", "web_search", true); again != (name == "neither") {
			t.Errorf("%s: answered again: %v", name, again)
		}
		waitChatIdle(t, ch, 2)
		if ch.msgCopy(1).Offer != nil {
			t.Errorf("%s: the card is still there", name)
		}
	}
}
