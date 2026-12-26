package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Tests for versions, branches, reactions, titles, summaries, warming, the web look-up and the disk use of chats that
// mutation testing (testing/mutate) showed were missing.

// onDisk is the chat as a restarted controller would read it.
func onDisk(t *testing.T, c *Controller, id string) *Chat {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(c.chatsDir(), id+".json"))
	if err != nil {
		t.Fatal(err)
	}
	ch := &Chat{}
	if err := json.Unmarshal(b, ch); err != nil {
		t.Fatal(err)
	}
	return ch
}

func putChat(c *Controller, ch *Chat) *Chat {
	ch.dir = c.chatsDir()
	if ch.Created.IsZero() {
		ch.Created = time.Now()
		ch.Updated = ch.Created
	}
	c.chatMu.Lock()
	c.chats[ch.ID] = ch
	c.chatMu.Unlock()
	return ch
}

func TestVersionCallsRefuseAndSave(t *testing.T) {
	g := newChatRig(t)
	ch := g.start(t, `{"text":"one"}`, "sB")
	q, a := ch.Messages[0].ID, ch.Messages[1].ID
	at := "/api/chats/" + ch.ID
	for _, tc := range []struct {
		code       int
		path, body string
		say        string
	}{
		{400, "/edit", `{`, msgBadRequest},
		{400, "/edit", `{"msg_id":"` + q + `","text":"  "}`, "type a message first"},
		{400, "/edit", `{"msg_id":"` + q + `","text":"` + strings.Repeat("x", maxChatMsgChars+1) + `"}`, "at most"},
		{404, "/edit", `{"msg_id":"` + a + `","text":"x"}`, "message"},
		{404, "/edit", `{"msg_id":"nope","text":"x"}`, "message"},
		{404, "/regenerate", `{"msg_id":"` + q + `"}`, "answer"},
		{404, "/regenerate", `{"msg_id":"nope"}`, "answer"},
		{404, "/version", `{"msg_id":"nope","ver":0}`, "version"},
		{404, "/version", `{"msg_id":"` + q + `","ver":1}`, "version"},
		{404, "/version", `{"msg_id":"` + q + `","ver":-1}`, "version"},
		{404, "/branch", `{"msg_id":"nope"}`, "message"},
		{404, "/react", `{"msg_id":"` + q + `","react":"👍"}`, "answer"},
		{404, "/react", `{"msg_id":"nope","react":"👍"}`, "answer"},
		{400, "/react", `{"msg_id":"` + a + `","react":"🦆"}`, "not one of the choices"},
	} {
		if out := g.want(t, tc.code, "POST", at+tc.path, tc.body, "sB"); !strings.Contains(out, tc.say) {
			t.Errorf("%s %.60s: %s", tc.path, tc.body, out)
		}
	}
	ch.mu.Lock()
	ch.Busy = "answering"
	ch.mu.Unlock()
	for path, id := range map[string]string{"/edit": q, "/regenerate": a, "/version": q} {
		if out := g.want(t, 409, "POST", at+path, `{"msg_id":"`+id+`","text":"x"}`, "sB"); !strings.Contains(out, "still being written") {
			t.Errorf("%s while busy: %s", path, out)
		}
	}
	ch.mu.Lock()
	ch.Busy = ""
	if len(ch.Messages) != 2 || ch.Messages[0].Text != "one" || len(ch.Messages[0].Alts) != 0 {
		t.Errorf("a refused call changed the chat: %+v", ch.Messages)
	}
	ch.mu.Unlock()

	// A node picked for this answer stays the chat's choice; leaving it out keeps the choice.
	g.want(t, 200, "POST", at+"/edit", `{"msg_id":"`+q+`","text":"uno","node":"n"}`, "sB")
	waitChatIdle(t, ch, 2)
	if ch.Node != "n" {
		t.Errorf("node %q", ch.Node)
	}
	g.want(t, 200, "POST", at+"/edit", `{"msg_id":"`+ch.Messages[0].ID+`","text":"eins"}`, "sB")
	waitChatIdle(t, ch, 2)
	if ch.Node != "n" {
		t.Errorf("the choice was lost: %q", ch.Node)
	}
	// The version switched to is what is there after a restart, with every other version.
	before := ch.Updated
	g.want(t, 200, "POST", at+"/version", `{"msg_id":"`+ch.Messages[0].ID+`","ver":0}`, "sB")
	d := onDisk(t, g.c, ch.ID)
	if d.Messages[0].Text != "one" || d.Messages[0].Ver != 0 || len(d.Messages[0].Alts) != 2 || !d.Updated.After(before) {
		t.Errorf("saved: %q ver %d alts %d", d.Messages[0].Text, d.Messages[0].Ver, len(d.Messages[0].Alts))
	}
	var order []string
	for v := 0; v < 3; v++ {
		g.want(t, 200, "POST", at+"/version", fmt.Sprintf(`{"msg_id":%q,"ver":%d}`, ch.Messages[0].ID, v), "sB")
		if ch.Messages[0].Ver != v {
			t.Errorf("version %d says it is %d", v, ch.Messages[0].Ver)
		}
		order = append(order, ch.Messages[0].Text+"/"+ch.Messages[1].Text)
	}
	if got := strings.Join(order, " "); got != "one/echo: one uno/echo: uno eins/echo: eins" {
		t.Errorf("versions: %s", got)
	}
	// Regenerating for another kind of model, and on another choice of node.
	g.want(t, 200, "POST", at+"/regenerate", `{"msg_id":"`+ch.Messages[1].ID+`","node":"auto","need":"poetry"}`, "sB")
	waitChatIdle(t, ch, 2)
	if ch.Node != "auto" || ch.needOverride != "" {
		t.Errorf("node %q, need %q", ch.Node, ch.needOverride)
	}
	g.want(t, 200, "POST", at+"/instructions", `{"instructions":" Be brief. "}`, "sB")
	if d := onDisk(t, g.c, ch.ID); d.Instructions != "Be brief." || g.c.settings.ChatInstructions != "" {
		t.Errorf("instructions %q, everyone's %q", d.Instructions, g.c.settings.ChatInstructions)
	}
}

