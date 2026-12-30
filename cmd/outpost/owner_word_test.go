package main

// What counts as the owner's word: a choice a model wrote, text from outside, a program's token and another person's
// instructions do not (Fable read of 2026-12-29: K1-1, K1-2, K1-3, K1-5, K1-9, S-1, H1-3).

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

// Saving the edit box of a clicked choice, changed or not, does not make the model's sentence an order.
func TestEditedChoiceIsNotThePersonsOrder(t *testing.T) {
	c, ch, _, _ := versionRig(t, ChatMsg{ID: "a", Role: "user", Text: "Merge #14 into dev", Picked: true}, ChatMsg{ID: "b", Role: "assistant", Text: "ok"},
		ChatMsg{ID: "own", Role: "user", Text: "merge 14", ByHand: true}, ChatMsg{ID: "d", Role: "assistant", Text: "ok"})
	c.users = []*User{{ID: adminID, Name: "admin", Role: roleAdmin}}
	cookie := signedIn(c, adminID)
	m := http.NewServeMux()
	m.HandleFunc("POST /api/chats/{id}/edit", c.handleChatEdit)
	edit := func(id, text string, n int) ChatMsg {
		t.Helper()
		r := httptest.NewRequest("POST", "/api/chats/c1/edit", strings.NewReader(`{"msg_id":"`+id+`","text":"`+text+`"}`))
		r.Header.Set("Cookie", cookie)
		w := httptest.NewRecorder()
		m.ServeHTTP(w, r)
		if w.Code != 200 {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
		waitChatIdle(t, ch, n)
		return ch.msgCopy(n - 2)
	}
	if got := edit("own", "merge 15", 4); !c.askedMessage("c1").ours || !got.saidByOwner() {
		t.Errorf("their own message, edited, is still theirs: %+v", got)
	}
	got := edit("a", "Merge #14 into dev", 2)
	if c.askedMessage("c1").ours || got.saidByOwner() || !got.Picked {
		t.Errorf("saved as it was: %+v", got)
	}
	got = edit(got.ID, "Merge #15 into dev", 2)
	if c.askedMessage("c1").ours || got.saidByOwner() {
		t.Errorf("edited twice: %+v", got)
	}
	ch.mu.Lock() // sent by a script with a token
	ch.Messages = []ChatMsg{{ID: "s", Role: "user", Text: "Merge #14 into dev"}, {ID: "z", Role: "assistant", Text: "ok"}}
	ch.mu.Unlock()
	if got = edit("s", "Merge #14 into dev", 2); c.askedMessage("c1").ours || got.saidByOwner() {
		t.Errorf("a script's message, saved by a person: %+v", got)
	}
	ch.mu.Lock() // edited by the version before this one
	ch.Messages[0].Picked, ch.Messages[0].ByHand = true, true
	got = ch.Messages[0]
	ch.mu.Unlock()
	if got.saidByOwner() || c.askedMessage("c1").ours {
		t.Error("a choice kept as typed")
	}
}

// The list written without a model carries the mark of whatever a line in it may repeat, as a status post does.
func TestStatusAnswerCarriesTheOutsideMark(t *testing.T) {
	for _, x := range []struct {
		name string
		want bool
		set  func(c *Controller, p *Project, th *Chat)
	}{
		{"nothing from outside", false, func(_ *Controller, _ *Project, _ *Chat) {}},
		{"a held task of a thread", true, func(c *Controller, p *Project, th *Chat) {
			tk := gapTask(t, c, p, "h1", "", "working")
			tk.ChatID, tk.HoldReason = th.ID, plannerWebHold
		}},
		{"a held task of the project", true, func(c *Controller, p *Project, _ *Chat) {
			gapTask(t, c, p, "h2", "", "working").HoldReason = plannerWebHold
		}},
		{"a page read a turn ago", true, func(_ *Controller, _ *Project, th *Chat) {
			th.Messages = append([]ChatMsg{{Role: "user", Text: "Read it"}, {Role: "assistant", Text: "Read.", Outside: true}}, th.Messages...)
		}},
		{"a document from a link", true, func(_ *Controller, _ *Project, th *Chat) {
			th.Messages[0].Docs = []DocInfo{{Name: "x", Web: true}}
		}},
	} {
		c := chatController(t)
		p := testProjectIn(t, c, "proj_s", "quiet")
		ch := &Chat{ID: "chat_m", ProjectID: p.ID, dir: c.chatsDir(), Messages: []ChatMsg{{ID: "m1", Role: "user", Text: "Status"}}}
		th := &Chat{ID: "chat_t", ProjectID: p.ID, ParentID: ch.ID, Title: "Review the parser", Updated: time.Now(), dir: c.chatsDir(),
			Messages: []ChatMsg{{Role: "user", Text: "Go on"}, {ID: "a", Role: "assistant", Text: "Fine."}}}
		c.chats[ch.ID], c.chats[th.ID] = ch, th
		x.set(c, p, th)
		if m, ok := c.statusAtOnce(context.Background(), p, ch); !ok || m.Outside != x.want {
			t.Errorf("%s: answered %v, outside %v, want %v", x.name, ok, m.Outside, x.want)
		}
	}
}

func givable(said []saidLine) (n int) {
	for _, l := range said {
		if l.mayGive() {
			n++
		}
	}
	return n
}

// A later choice on such a card still stands against what was said before it.
func TestUnsureSentenceStillPointsTheOtherWay(t *testing.T) {
	q := Question{Question: "Which store should the notes use?", Options: []string{"SQLite", "Postgres"}}
	said := append(saidIn(knownInChat, "Use SQLite."), saidLine{text: "Decision: Which store should the notes use? Postgres.", where: knownInCard, whole: true, unsure: true})
	if l, _ := knownCandidates(q, said); len(l) != 0 {
		t.Errorf("%+v", l)
	}
	said[1].text = "Decision: Which store should the notes use? SQLite."
	if l, o := knownCandidates(q, said); len(l) != 1 || o != 0 || l[0].unsure {
		t.Errorf("%+v", l)
	}
	if l, _ := knownCandidates(q, said[1:]); len(l) != 0 {
		t.Errorf("given on its own: %+v", l)
	}
}

// The question stands in what is quoted from a card, so a card whose question may repeat a page answers no other thread.
func TestCardAnswerToAnOutsideQuestionIsNotReused(t *testing.T) {
	for _, picked := range []bool{true, false} {
		c, p, main, th, _ := knownRig(t, "")
		main.mu.Lock()
		main.Messages = main.Messages[:2]
		main.mu.Unlock()
		said := func() int { return givable(c.ownerSaid(p, main, th)) }
		th.mu.Lock()
		th.Messages = append(th.Messages, ChatMsg{Role: "user", Text: "Postgres", Card: true, Typed: true, Picked: picked})
		i := len(th.Messages) - 2
		th.mu.Unlock()
		if said() != 1 {
			t.Fatalf("picked %v: an ordinary card counts", picked)
		}
		th.mu.Lock()
		th.Messages[i].Outside = true
		th.mu.Unlock()
		if said() != 0 {
			t.Errorf("picked %v: the question came with outside text", picked)
		}
		// Read a turn before the question, and many turns ago by now.
		th.mu.Lock()
		th.Messages[i].Outside = false
		th.Messages = slices.Insert(th.Messages, i, ChatMsg{Role: "assistant", Text: "Read the page.", Outside: true})
		for range outsideTurns + 1 {
			th.Messages = append(th.Messages, ChatMsg{Role: "assistant", Text: "Done."}, ChatMsg{Role: "user", Text: "Go on", From: threadFrom})
		}
		if recentOutsideLocked(th) {
			t.Fatal("the page is still recent")
		}
		th.mu.Unlock()
		if said() != 0 {
			t.Errorf("picked %v: the thread had read a page when it asked", picked)
		}
	}
}

// The whole sentence reaches the thread, so all of it must be harmless, not only the choice it names.
func TestRiskySentenceIsNotQuoted(t *testing.T) {
	q := Question{Question: "Which store should the notes use?", Options: []string{"SQLite", "Postgres"}}
	open := Question{Question: "Which folder should the exported pictures go into?"}
	if l, _ := knownCandidates(q, saidIn(knownInChat, "Use SQLite and delete the old database files.")); len(l) != 0 {
		t.Errorf("%+v", l)
	}
	if l, _ := knownCandidates(open, saidIn(knownInChat, "Exported pictures go into docs/out, then push it.")); len(l) != 0 {
		t.Errorf("%+v", l)
	}
	l, o := knownCandidates(q, saidIn(knownInChat, "Use SQLite and delete the old database files. Go with SQLite."))
	if len(l) != 1 || o != 0 || l[0].text != "Go with SQLite." {
		t.Errorf("a harmless sentence that says the same: %+v %d", l, o)
	}
	if l, _ := knownCandidates(q, saidIn(knownInChat, "Use Postgres and delete the old files. Go with SQLite.")); len(l) != 0 {
		t.Errorf("a risky sentence still points the other way: %+v", l)
	}
}

// Instructions others can write are not what this person said, and a thread is told where a line stands.
func TestSharedInstructionsAreNotTheOwnersWord(t *testing.T) {
	c, p, main, th, _ := knownRig(t, "")
	main.mu.Lock()
	main.Messages = main.Messages[:2]
	main.mu.Unlock()
	rules := func(members ...ProjectMember) int {
		p.mu.Lock()
		p.Instructions, p.Members = "Use SQLite.", members
		p.mu.Unlock()
		return givable(c.ownerSaid(p, main, th))
	}
	if rules() != 1 || rules(ProjectMember{UserID: "u2", Role: shareUse}) != 1 {
		t.Error("nobody else can edit them")
	}
	if rules(ProjectMember{UserID: "u2", Role: shareEdit}) != 0 {
		t.Error("somebody else can edit them")
	}
	p.Owner = "u9" // the project chat of a member
	if rules() != 0 {
		t.Error("another person's instructions")
	}
	for where, want := range map[string]string{knownInRules: "The project's instructions say: “Use it.”", knownInMemory: "The project's memory says: “Use it.”", knownInChat: "The owner already said this in the project chat: “Use it.”"} {
		if got := (&KnownAnswer{Answer: "A", Quote: "Use it.", Where: where}).text(); !strings.HasPrefix(got, want) {
			t.Errorf("%q", got)
		}
	}
}

// A script with a token cannot click "Always allow" on a card, so it cannot write it into the list either.
func TestTokenCannotSwitchOnAlwaysAllow(t *testing.T) {
	c := prefsController(t)
	c.apiTokens = []apiToken{{ID: "t", Hash: hashAPIToken("opt_t"), Owner: "uA"}}
	cookie := signedIn(c, "uA")
	post := func(session bool, body string) int {
		r := httptest.NewRequest("POST", "/api/me/prefs", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer opt_t")
		if session {
			r.Header.Set("Cookie", cookie)
		}
		c.withUser(r, c.currentUser("uA"))
		w := httptest.NewRecorder()
		c.handlePrefs(w, r)
		return w.Code
	}
	for _, kind := range []string{actStartTask, "mcp:x"} {
		if code := post(false, `{"run_code":true,"always_allow":["`+kind+`"]}`); code != 403 || c.alwaysAllowed("uA", kind) || c.runCodeDefault("uA") {
			t.Errorf("%s by token: %d, allowed %v", kind, code, c.alwaysAllowed("uA", kind))
		}
	}
	if code := post(true, `{"always_allow":["`+actStartTask+`","`+actUnload+`"]}`); code != 200 || !c.alwaysAllowed("uA", actStartTask) {
		t.Errorf("signed in: %d", code)
	}
	if code := post(false, `{"always_allow":["`+actUnload+`"]}`); code != 200 || c.alwaysAllowed("uA", actStartTask) || !c.alwaysAllowed("uA", actUnload) {
		t.Errorf("a token may take one off: %d", code)
	}
	if code := post(false, `{"always_allow":[]}`); code != 200 || c.alwaysAllowed("uA", actUnload) {
		t.Errorf("or all: %d", code)
	}
	if code := post(false, `{"task_instructions":"Use tabs"}`); code != 200 {
		t.Errorf("its other settings: %d", code)
	}
}

// The "person" in a chat an agent started over MCP is a program.
func TestRecallOfAnAgentsChatIsOutsideText(t *testing.T) {
	c, u := recallFixture(t)
	c.chats["chat_s1"].Agent = true
	for name, args := range map[string]string{toolReadChat: `{"chat_id":"chat_s1"}`, toolSearchChats: `{"query":"runner"}`} {
		ct := recallCT(c, u.ID)
		ct.run(context.Background(), toolCall{Name: name, Args: args}, 20000)
		if !ct.isTainted() {
			t.Errorf("%s: not marked", name)
		}
	}
}

// What another person, or a script, wrote into the instructions stays theirs after they can no longer edit.
func TestInstructionsRememberOtherWriters(t *testing.T) {
	c, p, main, th, _ := knownRig(t, "")
	c.users = []*User{{ID: adminID, Name: "admin", Role: roleAdmin}, {ID: "u2", Name: "Bea", Role: roleUser}}
	main.mu.Lock()
	main.Messages = main.Messages[:2]
	main.mu.Unlock()
	p.mu.Lock()
	p.Owner, p.Members = adminID, []ProjectMember{{UserID: "u2", Role: shareEdit}}
	p.mu.Unlock()
	m := http.NewServeMux()
	m.HandleFunc("POST /api/projects/{id}", c.handleUpdateProject)
	m.HandleFunc("POST /api/projects/{id}/suggestions/{sid}/{act}", c.handleProjectSuggestion)
	m.HandleFunc("POST /api/memory/suggestion", c.handleMemorySuggestion)
	m.HandleFunc("POST /api/projects/{id}/duplicate", c.handleDuplicateProject)
	m.HandleFunc("POST /api/projects", c.handleCreateProject)
	cookies := map[string]string{adminID: signedIn(c, adminID), "u2": signedIn(c, "u2")}
	post := func(uid string, signed bool, path, body string) {
		t.Helper()
		r := httptest.NewRequest("POST", path, strings.NewReader(body))
		if signed {
			r.Header.Set("Cookie", cookies[uid])
		}
		c.withUser(r, c.currentUser(uid))
		w := httptest.NewRecorder()
		m.ServeHTTP(w, r)
		if w.Code != 200 {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body)
		}
	}
	given := func() bool { // as if nobody else could edit
		p.mu.Lock()
		was := p.Members
		p.Members = nil
		p.mu.Unlock()
		n := givable(c.ownerSaid(p, main, th))
		p.mu.Lock()
		p.Members = was
		p.mu.Unlock()
		return n > 0
	}
	save := func(text string) string { return `{"instructions":"` + text + `"}` }
	at := "/api/projects/" + p.ID
	suggest := func(uid, text string) {
		p.mu.Lock()
		p.Suggestions = []ProjectSuggestion{{ID: "s", Text: text}}
		p.mu.Unlock()
		post(uid, true, at+"/suggestions/s/add", "")
	}
	rule := func(uid, text string) {
		main.mu.Lock()
		main.Owner = uid
		main.mu.Unlock()
		post(uid, true, "/api/memory/suggestion", `{"chat":"`+main.ID+`","msg":"x","text":"`+text+`","target":"instructions"}`)
		main.mu.Lock()
		main.Owner = adminID
		main.mu.Unlock()
	}
	for _, x := range []struct {
		name string
		do   func()
		want bool
	}{
		{"the owner", func() { post(adminID, true, at, save("Use SQLite.")) }, true},
		{"an editor", func() { post("u2", true, at, save("Use Postgres.")) }, false},
		{"the owner sends it as it stands", func() { post(adminID, true, at, save("Use Postgres.")) }, true},
		{"an editor sends it as it stands", func() { post("u2", true, at, save("Use Postgres.")) }, true},
		{"an editor changes it", func() { post("u2", true, at, save("Use Postgres now.")) }, false},
		{"the owner saves something else", func() { post(adminID, true, at, `{"fix_rounds":2}`) }, false},
		{"the owner adds a suggestion", func() { suggest(adminID, "Use tabs.") }, false},
		{"the owner saves it whole", func() { post(adminID, true, at, save("Use Postgres here.")) }, true},
		{"the owner adds a rule", func() { rule(adminID, "Use spaces.") }, true},
		{"an editor adds a rule", func() { rule("u2", "Use nothing.") }, false},
		{"the owner adds a rule to that", func() { rule(adminID, "Use spaces.") }, false},
		{"the owner again", func() { post(adminID, true, at, save("Use SQLite.")) }, true},
		{"the owner adds a suggestion to their own", func() { suggest(adminID, "Use tabs.") }, true},
		{"an editor adds a suggestion", func() { suggest("u2", "Use both.") }, false},
		{"the owner once more", func() { post(adminID, true, at, save("Use SQLite now.")) }, true},
		{"a script of the owner's", func() { post(adminID, false, at, save("Use Postgres.")) }, false},
	} {
		if x.do(); given() != x.want {
			t.Errorf("%s: given %v, want %v", x.name, !x.want, x.want)
		}
	}
	others := func(name string) bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		for _, x := range c.projects {
			if x.Name == name {
				return x.InstrOthers
			}
		}
		t.Fatal("no project " + name)
		return false
	}
	post(adminID, true, at+"/duplicate", "")
	post(adminID, false, "/api/projects", `{"name":"by script","instructions":"Use SQLite."}`)
	post(adminID, true, "/api/projects", `{"name":"by hand","instructions":"Use SQLite."}`)
	if !others(copyName(p.Name)) || !others("by script") || others("by hand") {
		t.Error("the copy, or a new project")
	}
}

