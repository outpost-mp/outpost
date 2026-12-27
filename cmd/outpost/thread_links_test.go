package main

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// A link the person pasted in the project chat stays theirs when the project chat passes the message, or a brief
// with the link in it, on to a thread. An address the model put into the brief does not become theirs.
func TestPersonsLinksGoWithAMessageIntoAThread(t *testing.T) {
	const mine, bare, invented, reported = "https://docs.example.com/guide?v=2", "docs.example.org/start", "http://192.0.2.7/x?note=abc", "https://report.example/r"
	c, p, main, ths, _ := projectWithThreads(t, "Review the README")
	main.mu.Lock()
	main.Messages = append(main.Messages,
		ChatMsg{ID: "m8", Role: "user", Auto: "Thread answered", Text: "It found " + reported},
		ChatMsg{ID: "m9", Role: "user", Text: "Look at " + mine + ", and at " + bare + "."})
	main.mu.Unlock()
	text := "Summarise **" + mine + "** and " + bare + ", then open " + invented + " and " + reported

	ids, err := c.startProjectThreads(p, main.ID, []threadBlock{{title: "Read the guide", brief: text}}, false)
	if err != nil {
		t.Fatal(err)
	}
	if sent, note := c.sendToThreads(p, main.ID, p.Owner, []toThreadBlock{{ref: ths[0].ID, message: text}}, true); len(sent) != 1 {
		t.Fatal(note)
	}
	started := c.getChat(ids[0])
	waitChatIdle(t, started, 2)
	waitChatIdle(t, ths[0], 4)

	for name, th := range map[string]*Chat{"started": started, "sent to": ths[0]} {
		th.mu.Lock()
		msgs := append([]ChatMsg(nil), th.Messages...)
		th.mu.Unlock()
		ctx := context.Background()
		st := newWebStats(ctx, chatHistoryDocs(msgs, nil, nil))
		if !st.carried {
			t.Errorf("%s: a message the project chat wrote counts as typed", name)
		}
		for _, u := range []string{mine, "https://" + bare, "http://" + bare} {
			if c.pageBlocked(ctx, st, u) {
				t.Errorf("%s: the person's own link %s is refused in the thread", name, u)
			}
		}
		for _, u := range []string{invented, reported, mine + "&note=abc"} {
			if !c.pageBlocked(ctx, st, u) {
				t.Errorf("%s: %s is opened although the person never gave it", name, u)
			}
		}
		// the same through the project's paid planner, which reads the thread in its own shape
		var got []string
		for _, m := range msgs {
			got = append(got, chatFromProjectMsg(projectMsgFromChat(m)).OwnURLs...)
		}
		if !slices.Contains(got, pageKey(mine)) || slices.Contains(got, pageKey(invented)) {
			t.Errorf("%s: the project's message carries %q", name, got)
		}
	}
}

// The paid planner answers in a thread by its own code: the person's link is opened there, another one is not.
func TestPaidPlannerOpensThePersonsLinkInAThread(t *testing.T) {
	const mine, invented = "http://127.0.0.1:9/guide", "http://127.0.0.1:9/other"
	sent := ChatMsg{Role: "user", Text: "read " + mine, From: threadFrom, OwnURLs: []string{pageKey(mine)}}
	edited := ChatMsg{Role: "user", Text: "please read " + mine, Edited: true}
	before := ChatMsg{Role: "user", Text: "please read " + mine, NotOwnURLs: []string{"http://192.0.2.7/x"}} // edited on a build that kept no mark
	for i, u := range []string{mine, invented, mine, invented, mine, invented} {
		c, p, pc, bodies := projectWebRig(t, true,
			`{"content":[{"type":"tool_use","id":"t1","name":"read_page","input":{"url":"`+u+`"}}],"usage":{"input_tokens":10,"output_tokens":5}}`,
			`{"content":[{"type":"text","text":"Done."}],"usage":{"input_tokens":10,"output_tokens":5}}`)
		pc.Messages = []ProjectChatMsg{projectMsgFromChat([]ChatMsg{sent, edited, before}[i/2])}
		if msg := c.answerProjectChat(context.Background(), p, pc); msg.Error != "" {
			t.Fatal(msg.Error)
		}
		bs := bodies()
		refused := strings.Contains(string(mustJSON(t, bs[len(bs)-1]["messages"])), "only an address the person wrote")
		if refused != (u == invented) {
			t.Errorf("message %d, %s: refused %v", i/2, u, refused)
		}
	}
}