func TestInstructionsAreClippedAndTrimmed(t *testing.T) {
	if s := clipChatInstructions(strings.Repeat("é", maxChatInstructions+5)); s != strings.Repeat("é", maxChatInstructions) {
		t.Errorf("%d characters kept", len([]rune(s)))
	}
	c := chatController(t)
	if p := c.chatSystemPrompt(" \n ", ""); strings.Contains(p, "for this chat") {
		t.Error("empty instructions are announced")
	}
	if p := c.chatSystemPrompt("  Hi  ", ""); !strings.HasSuffix(strings.TrimSpace(p), "for this chat:\nHi") && !strings.Contains(p, "for this chat:\nHi") {
		t.Errorf("%q", p)
	}
}

// The branch was made without the file, and looked whole until the first chat was gone.
func TestBranchWhoseFilesCannotBeCopied(t *testing.T) {
	g := newChatRig(t)
	src := putChat(g.c, &Chat{ID: "src", Owner: "uB", Messages: []ChatMsg{
		{ID: "u1", Role: "user", Text: "q", Images: []string{"gone.png"}, Docs: []DocInfo{{Name: "d.pdf", File: "d.txt"}}}}})
	const branch = `{"msg_id":"u1"}`
	g.want(t, 200, "POST", "/api/chats/src/branch", branch, "sB") // a file that is no longer there is no reason
	chats := len(g.c.allChats())
	if err := os.MkdirAll(filepath.Join(src.docsDir(), "d.txt"), 0o700); err != nil { // cannot be read
		t.Fatal(err)
	}
	if body := g.want(t, 507, "POST", "/api/chats/src/branch", branch, "sB"); !strings.Contains(body, "no branch was made") {
		t.Error(body)
	}
	if n := len(g.c.allChats()); n != chats {
		t.Errorf("%d chats, had %d", n, chats)
	}
}

