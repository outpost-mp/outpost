package main

import (
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A thread the project chat starts is given the files of the message, and a paid thread sends them on.
func TestThreadGetsAttachedFiles(t *testing.T) {
	g := newChatRig(t)
	c := g.c
	var asked []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		g.mu.Lock()
		asked = append(asked, string(b))
		n := len(asked)
		g.mu.Unlock()
		text := "Done."
		if n == 1 {
			text = `[start thread]\nTitle: Planks\nBrief: Fix what the screenshot shows.\n[/start thread]`
		}
		io.WriteString(w, `{"content":[{"type":"text","text":"`+text+`"}],"usage":{"input_tokens":10,"output_tokens":2}}`)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("OUTPOST_ANTHROPIC_URL", srv.URL)
	withClaudeKey(t, c)
	c.settings.DefaultPlanner, c.settings.DefaultCapUSD = "auto", 5
	testProjectIn(t, c, "proj_a", "Shed")
	csv := base64.StdEncoding.EncodeToString([]byte("plank,length\nPINE-77,240\n"))
	ch := g.start(t, `{"text":"look at these","project_id":"proj_a","node":"cloud:claude:claude-opus-5-6","docs":[{"name":"planks.csv","data":"`+csv+`"}],"images":[{"name":"a.png","data":"`+onePixelPNG+`"}]}`, "sA")
	ch.mu.Lock()
	m := ch.Messages[len(ch.Messages)-1]
	ch.mu.Unlock()
	if len(m.Threads) != 1 {
		t.Fatalf("no thread: %+v", m)
	}
	th := c.getChat(m.Threads[0])
	waitChatIdle(t, th, 2)
	th.mu.Lock()
	first := th.Messages[0]
	th.mu.Unlock()
	if len(first.Docs) != 1 || len(first.Images) != 1 || !strings.Contains(th.docText(first.Docs[0]), "PINE-77") || th.imageURI(first.Images[0]) == "" {
		t.Fatalf("the thread's first message: %+v", first)
	}
	g.mu.Lock()
	body := asked[1]
	g.mu.Unlock()
	if !strings.Contains(body, "PINE-77") || !strings.Contains(body, `"type":"image"`) {
		t.Errorf("the thread's request lacks the files: %.300s", body)
	}
	// The thread's copies are its own: deleting the project chat leaves them.
	c.removeChat(ch.ID)
	if _, err := os.Stat(filepath.Join(th.docsDir(), first.Docs[0].File)); err != nil {
		t.Error(err)
	}
}

func TestFilesForThread(t *testing.T) {
	msgs := []ChatMsg{
		{Role: "user", Docs: []DocInfo{{Name: "a.csv"}, {Name: "data.csv"}}, Images: []string{"old.png"}},
		{Role: "assistant"},
		{Role: "user", Docs: []DocInfo{{Name: "new.txt"}}},
	}
	names := func(f threadFiles) (s string) {
		for _, d := range f.docs {
			s += d.Name + " "
		}
		return s + strings.Join(f.images, " ")
	}
	for brief, want := range map[string]string{
		"Check it.":                      "new.txt ",
		"Compare with a.csv please":      "new.txt a.csv ",
		"Read data.csv.":                 "new.txt data.csv ",
		"Fix what the screenshot shows.": "new.txt old.png",
		"Check the docker image size.":   "new.txt ",
	} {
		if got := names(filesForThread(msgs, brief)); got != want {
			t.Errorf("%q: %q, want %q", brief, got, want)
		}
	}
	long := []ChatMsg{{Role: "user", Images: []string{"old.png"}}}
	for range pictureReach {
		long = append(long, ChatMsg{Role: "user"})
	}
	if got := filesForThread(long, "Fix the screenshot."); got.any() {
		t.Errorf("a picture from long ago: %+v", got)
	}
	report := append(msgs, ChatMsg{Role: "user", Auto: "Task finished", Docs: []DocInfo{{Name: "r.txt"}}})
	if got := filesForThread(report, "go on"); got.any() {
		t.Errorf("a report's files: %+v", got)
	}
}

// Files a model on the nodes was given are not passed to a thread that answers with a paid model.
func TestFilesStayOffAPaidThread(t *testing.T) {
	g := newChatRig(t)
	c := g.c
	withClaudeKey(t, c)
	p := testProjectIn(t, c, "proj_a", "Shed")
	p.Owner = "uA"
	mk := func(id, parent, node string) *Chat {
		ch := &Chat{ID: id, Owner: "uA", Title: id, Node: node, ProjectID: "proj_a", ParentID: parent, Messages: []ChatMsg{}, dir: c.chatsDir()}
		c.chatMu.Lock()
		c.chats[id] = ch
		c.chatMu.Unlock()
		return ch
	}
	par := mk("chat_main", "", "auto")
	par.answerNode = "auto"
	par.Messages = []ChatMsg{{ID: "m1", Role: "user", Text: "tell the paid thread", Docs: []DocInfo{{Name: "s.txt", File: "m1-1.txt"}}}}
	th := mk("chat_paid", "chat_main", "cloud:claude:claude-opus-5-6")
	os.MkdirAll(par.docsDir(), 0o700)
	os.WriteFile(filepath.Join(par.docsDir(), "m1-1.txt"), []byte("x"), 0o600)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"content":[{"type":"text","text":"Done."}],"usage":{"input_tokens":1,"output_tokens":1}}`)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("OUTPOST_ANTHROPIC_URL", srv.URL)
	th.Busy = "answering" // stays queued, so nothing is sent
	_, note := c.sendToThreads(p, "chat_main", "uA", []toThreadBlock{{ref: "chat_paid", message: "here"}}, false)
	th.mu.Lock()
	defer th.mu.Unlock()
	if len(th.Queued) != 1 || len(th.Queued[0].Docs) != 0 || !strings.Contains(note, "not passed") {
		t.Errorf("queued %+v, note %q", th.Queued, note)
	}
	th.Queued = nil
	// Neither is another paid service than the one that answered, nor a model picked while the files waited.
	if filesAllowed("claude", "openrouter") || !filesAllowed("claude", "claude") || !filesAllowed("claude", "") {
		t.Error("filesAllowed")
	}
	waiting := mk("chat_wait", "chat_main", "auto")
	waiting.Busy = "answering"
	th.mu.Unlock()
	c.sendToThreads(p, "chat_main", "uA", []toThreadBlock{{ref: "chat_wait", message: "here"}}, false)
	th.mu.Lock()
	waiting.mu.Lock()
	if len(waiting.Queued) != 1 || len(waiting.Queued[0].Docs) != 1 {
		t.Fatalf("queued %+v", waiting.Queued)
	}
	waiting.Node, waiting.Busy = "cloud:claude:claude-opus-5-6", ""
	copied := filepath.Join(waiting.docsDir(), waiting.Queued[0].Docs[0].File)
	waiting.mu.Unlock()
	c.deliverQueued(waiting)
	waiting.mu.Lock()
	defer waiting.mu.Unlock()
	if m := waiting.Messages[0]; len(m.Docs) != 0 || !strings.Contains(m.Text, "not passed on") {
		t.Errorf("delivered %+v", m)
	}
	if _, err := os.Stat(copied); err == nil {
		t.Error("the copy is still there")
	}
}