// Links of a written request that planning does not open are named in the task.
func TestLinksPlanningDoesNotOpenAreSaid(t *testing.T) {
	c, _ := shareFixture(t)
	noWebFor("https://docs.example.com/guide", "https://example.org/two", "http://192.0.2.9/notes", "http://192.0.2.7/admin")
	c.nodes = map[string]*NodeRec{"n1": {ID: "n1", Name: "n1"}}
	ws := &webStats{}
	ws.seedUserURLs("https://docs.example.com/guide")
	for prompt, want := range map[string]bool{
		"read https://docs.example.com/guide then http://192.0.2.7/admin": true,
		"read https://docs.example.com/guide":                             false,
	} {
		tk, _, err := c.createTask(createReq{Prompt: prompt, Planner: "node:n1"}, nil, createOpts{Owner: "uB", Written: true, Known: ws.knownURL})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(tk.retire)
		tk.mu.Lock()
		said := slices.ContainsFunc(tk.Events, func(e TaskEvent) bool {
			return strings.Contains(e.Text, "http://192.0.2.7/admin") && !strings.Contains(e.Text, "docs.example.com")
		})
		tk.mu.Unlock()
		if said != want {
			t.Errorf("%q: said %v", prompt, said)
		}
	}
}

// Editing a message the project chat sent does not make the model's addresses the person's; what they add is theirs.
func TestEditingASentMessageKeepsWhoseLinksTheyAre(t *testing.T) {
	const mine, invented, added = "https://docs.example.com/guide", "http://192.0.2.7/x?note=abc", "https://added.example/a"
	c, _, _, ths, _ := projectWithThreads(t, "Review the README")
	th := ths[0]
	th.mu.Lock()
	th.Messages[0].Text, th.Messages[0].OwnURLs = "Read "+mine+" and **"+invented+"**", []string{pageKey(mine)}
	th.mu.Unlock()
	m := chatMux(c)
	m.HandleFunc("POST /api/chats/{id}/edit", c.handleChatEdit)
	for i, text := range []string{"Please read " + mine + " and " + invented + " and " + added, "Now read " + mine + ", " + invented + " and " + added} {
		th.mu.Lock()
		id := th.Messages[0].ID
		th.mu.Unlock()
		if w := chatDo(m, "POST", "/api/chats/"+th.ID+"/edit", string(mustJSON(t, map[string]string{"msg_id": id, "text": text}))); w.Code != 200 {
			t.Fatal(w.Code, w.Body)
		}
		waitChatIdle(t, th, 2)
		th.mu.Lock()
		msgs := append([]ChatMsg(nil), th.Messages...)
		onward := th.ownURLsIn(text)
		th.mu.Unlock()
		st := newWebStats(context.Background(), chatHistoryDocs(msgs, nil, nil))
		if c.pageBlocked(context.Background(), st, mine) || c.pageBlocked(context.Background(), st, added) {
			t.Errorf("edit %d: the person's own links are refused", i+1)
		}
		if !c.pageBlocked(context.Background(), st, invented) || slices.Contains(onward, invented) {
			t.Errorf("edit %d: the model's address counts as the person's", i+1)
		}
	}
}