func TestBranchTakesItsFilesAlong(t *testing.T) {
	g := newChatRig(t)
	c := g.c
	src := putChat(c, &Chat{ID: "src", Owner: "uB", Title: "Plot", Messages: []ChatMsg{
		{ID: "u1", Role: "user", Text: "q", Images: []string{"a.png"}, Docs: []DocInfo{{Name: "d.pdf", File: "d.txt", Orig: "d.pdf"}, {Name: "e", File: "e.txt"}}},
		{ID: "a1", Role: "assistant", Text: "r", Alts: []ChatAlt{{Msgs: []ChatMsg{{Text: "old"}}}}, Ver: 1, Runs: []CodeRun{{Files: []RunFile{{Name: "p", File: "p.png"}}}}},
		{ID: "u2", Role: "user", Text: "later", Images: []string{"b.png"}}}})
	put := func(dir, name string) {
		os.MkdirAll(dir, 0o700)
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	put(src.imagesDir(), "a.png")
	put(src.imagesDir(), "b.png")
	put(src.docsDir(), "d.txt")
	put(src.docsDir(), "d.pdf")
	put(src.docsDir(), "e.txt")
	put(src.runsDir(), "p.png")
	var br struct{ ID string }
	json.Unmarshal([]byte(g.want(t, 200, "POST", "/api/chats/src/branch", `{"msg_id":"a1"}`, "sB")), &br)
	nc := onDisk(t, c, br.ID)
	if len(nc.Messages) != 2 || nc.Messages[1].Ver != 0 || nc.Messages[1].Alts != nil || nc.Owner != "uB" || nc.Title != "Branch: Plot" {
		t.Fatalf("the saved branch: %+v", nc)
	}
	nc.dir = c.chatsDir()
	if err := c.removeChat("src"); !err {
		t.Fatal("not removed")
	}
	for _, f := range []string{filepath.Join(nc.imagesDir(), "a.png"), filepath.Join(nc.docsDir(), "d.txt"), filepath.Join(nc.docsDir(), "d.pdf"), filepath.Join(nc.docsDir(), "e.txt"), filepath.Join(nc.runsDir(), "p.png")} {
		if b, err := os.ReadFile(f); err != nil || string(b) != filepath.Base(f) {
			t.Errorf("the branch lost %s with its first chat: %v", filepath.Base(f), err)
		}
	}
	if _, err := os.Stat(filepath.Join(nc.imagesDir(), "b.png")); err == nil {
		t.Error("the branch holds a picture of a later message")
	}
	// Deleting a chat takes all of its files.
	left, _ := filepath.Glob(filepath.Join(c.chatsDir(), "src*"))
	if len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
	if c.removeChat("src") {
		t.Error("a chat that is gone was removed again")
	}
}

// Deleting a chat stops its answer, and that answer does not bring the file back.
func TestDeletedChatStaysDeleted(t *testing.T) {
	c := chatController(t)
	stopped := false
	ch := putChat(c, &Chat{ID: "d", cancel: func() { stopped = true }})
	ch.mu.Lock()
	ch.saveLocked()
	ch.mu.Unlock()
	c.removeChat("d")
	ch.mu.Lock()
	ch.saveLocked()
	ch.mu.Unlock()
	if _, err := os.Stat(filepath.Join(c.chatsDir(), "d.json")); err == nil || !stopped {
		t.Errorf("the file is back (%v), stopped %v", err, stopped)
	}
}

func TestReactionsSavedAndTold(t *testing.T) {
	g := newChatRig(t)
	c := g.c
	c.settings.MemorySuggestOff = false
	ch := putChat(c, &Chat{ID: "r", Owner: "uB"})
	for i := 1; i <= 7; i++ {
		ch.Messages = append(ch.Messages, ChatMsg{ID: fmt.Sprint("q", i), Role: "user", Text: fmt.Sprintf("ask\n%d", i)}, ChatMsg{ID: fmt.Sprint("a", i), Role: "assistant", Text: fmt.Sprintf("said  %d", i)})
	}
	react := func(i int, body string) {
		t.Helper()
		g.want(t, 200, "POST", "/api/chats/r/react", fmt.Sprintf(`{"msg_id":"a%d",%s}`, i, body), "sB")
	}
	if reactionPrompt(ch) != "" {
		t.Error("nothing was marked")
	}
	react(1, `"react":"👍","note":"ignored"`)
	if m := onDisk(t, c, "r").Messages[1]; m.React != "👍" || m.ReactNote != "" || m.Suggest != "" {
		t.Errorf("a good mark: %+v", m)
	}
	p := reactionPrompt(ch)
	if !strings.HasPrefix(p, "\n\nFeedback the user gave") || !strings.HasSuffix(p, "\nLiked:\n- (👍) Request: \"ask 1\". Your answer began: \"said 1\"") || strings.Contains(p, "Disliked") {
		t.Errorf("only liked: %q", p)
	}
	react(2, `"react":"👎","note":"too long"`)
	if m := onDisk(t, c, "r").Messages[3]; m.Suggest != "too long" || !m.SuggestRule || m.ReactNote != "too long" {
		t.Errorf("a bad mark with a note offers a rule: %+v", m)
	}
	ch.Messages[5].Suggest = "earlier offer"
	react(3, `"react":"😕","note":"wrong"`)
	if ch.Messages[5].Suggest != "earlier offer" {
		t.Error("the note took the place of an offer that was still open")
	}
	c.settings.MemorySuggestOff = true
	react(4, `"react":"👎","note":"x"`)
	if ch.Messages[7].Suggest != "" {
		t.Error("offered with suggestions off")
	}
	react(5, `"react":"👎"`)
	react(6, `"react":"👎"`)
	react(7, `"react":"🎉"`)
	ch.Messages[2].React = "👍" // a mark on a question is not an answer's
	p = reactionPrompt(ch)
	down, up, _ := strings.Cut(p, "\nLiked:\n")
	if strings.Count(down, "- (") != reactKeepDown || strings.Contains(down, "said 2") || strings.Index(down, "said 6") > strings.Index(down, "said 5") || strings.Count(up, "- (") != 2 ||
		!strings.Contains(down, `Request: "ask 3". Your answer began: "said 3". The user said: wrong`) {
		t.Errorf("newest first, %d disliked and %d liked: %q", reactKeepDown, reactKeepUp, p)
	}
	ch.Messages[11].React = "👍" // three liked now: the oldest is left out
	if _, up, _ = strings.Cut(reactionPrompt(ch), "\nLiked:\n"); strings.Contains(up, "said 1") || strings.Count(up, "- (") != reactKeepUp {
		t.Errorf("liked: %q", up)
	}
}

// A rule from a mark goes to the instructions it is said to go to, whole, and once.
func TestRuleIntoInstructionsWholeOrNotAtAll(t *testing.T) {
	g := newChatRig(t)
	c := g.c
	p := testProjectIn(t, c, "proj_r", "Shed")
	p.Owner = "uB"
	card := func(id, project string) *Chat {
		return putChat(c, &Chat{ID: id, Owner: "uB", ProjectID: project, Messages: []ChatMsg{{ID: "m", Role: "assistant", Suggest: "Use metric", SuggestRule: true}}})
	}
	say := func(ch *Chat) string {
		return `{"chat":"` + ch.ID + `","msg":"m","text":" Use metric ","target":"instructions"}`
	}
	inProject := card("p1", p.ID)
	p.Instructions = "Be kind."
	if out := g.want(t, 200, "POST", "/api/memory/suggestion", say(inProject), "sB"); !strings.Contains(out, "project instructions") || p.Instructions != "Be kind.\n- Use metric" || inProject.Instructions != "" {
		t.Errorf("%s: project %q, chat %q", out, p.Instructions, inProject.Instructions)
	}
	if b, _ := os.ReadFile(filepath.Join(p.dir, "project.json")); !strings.Contains(string(b), "Use metric") {
		t.Error("not saved with the project")
	}
	// Someone who may only use the shared project cannot change everyone's instructions from their own chat in it.
	p.Members = []ProjectMember{{UserID: "uC", Role: "use"}}
	theirs := putChat(c, &Chat{ID: "p3", Owner: "uC", ProjectID: p.ID, Messages: []ChatMsg{{ID: "m", Role: "assistant", Suggest: "Use feet", SuggestRule: true}}})
	if out := g.want(t, 403, "POST", "/api/memory/suggestion", say(theirs), "sC"); !strings.Contains(out, "ask its owner") || strings.Count(p.Instructions, "\n") != 1 {
		t.Errorf("%s: %q", out, p.Instructions)
	}
	p.Members[0].Role = "edit"
	g.want(t, 200, "POST", "/api/memory/suggestion", say(theirs), "sC")
	if !strings.HasSuffix(p.Instructions, "- Use metric\n- Use metric") {
		t.Errorf("an editor's rule: %q", p.Instructions)
	}
	// Full: nothing is cut off without a word, and the card stays.
	full := card("full", "")
	full.Instructions = strings.Repeat("x", maxChatInstructions-5)
	pfull := card("p2", p.ID)
	p.Instructions = strings.Repeat("x", maxInstructions-5)
	for _, ch := range []*Chat{full, pfull} {
		if out := g.want(t, 400, "POST", "/api/memory/suggestion", say(ch), "sB"); !strings.Contains(out, "are full") || ch.Messages[0].Suggest == "" {
			t.Errorf("%s: %s, card %q", ch.ID, out, ch.Messages[0].Suggest)
		}
	}
	if len(full.Instructions) != maxChatInstructions-5 || len(p.Instructions) != maxInstructions-5 {
		t.Error("a rule that does not fit was cut into the instructions")
	}
	// A failed save leaves the instructions as they were, so pressing again does not add the rule twice.
	p.Instructions = "Be kind."
	os.RemoveAll(p.dir)
	if err := os.WriteFile(p.dir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	g.want(t, 500, "POST", "/api/memory/suggestion", say(pfull), "sB")
	if p.Instructions != "Be kind." || pfull.Messages[0].Suggest == "" {
		t.Errorf("after a failed save: %q, card %q", p.Instructions, pfull.Messages[0].Suggest)
	}
	os.Remove(p.dir)
	chat := card("c", "")
	chat.Instructions = "Short."
	g.want(t, 200, "POST", "/api/memory/suggestion", say(chat), "sB")
	if d := onDisk(t, c, "c"); d.Instructions != "Short.\n- Use metric" || d.Messages[0].Suggest != "" {
		t.Errorf("chat: %q", d.Instructions)
	}
}

func TestChatTitles(t *testing.T) {
	for in, want := range map[string]string{"\n  Title: Fix the pump\nmore": "Fix the pump", "abc": "abc", "ab": "", strings.Repeat("a", 81): "",
		"a b c d e f g h i j k l": "a b c d e f g h i j k l", "a b c d e f g h i j k l m": "", "": ""} {
		if got := cleanChatTitle(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
	autoTitleOff.Store(false)
	t.Cleanup(func() { autoTitleOff.Store(true) })
	g := newChatRig(t)
	c := g.c
	ch := g.start(t, `{"text":"hello there"}`, "sB")
	titled := func(ch *Chat, want string) {
		t.Helper()
		for i := 0; ; i++ {
			if d := onDisk(t, c, ch.ID); d.Title == want {
				if d.AutoTitle {
					t.Error("a titled chat would be titled again after a restart")
				}
				return
			}
			if i > 3000 {
				t.Fatalf("never saved as %q: %q", want, onDisk(t, c, ch.ID).Title)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	titled(ch, "Greeting a stranger")
	// Asked once: the next answer leaves the title alone.
	g.asked()
	g.want(t, 200, "POST", "/api/chats/"+ch.ID+"/messages", `{"text":"more"}`, "sB")
	waitChatIdle(t, ch, 4)
	time.Sleep(50 * time.Millisecond)
	if n := len(g.asked()); n != 1 {
		t.Errorf("%d calls for one answer", n)
	}
	// On a slow node only what the title is about is sent, not the whole chat again.
	c.nodes["n"].ReadTPS = map[string]float64{"m": 10}
	slow := putChat(c, &Chat{ID: "slow", Owner: "uB", Title: "x", AutoTitle: true, aff: chatAff{node: "n", model: "m"}})
	slow.mu.Lock()
	slow.saveLocked()
	slow.mu.Unlock()
	hist := []ChatMessage{{Role: "system", Content: "rules"}, {Role: "user", Content: "old"}, {Role: "assistant", Content: "a"}, {Role: "user", Content: "pumps"}}
	g.asked()
	c.maybeAutoTitle(slow, hist, "They pump.")
	var sent []InferenceSpec
	for i := 0; i < 3000 && len(sent) == 0; i++ {
		sent = g.asked()
		time.Sleep(10 * time.Millisecond)
	}
	if len(sent) != 1 || len(sent[0].Messages) != 1 || !strings.Contains(sent[0].Messages[0].Content, "pumps") || !strings.Contains(sent[0].Messages[0].Content, "They pump.") {
		t.Errorf("sent to a slow node: %+v", sent)
	}
	for i := 0; i < 3000; i++ {
		slow.mu.Lock()
		at := slow.AutoTitle
		title := slow.Title
		slow.mu.Unlock()
		if at || title != "x" {
			break
		}
		time.Sleep(time.Millisecond)
		if i == 200 {
			break // the reply was not a title: the first one stays
		}
	}
	// Nothing to go on: no answer, or nobody who gave one.
	for _, x := range []*Chat{{ID: "n1", AutoTitle: true, aff: chatAff{node: "n"}}, {ID: "n2", aff: chatAff{node: "n"}}, {ID: "n3", AutoTitle: true}} {
		answer := "yes"
		if x.ID == "n1" {
			answer = " "
		}
		c.maybeAutoTitle(putChat(c, x), hist, answer)
	}
	time.Sleep(50 * time.Millisecond)
	if n := len(g.asked()); n != 0 {
		t.Errorf("%d title calls without a reason", n)
	}
}

func TestSummaryIsContinuedNotRepeated(t *testing.T) {
	if s := summaryRequest("", []ChatMessage{{Role: "user", Content: " hi "}, {Role: "assistant", Content: "yo"}}, 9000); s != "Messages to take notes of:\nUser: hi\n\nAssistant: yo\n\n"+notesAsk {
		t.Errorf("first: %q", s)
	}
	if s := summaryRequest("notes", []ChatMessage{{Role: "user", Content: "hi"}}, 9000); s != "Notes so far:\nnotes\n\nMessages to add notes of:\nUser: hi\n\n"+notesAsk {
		t.Errorf("next: %q", s)
	}
	g := newChatRig(t)
	c := g.c
	ch := putChat(c, &Chat{ID: "long", Owner: "uB"})
	hist := []ChatMessage{{Role: "system", Content: "sys"}}
	grow := func(from, to int) {
		for i := from; i < to; i++ {
			hist = append(hist, ChatMessage{Role: "user", Content: fmt.Sprintf("question %d. %s", i, strings.Repeat("q", 300))}, ChatMessage{Role: "assistant", Content: fmt.Sprintf("answer %d. %s", i, strings.Repeat("a", 300))})
		}
	}
	reply := "- The boat is called Nib.\n- none\n\n```\n- It is 7 m long."
	f := func(InferenceSpec) string { return reply }
	fakeInferHold.Store(&f)
	t.Cleanup(func() { fakeInferHold.Store(nil) })
	grow(0, 20)
	const firstNotes = "- The boat is called Nib.\n- It is 7 m long."
	out, note := c.withSummary(t.Context(), "long", "n", hist, 6000, 6000)
	if note == "" || !strings.HasSuffix(out[0].Content, notesHead+firstNotes) {
		t.Fatalf("%q %q", note, out[0].Content)
	}
	d := onDisk(t, c, "long")
	if d.Summary != firstNotes || d.SumCount == 0 || d.SumKey == "" {
		t.Fatalf("saved: %q, %d messages", d.Summary, d.SumCount)
	}
	first := d.SumCount
	reply = "- It is 7 m long.\n- It is 8 m long now (not 7 m)."
	g.asked()
	grow(20, 30)
	if _, note = c.withSummary(t.Context(), "long", "n", hist, 6000, 6000); note == "" {
		t.Fatal("no summary")
	}
	sent := g.asked()
	if len(sent) != 1 {
		t.Fatalf("%d calls", len(sent))
	}
	q := sent[0].Messages[1].Content
	if !strings.HasPrefix(q, "Notes so far:\n- The boat") || strings.Contains(q, "question 0.") || !strings.Contains(q, fmt.Sprintf("question %d.", first/2)) {
		t.Errorf("only the messages cut since then are read: %.200q", q)
	}
	if got := onDisk(t, c, "long").Summary; got != firstNotes+"\n- It is 8 m long now (not 7 m)." {
		t.Errorf("only the new line is added: %q", got)
	}
	// An earlier message was edited: the notes no longer hold, so all of it is read again.
	hist[1].Content = "question 0. changed " + strings.Repeat("q", 300)
	c.withSummary(t.Context(), "long", "n", hist, 6000, 6000)
	if sent = g.asked(); len(sent) != 1 || !strings.HasPrefix(sent[0].Messages[1].Content, "Messages to take notes of:") {
		t.Errorf("after an edit: %+v", sent)
	}
	// No summary to be had: the chat goes on as it was, and the old notes are not claimed.
	hist[1].Content = "question 0. again " + strings.Repeat("q", 300)
	reply = "  "
	if out, note = c.withSummary(t.Context(), "long", "n", hist, 6000, 6000); note != historyLostNote || out[0].Content != "sys" {
		t.Errorf("an empty summary: %q %q", note, out[0].Content)
	}
	if out, note = c.withSummary(t.Context(), "gone", "n", hist, 6000, 6000); note != "" || len(out) != len(hist) {
		t.Error("a chat that is gone was summarized")
	}
	_ = ch
}

func TestWarmingTheRightNode(t *testing.T) {
	c := chatController(t)
	c.peekLiveLocked("n").conn = nil
	c.peekLiveLocked("n").hb = nil
	idle := func(model string) *Heartbeat {
		return &Heartbeat{LoadedModel: model, InferenceRdy: true, IdleUnloaded: true}
	}
	for i, id := range []string{"a", "b", "c"} {
		c.nodes[id] = &NodeRec{ID: id, Name: id}
		c.liveLocked(id).conn, c.liveLocked(id).hb = &nodeConn{}, idle(fmt.Sprint("m", i))
	}
	for _, tc := range []struct{ pref, last, want string }{
		{"auto", "", "a"}, {"", "b", "b"}, {chatModelPref + "m1", "", "b"}, {chatModelPref + "m1", "b", "b"},
		{chatModelPref + "m2", "b", "c"}, // the model picked now, not the one that answered before
		{chatModelPref + "none", "b", ""}, {"c", "b", "c"}, {chatPlanner, "b", ""}, {chatResearch, "b", ""}, {"auto", "gone", "a"},
	} {
		if got := c.warmTarget(tc.pref, tc.last); got != tc.want {
			t.Errorf("%q after %q: %q, want %q", tc.pref, tc.last, got, tc.want)
		}
	}
	c.liveLocked("c").hb = &Heartbeat{LoadedModel: "m2", InferenceRdy: true}
	if got := c.warmTarget("auto", ""); got != "" {
		t.Errorf("c answers right now, but %q would load", got)
	}
	if got := c.warmTarget(chatModelPref+"m0", ""); got != "a" {
		t.Errorf("c holds another model: %q", got)
	}
	for what, hb := range map[string]*Heartbeat{"not ready": {LoadedModel: "m2"}, "yielding": {LoadedModel: "m2", InferenceRdy: true, GPUYielding: true}, "idle": idle("m2")} {
		if c.liveLocked("c").hb = hb; c.warmTarget("auto", "") != "a" {
			t.Errorf("%s counts as answering", what)
		}
	}
	c.liveLocked("c").hb = &Heartbeat{LoadedModel: "m2", InferenceRdy: true}
	c.peekLiveLocked("c").conn = nil
	if c.warmTarget("auto", "") != "a" {
		t.Error("an offline node counts as answering")
	}
	c.liveLocked("a").warmed = time.Now().Add(-warmCooldown - time.Second)
	if c.warmTarget("a", "") != "a" {
		t.Error("still held back after the pause")
	}
	c.peekLiveLocked("a").conn = nil
	if c.warmTarget("a", "") != "" {
		t.Error("an offline node was picked")
	}
}

func TestTypingWarmsTheNode(t *testing.T) {
	g := newChatRig(t)
	c := g.c
	if out := g.want(t, 200, "POST", "/api/chats/warm", `{"node":"auto"}`, "sB"); !strings.Contains(out, `"warming":false`) {
		t.Errorf("a node is ready: %s", out)
	}
	g.want(t, 400, "POST", "/api/chats/warm", `{`, "sB")
	c.mu.Lock()
	c.nodes["b"] = &NodeRec{ID: "b", Name: "big"}
	c.liveLocked("b").conn = c.peekLiveLocked("n").conn // its messages go somewhere
	c.liveLocked("n").hb.IdleUnloaded, c.liveLocked("n").hb.InferenceRdy = true, true
	c.liveLocked("b").hb = &Heartbeat{LoadedModel: "x", InferenceRdy: true, IdleUnloaded: true}
	c.mu.Unlock()
	putChat(c, &Chat{ID: "mine", Owner: "uB", aff: chatAff{node: "n"}})
	putChat(c, &Chat{ID: "cals", Owner: "uC", aff: chatAff{node: "n"}})
	// Another person's chat says nothing about where to go.
	if out := g.want(t, 200, "POST", "/api/chats/warm", `{"node":"auto","chat_id":"cals"}`, "sB"); !strings.Contains(out, `"warming":true`) || !strings.Contains(out, `"node":"big"`) {
		t.Errorf("not her chat: %s", out)
	}
	if out := g.want(t, 200, "POST", "/api/chats/warm", `{"node":"b"}`, "sB"); !strings.Contains(out, `"warming":false`) {
		t.Errorf("asked again at once: %s", out)
	}
	if out := g.want(t, 200, "POST", "/api/chats/warm", `{"node":"auto","chat_id":"mine"}`, "sB"); !strings.Contains(out, `"warming":true`) || strings.Contains(out, `"node":"big"`) {
		t.Errorf("her chat's node: %s", out)
	}
	c.mu.Lock()
	c.liveLocked("b").conn = &nodeConn{}
	for _, lv := range c.lives {
		lv.warmed = time.Time{}
	}
	c.mu.Unlock()
	if out := g.want(t, 200, "POST", "/api/chats/warm", `{"node":"b"}`, "sB"); !strings.Contains(out, `"warming":false`) {
		t.Errorf("the message could not be sent: %s", out)
	}
	ch := c.getChat("mine")
	if c.setChatLoading("mine", "big"); ch.Loading != "big" {
		t.Error("the page is not told what it waits for")
	}
	c.setChatLoading("gone", "big")
}

func TestSearchHelperGetsTheLatestQuestion(t *testing.T) {
	hist := []ChatMessage{{Role: "system", Content: "secret rules"}}
	for i := 0; i < 12; i++ {
		hist = append(hist, ChatMessage{Role: "user", Content: fmt.Sprintf("old question %d %s", i, strings.Repeat("x", 1400))}, ChatMessage{Role: "assistant", Content: strings.Repeat("é", 1400)})
	}
	hist = append(hist, ChatMessage{Role: "user", Content: "Who won yesterday?"})
	s := searchConversation(hist)
	if !strings.HasSuffix(s, "user: Who won yesterday?\n\n") || len(s) > searchConvoMax || len(s) < searchConvoMax/2 || strings.Contains(s, "secret") || strings.Contains(s, "old question 0 ") {
		t.Errorf("%d bytes: %.80q … %q", len(s), s, s[len(s)-40:])
	}
	if !strings.HasPrefix(s, "user: ") && !strings.HasPrefix(s, "assistant: ") || strings.ToValidUTF8(s, "?") != s {
		t.Error("cut inside a message or a letter")
	}
	if s = searchConversation([]ChatMessage{{Role: "user", Content: strings.Repeat("x", 9000)}}); len(s) < 1500 {
		t.Errorf("one long question: %d bytes", len(s))
	}
	if searchClip("abc", 3) != "abc" || searchClip("abcd", 3) != "abc…" {
		t.Error("clip")
	}
}

func TestPaidSearchInAChat(t *testing.T) {
	var body atomic.Pointer[string]
	reply, code := `{"content":[{"type":"text","text":" Lions won. https://example.org "}],"usage":{"input_tokens":1000,"output_tokens":500,"server_tool_use":{"web_search_requests":2}}}`, 200
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b json.RawMessage
		json.NewDecoder(r.Body).Decode(&b)
		s := string(b)
		body.Store(&s)
		w.WriteHeader(code)
		fmt.Fprint(w, reply)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("OUTPOST_ANTHROPIC_URL", srv.URL)
	g := newChatRig(t)
	c := g.c
	key, err := c.encrypt("sk-test")
	if err != nil {
		t.Fatal(err)
	}
	c.settings.ChatWebSearch, c.settings.ClaudeModel = true, "claude-sonnet-4-5"
	putChat(c, &Chat{ID: "a", Owner: adminID})
	putChat(c, &Chat{ID: "b", Owner: "uB"})
	hist := []ChatMessage{{Role: "system", Content: "rules"}, {Role: "user", Content: "who won?"}}
	try := func(chat, want string) string {
		t.Helper()
		body.Store(nil)
		brief, note := c.chatSearchBrief(t.Context(), chat, hist)
		if !strings.Contains(note, want) || want == "" && note != "" {
			t.Errorf("note %q, want %q", note, want)
		}
		return brief
	}
	try("a", "no Claude API key")
	c.settings.AnthropicKeyEnc = key
	c.settings.ChatSearchWith = "openrouter"
	try("a", "no OpenRouter API key")
	c.settings.OpenRouterKeyEnc = key
	try("a", "no OpenRouter model is chosen")
	c.settings.ChatSearchWith = "local"
	try("a", "")
	c.settings.ChatSearchWith = ""
	try("b", "you do not have permission")
	if body.Load() != nil {
		t.Fatal("a call was made")
	}
	c.settings.MonthlyCapUSD = 100 // the ledger is only added up when there is a cap
	brief := try("a", "Searched the web (2 searches, $")
	if !strings.HasSuffix(brief, ":\nLions won. https://example.org") || body.Load() == nil || !strings.Contains(*body.Load(), "user: who won?") || strings.Contains(*body.Load(), "rules") {
		t.Errorf("%q", brief)
	}
	if _, spent := c.monthlyCap(); spent < 0.0199 || spent > 0.05 {
		t.Errorf("the ledger holds $%.4f", spent)
	}
	c.settings.MonthlyCapUSD = 0.03
	try("a", "monthly cloud spending cap")
	c.settings.MonthlyCapUSD = 100
	reply = `{"content":[{"type":"text","text":"none"}],"usage":{}}`
	if try("a", "") != "" {
		t.Error("NONE is not a brief")
	}
	code, reply = 400, `{"error":{"message":"bad model"}}`
	if try("a", "Web search failed: ") != "" {
		t.Error("a brief from a failure")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, note := c.chatSearchBrief(ctx, "a", hist); note != "" {
		t.Errorf("stopped: %q", note)
	}
	if h := withSearchBrief([]ChatMessage{{Role: "assistant", Content: "x"}}, "B"); h[0].Content != "x" {
		t.Error("the brief went to an answer")
	}
	if withSearchBrief(nil, "B") != nil {
		t.Error("nothing to add to")
	}
}

func TestChatDiskUse(t *testing.T) {
	c := chatController(t)
	put := func(name string, n int) {
		f := filepath.Join(c.chatsDir(), name)
		os.MkdirAll(filepath.Dir(f), 0o700)
		if err := os.WriteFile(f, make([]byte, n), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for i, id := range []string{"small", "big", "mid"} {
		putChat(c, &Chat{ID: id, Title: strings.ToUpper(id)})
		put(id+".json", 10)
		put(id+"-docs/d", []int{1, 1000, 100}[i])
		put(id+"-runs/r", 7)
		put(id+"-images/i", 3)
	}
	put("folder/x", 5)
	put("odd-runs", 2) // a file, whatever its name
	put("odd-docs", 2)
	put("odd-images", 2)
	if text, images, docs, runs := chatSizes(c.chatsDir()); text != 41 || images != 9 || docs != 1101 || runs != 21 {
		t.Errorf("text %d, images %d, docs %d, runs %d", text, images, docs, runs)
	}
	use := c.chatDiskUse(2)
	if len(use) != 2 || use[0].ID != "big" || use[1].ID != "mid" || use[0].Total != 1020 || use[0].Text != 10 || use[0].Docs != 1000 || use[0].Title != "BIG" {
		t.Errorf("%+v", use)
	}
	if len(c.chatDiskUse(0)) != 3 || len(c.chatDiskUse(3)) != 3 {
		t.Error("no limit")
	}
	rec := httptest.NewRecorder()
	if c.handleStorageChats(rec, nil); !strings.Contains(rec.Body.String(), `"big"`) {
		t.Error(rec.Body)
	}
	clear := func(body string) (int, string) {
		rec := httptest.NewRecorder()
		c.handleStorageClearRuns(rec, httptest.NewRequest("POST", "/", strings.NewReader(body)))
		return rec.Code, rec.Body.String()
	}
	for body, want := range map[string]int{`{`: 400, `{"older_than_days":-1}`: 400, `{"id":"nope"}`: 404} {
		if code, out := clear(body); code != want {
			t.Errorf("%s: %d %s", body, code, out)
		}
	}
	// By age: what was used since stays.
	c.chats["big"].Updated = time.Now().Add(-10*24*time.Hour - time.Hour)
	c.chats["mid"].Updated = time.Now().Add(-10*24*time.Hour + time.Hour)
	run := CodeRun{Files: []RunFile{{File: "r"}}}
	c.chats["big"].Messages = []ChatMsg{{Runs: []CodeRun{run}, Alts: []ChatAlt{{Msgs: []ChatMsg{{Runs: []CodeRun{run}}}}}}}
	c.storage.parts = map[string]int64{"x": 1}
	if _, out := clear(`{"older_than_days":10}`); !strings.Contains(out, `"chats":1`) || !strings.Contains(out, `"freed":7`) {
		t.Errorf("by age: %s", out)
	}
	if c.storage.parts != nil {
		t.Error("the page would show the old sizes")
	}
	if d := onDisk(t, c, "big"); d.Messages[0].Runs[0].Files != nil || d.Messages[0].Alts[0].Msgs[0].Runs[0].Files != nil {
		t.Errorf("a link to a file that is gone was saved: %+v", d.Messages[0])
	}
	if _, out := clear(`{"id":"small"}`); !strings.Contains(out, `"chats":1`) || len(mustRead(t, filepath.Join(c.chatsDir(), "mid-runs/r"))) != 7 {
		t.Errorf("one chat: %s", out)
	}
}
