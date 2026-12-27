package main

import (
	"context"
	"slices"
	"strings"
	"testing"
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
	for _, u := range []string{mine, invented} {
		c, p, pc, bodies := projectWebRig(t, true,
			`{"content":[{"type":"tool_use","id":"t1","name":"read_page","input":{"url":"`+u+`"}}],"usage":{"input_tokens":10,"output_tokens":5}}`,
			`{"content":[{"type":"text","text":"Done."}],"usage":{"input_tokens":10,"output_tokens":5}}`)
		pc.Messages = []ProjectChatMsg{projectMsgFromChat(ChatMsg{Role: "user", Text: "read " + mine, From: threadFrom, OwnURLs: []string{pageKey(mine)}})}
		if msg := c.answerProjectChat(context.Background(), p, pc); msg.Error != "" {
			t.Fatal(msg.Error)
		}
		bs := bodies()
		refused := strings.Contains(string(mustJSON(t, bs[len(bs)-1]["messages"])), "only an address the person wrote")
		if refused != (u == invented) {
			t.Errorf("%s: refused %v", u, refused)
		}
	}
}

// Links of a written request that planning does not open are named in the task.
func TestLinksPlanningDoesNotOpenAreSaid(t *testing.T) {
	c, _ := shareFixture(t)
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