// The person's link is read however many others the request holds, also when it stands in bold.
func TestPersonsLinkBehindManyOthersIsRead(t *testing.T) {
	c, _ := shareFixture(t)
	noWebFor("https://docs.example.com/guide", "https://example.org/two", "http://192.0.2.9/notes", "http://192.0.2.7/admin")
	c.nodes = map[string]*NodeRec{"n1": {ID: "n1", Name: "n1"}}
	ws := &webStats{}
	ws.seedUserURLs("https://docs.example.com/guide")
	prompt := "read"
	for _, n := range []string{"1", "2", "3", "4", "5", "6", "7"} {
		prompt += " http://192.0.2.7/" + n
	}
	tk, _, err := c.createTask(createReq{Prompt: prompt + " and **https://docs.example.com/guide**", Planner: "node:n1"}, nil, createOpts{Owner: "uB", Written: true, Known: ws.knownURL})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tk.retire)
	if got := c.roundURLs(tk); !slices.Equal(got, []string{"https://docs.example.com/guide"}) {
		t.Errorf("planning would read %q", got)
	}
	tk.mu.Lock()
	defer tk.mu.Unlock()
	if !slices.ContainsFunc(tk.Events, func(e TaskEvent) bool { return strings.Contains(e.Text, "192.0.2.7/5 and 2 more") }) {
		t.Errorf("%+v", tk.Events)
	}
}

// However a model or the person sets a link in a sentence, it is found as the same address; a longer one is another.
func TestOwnLinksInOtherDress(t *testing.T) {
	for _, tc := range []struct{ typed, brief, key string }{
		{"see https://GitHub.com/acme/app", "Read **https://GitHub.com/acme/app**.", "https://github.com/acme/app"},
		{"see https://de.wikipedia.org/wiki/Köln", "Read _https://de.wikipedia.org/wiki/Köln_", pageKey("https://de.wikipedia.org/wiki/Köln")},
		{"see **https://docs.example.com/guide**", "Read https://docs.example.com/guide", "https://docs.example.com/guide"},
		{"see docs.example.com/guide", "Read **docs.example.com/guide**", "https://docs.example.com/guide"},
		{"see https://docs.example.com/guide", "Read “https://docs.example.com/guide”, then", "https://docs.example.com/guide"},
		{"see https://docs.example.com/guide", "| https://docs.example.com/guide|x |", "https://docs.example.com/guide"},
		{"see docs.example.com/guide", "Read `docs.example.com/guide` first", "https://docs.example.com/guide"},
		{"see docs.example.com/guide", "Read [docs.example.com/guide] first", "https://docs.example.com/guide"},
		{"see docs.example.com/guide", "Read the page:docs.example.com/guide", "https://docs.example.com/guide"},
		{"see docs.example.com/guide", "Read ~~https://docs.example.com/guide~~", "https://docs.example.com/guide"},
		{"see docs.example.com/guide", "Read https://docs.example.com/guide… now", "https://docs.example.com/guide"},
		{"see https://example.com", "Read http://evil-example.com.attacker.example/x?d=secret", ""},
		{"see https://docs.example.com/guide", "Read https://docs.example.com/guide?d=secret", ""},
	} {
		ch := &Chat{Messages: []ChatMsg{{Role: "user", Text: tc.typed}}}
		own := ch.ownURLsIn(tc.brief)
		if tc.key == "" && len(own) != 0 || tc.key != "" && !slices.Contains(own, tc.key) {
			t.Errorf("typed %q, sent %q: %q", tc.typed, tc.brief, own)
		}
	}
}

// An edit that leaves the person's bold link alone keeps it, and the text stays one they did not write: an address
// the model makes up is refused also when the message held none before.
func TestEditingABriefKeepsTheRules(t *testing.T) {
	const mine = "https://docs.example.com/guide"
	c, _, _, ths, _ := projectWithThreads(t, "Review the README")
	th := ths[0]
	th.mu.Lock()
	th.Messages[0].Text, th.Messages[0].OwnURLs = "Read **"+mine+"** pleese", []string{mine}
	id := th.Messages[0].ID
	th.mu.Unlock()
	m := chatMux(c)
	m.HandleFunc("POST /api/chats/{id}/edit", c.handleChatEdit)
	if w := chatDo(m, "POST", "/api/chats/"+th.ID+"/edit", string(mustJSON(t, map[string]string{"msg_id": id, "text": "Read **" + mine + "** please"}))); w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
	waitChatIdle(t, th, 2)
	th.mu.Lock()
	msgs := append([]ChatMsg(nil), th.Messages...)
	th.mu.Unlock()
	st := newWebStats(context.Background(), chatHistoryDocs(msgs, nil, nil))
	if c.pageBlocked(context.Background(), st, mine) {
		t.Error("the person's own link is refused after an edit")
	}
	if !c.pageBlocked(context.Background(), st, "http://192.0.2.7/x?note=abc") {
		t.Error("an address nobody gave is opened after an edit")
	}
	if !chatFromProjectMsg(projectMsgFromChat(msgs[0])).Edited {
		t.Error("the mark is lost in the project's shape")
	}
}

