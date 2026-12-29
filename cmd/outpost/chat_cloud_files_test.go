package main

import (
	"context"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A paid model in a project conversation is given the attached documents and pictures, also when its picker choice is
// for one message, and no node needs to read the picture.
func TestPaidModelGetsAttachments(t *testing.T) {
	g := newChatRig(t)
	c := g.c
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		g.mu.Lock()
		bodies = append(bodies, string(b))
		g.mu.Unlock()
		io.WriteString(w, `{"content":[{"type":"text","text":"Read it."}],"usage":{"input_tokens":10,"output_tokens":2}}`)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("OUTPOST_ANTHROPIC_URL", srv.URL)
	withClaudeKey(t, c)
	c.settings.DefaultPlanner, c.settings.DefaultCapUSD = "auto", 5
	testProjectIn(t, c, "proj_a", "Shed")
	csv := base64.StdEncoding.EncodeToString([]byte("plank,length\nPINE-77,240\n"))
	png := onePixelPNG
	ch := g.start(t, `{"text":"what is in these?","project_id":"proj_a","node":"cloud:claude:claude-opus-5-6","once":true,`+
		`"docs":[{"name":"planks.csv","data":"`+csv+`"}],"images":[{"name":"a.png","data":"`+png+`"}]}`, "sA")
	ch.mu.Lock()
	m := ch.Messages[len(ch.Messages)-1]
	ch.mu.Unlock()
	if m.Text != "Read it." || m.Error != "" || m.Held != "" {
		t.Fatalf("answer %+v", m)
	}
	g.mu.Lock()
	body := bodies[0]
	g.mu.Unlock()
	for _, want := range []string{"PINE-77", "planks.csv", `"type":"image"`, png} {
		if !strings.Contains(body, want) {
			t.Errorf("the request has no %.40q", want)
		}
	}
	// A later message still has them, and a whole-chat choice takes a picture too.
	g.want(t, 200, "POST", "/api/chats/"+ch.ID+"/messages", `{"text":"and this one?","node":"cloud:claude:claude-opus-5-6","images":[{"name":"b.png","data":"`+png+`"}]}`, "sA")
	waitChatIdle(t, ch, 4)
	g.mu.Lock()
	body = bodies[len(bodies)-1]
	g.mu.Unlock()
	if !strings.Contains(body, "PINE-77") || strings.Count(body, `"type":"image"`) != 2 {
		t.Errorf("the second request: %d pictures, document %v", strings.Count(body, `"type":"image"`), strings.Contains(body, "PINE-77"))
	}
}

func TestCloudFilesTooLong(t *testing.T) {
	msgs := []ProjectChatMsg{{ID: "a", Role: "user", Text: "x"}, {ID: "b", Role: "user", Text: "y"}, {ID: "c", Role: "user", Text: "z"}}
	att := map[string]*attachment{
		"a": {docs: []attDoc{{DocInfo{Name: "old.txt"}, "OLD"}}},
		"b": {docs: []attDoc{{DocInfo{Name: "mid.txt"}, strings.Repeat("é", 4000)}}, images: []llmImage{{Media: "image/png", B64: "AA"}}},
		"c": {docs: []attDoc{{DocInfo{Name: "new.txt"}, strings.Repeat("n", 7000)}}},
	}
	f := prepareCloudFiles(msgs, 1, att, 10001, "Pictures were not sent: no.")
	note := f.note()
	for _, want := range []string{"Only the start of mid.txt", "Not sent to the model: old.txt", "Pictures were not sent: no."} {
		if !strings.Contains(note, want) {
			t.Errorf("note %q lacks %q", note, want)
		}
	}
	if len(f.images) != 0 || !strings.Contains(f.after["c"], "nnnn") || !strings.Contains(f.after["b"], "cut here") || strings.ContainsRune(f.after["b"], '\uFFFD') || f.after["a"] != "" {
		t.Errorf("after %v", f.after)
	}
}

// A picture sent without any words goes too, also as the first message.
func TestPaidModelGetsAPictureWithoutWords(t *testing.T) {
	c, p, pc, _ := projectWebRig(t, false, `{"content":[{"type":"text","text":"A dot."}],"usage":{"input_tokens":10,"output_tokens":2}}`, "!no credit")
	var body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		body = string(b)
		io.WriteString(w, `{"content":[{"type":"text","text":"A dot."}],"usage":{"input_tokens":10,"output_tokens":2}}`)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("OUTPOST_ANTHROPIC_URL", srv.URL)
	pc.pick = &cloudPick{"claude", "claude-opus-5-6"}
	pc.Messages = []ProjectChatMsg{{ID: "m1", Role: "user"}}
	pc.att = map[string]*attachment{"m1": {images: []llmImage{{Media: "image/png", B64: onePixelPNG}}}}
	if msg := c.answerProjectChat(context.Background(), p, pc); msg.Error != "" || msg.Held != "" || !strings.Contains(body, onePixelPNG) || !strings.Contains(body, "Describe this image.") {
		t.Errorf("%+v, sent %.200s", msg, body)
	}
}

// A thread that a paid model starts is answered by the model picked for the message.
func TestThreadKeepsThePickedModel(t *testing.T) {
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
			text = `On it.\n[start thread]\nTitle: Sizes\nList the plank sizes.\n[/start thread]`
		}
		io.WriteString(w, `{"content":[{"type":"text","text":"`+text+`"}],"usage":{"input_tokens":10,"output_tokens":2}}`)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("OUTPOST_ANTHROPIC_URL", srv.URL)
	withClaudeKey(t, c)
	c.settings.DefaultPlanner, c.settings.DefaultCapUSD = "auto", 5
	testProjectIn(t, c, "proj_a", "Shed")
	ch := g.start(t, `{"text":"hello","project_id":"proj_a","node":"cloud:claude:claude-opus-5-6","once":true}`, "sA")
	ch.mu.Lock()
	m := ch.Messages[len(ch.Messages)-1]
	ch.mu.Unlock()
	if len(m.Threads) != 1 {
		t.Fatalf("no thread: %+v", m)
	}
	th := c.getChat(m.Threads[0])
	waitChatIdle(t, th, 2)
	th.mu.Lock()
	node, ans := th.Node, th.Messages[len(th.Messages)-1]
	th.mu.Unlock()
	if node != "cloud:claude:claude-opus-5-6" || ans.Text != "Done." {
		t.Errorf("thread on %q: %+v", node, ans)
	}
}