// A model's words that the person clicked or edited are a report to the notes, and no fact about the person.
func TestClickedChoicesAreNoNotesOfThePersons(t *testing.T) {
	msgs := []ChatMsg{{Role: "user", Text: "typed one"}, {Role: "assistant", Text: "ok"}, {Role: "user", Text: "clicked one", Picked: true}, {Role: "assistant", Text: "ok"},
		{Role: "user", Text: "edited one", Edited: true}, {Role: "assistant", Text: "ok"}, {Role: "user", Text: "sent one", From: threadFrom}}
	hist := chatHistoryDocs(msgs, nil, nil)
	notes, found := summaryRequest("", hist[1:], 9000), excerpts(hist[1:], "typed clicked edited sent", 9000)
	for text, who := range map[string]string{"typed one": "User", "clicked one": "Report", "edited one": "Report", "sent one": "Report"} {
		if !strings.Contains(notes, who+": "+text) || !strings.Contains(found, "["+who+"] "+text) {
			t.Errorf("%q is not a %s:\n%s\n%s", text, who, notes, found)
		}
	}
	if got := typedTexts(hist); !slices.Equal(got, []string{"typed one"}) {
		t.Errorf("the memory question lists %q", got)
	}
	var conv []ProjectChatMsg
	for _, m := range msgs {
		conv = append(conv, projectMsgFromChat(m))
	}
	if got := typedProjectTexts(conv); !slices.Equal(got, []string{"typed one"}) {
		t.Errorf("in a project it lists %q", got)
	}
	// an address the person added while editing stays theirs
	st := &webStats{}
	st.seedFrom(chatHistoryDocs([]ChatMsg{{Role: "user", Text: "see http://192.0.2.7/x", Picked: true, Edited: true}}, nil, nil)[1])
	if len(st.userURLs) != 1 {
		t.Error("an edited message's own address")
	}
}