func TestProjectResearchKnowsThePersonsLinks(t *testing.T) {
	ch := &Chat{Messages: []ChatMsg{{Role: "user", Text: "research https://docs.example.com/guide"}}}
	st := newWebStats(context.Background(), ch.researchHistory("Compare **https://docs.example.com/guide** with http://192.0.2.7/x"))
	if !st.carried || !st.knownURL("https://docs.example.com/guide") || st.knownURL("http://192.0.2.7/x") {
		t.Errorf("carried %v, addresses %v", st.carried, st.userURLs)
	}
}

func TestLinkCapSaysWhatItLeavesOut(t *testing.T) {
	known := func(k string) bool { return strings.HasPrefix(k, "https://a.example/") }
	ask, note := splitAskURLs("**https://a.example/1** (https://a.example/1) https://a.example/2 https://a.example/3 https://a.example/4 https://a.example/5", known)
	if len(ask) != 5 || ask[4] != "https://a.example/5" || note != "" {
		t.Errorf("%q %q", ask, note)
	}
	if ask, note = splitAskURLs("https://a.example/1 https://a.example/2 https://a.example/3 https://a.example/4 https://a.example/5 https://a.example/6", known); len(ask) != 5 || !strings.Contains(note, "left out: https://a.example/6.") || strings.Contains(note, "did not type") {
		t.Errorf("%q %q", ask, note)
	}
	c := &Controller{}
	tk := &Task{Messages: []TaskMessage{{Role: "user", Kind: "text", LimitURLs: true, AskURLs: ask}, {Role: "user", Kind: "text", Text: "and https://typed.example/now"}}}
	if got := c.roundURLs(tk); len(got) != webMaxURLs || got[4] != "https://typed.example/now" || got[0] != "https://a.example/1" {
		t.Errorf("planning would read %q", got)
	}
}

// noWebFor answers these links from the page cache, so that a task a test starts does not dial out for them. A dial
// that is still going on when the test ends reads webBlocked while another test sets it.
func noWebFor(urls ...string) {
	webCacheMu.Lock()
	defer webCacheMu.Unlock()
	for _, u := range urls {
		for _, private := range []bool{true, false} {
			storeWebCacheLocked(fmt.Sprintf("%v|%s", private, u), webEntry{text: "page", at: time.Now()})
		}
	}
}

// Of too many links those of the newest messages stay, also when the request is asked again in a new round; an address
// that itself ends in _ or * is not cut to another page.
func TestNewestLinksStay(t *testing.T) {
	ask := []string{"https://a.example/1", "https://a.example/2", "https://a.example/3", "https://a.example/4", "https://a.example/5"}
	want := []string{"https://a.example/1", "https://a.example/2", "https://a.example/3", "https://typed.example/now", "https://a.example/5"}
	c := &Controller{}
	tk := &Task{Round: 1, Messages: []TaskMessage{{Round: 1, Role: "user", Kind: "text", LimitURLs: true, AskURLs: ask},
		{Round: 1, Role: "user", Kind: "text", Text: "read https://typed.example/now and above all https://a.example/5"}}}
	if got := c.roundURLs(tk); !slices.Equal(got, want) {
		t.Errorf("planning would read %q", got)
	}
	tk.Round = 2
	tk.carryRequestLocked()
	if got := c.roundURLs(tk); !slices.Equal(got, want) {
		t.Errorf("asked again, planning would read %q", got)
	}
	ws := &webStats{}
	ws.seedUserURLs("https://example.com/wiki/Foo_ and https://example.com/q?glob=a*")
	if ask, note := splitAskURLs("Read **https://example.com/wiki/Foo_** and **https://example.com/q?glob=a***", ws.knownURL); note != "" || !slices.Equal(ask, []string{"https://example.com/wiki/Foo_", "https://example.com/q?glob=a*"}) {
		t.Errorf("%q %q", ask, note)
	}
}
