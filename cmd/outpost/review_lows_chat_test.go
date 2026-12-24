package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// While a typed command runs, nothing else gets into the chat, and Stop reaches the command.
func TestCommandMarksTheChatBusy(t *testing.T) {
	c := chatController(t)
	ch := &Chat{ID: "c1", dir: t.TempDir()}
	c.chats["c1"] = ch
	seen := ""
	asks := make(chan struct{})
	c.mu.Lock() // /status needs it: the command waits here
	go func() {
		c.appendCommand(httptest.NewRequest("POST", "/", nil), ch, "/status")
		close(asks)
	}()
	for range 200 {
		ch.mu.Lock()
		seen = ch.Busy
		ch.mu.Unlock()
		if seen != "" {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	c.mu.Unlock()
	<-asks
	ch.mu.Lock()
	defer ch.mu.Unlock()
	if seen == "" {
		t.Error("the chat was not marked busy while the command ran")
	}
	if ch.Busy != "" || ch.cancel != nil || len(ch.Messages) != 2 || ch.Messages[0].Role != "user" {
		t.Errorf("after: busy %q, %+v", ch.Busy, ch.Messages)
	}
}

func TestStoppedRetryClaimsNoAnswer(t *testing.T) {
	c := chatController(t)
	c.nodeGone = [2]time.Duration{300 * time.Millisecond, 50 * time.Millisecond}
	silentNode(t, c, "n")
	silentNode(t, c, "n2") // the second try waits here until Stop
	c.liveLocked("n2").hb, c.nodes["n2"] = c.peekLiveLocked("n").hb, &NodeRec{ID: "n2", Name: "n2"}
	c.chats["c1"] = &Chat{ID: "c1"}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(200 * time.Millisecond)
		c.mu.Lock()
		c.peekLiveLocked("n").conn = nil
		c.mu.Unlock()
		time.Sleep(1200 * time.Millisecond)
		cancel()
	}()
	msg := c.answerChatNode(ctx, "c1", "auto", chatHistoryDocs([]ChatMsg{{Role: "user", Text: "hello"}}, nil, nil), false, nil, func() {})
	if msg.Error == "" || strings.Contains(msg.Note, "answered again") {
		t.Errorf("error %q, note %q", msg.Error, msg.Note)
	}
}

func TestCaptureOnlyTheAnswerAndFits(t *testing.T) {
	c := &Controller{}
	c.settings.KeepCalls = 10
	ctx, kept := withCaptureIDs(context.Background(), "")
	long := InferenceSpec{Messages: []ChatMessage{{Role: "user", Content: strings.Repeat(`"`, 600<<10)}}}
	c.recordCapture(withoutCapture(ctx), "n", "Chat: summary", long, nil, nil)
	if n := len(kept.list()); n != 0 {
		t.Fatalf("a side call was kept (%d)", n)
	}
	c.recordCapture(ctx, "n", "Chat", long, &InferenceOutput{Text: strings.Repeat("a", 1000)}, nil)
	if len(kept.list()) != 1 {
		t.Fatal("the answer's call was not kept")
	}
	cp := c.captures.list[0]
	if !cp.Cut || len(cp.Request) > captureMaxBytes*3/4 || !json.Valid(cp.Request) || len(cp.Reply.Text) != 1000 {
		t.Errorf("request %d bytes, reply %d", len(cp.Request), len(cp.Reply.Text))
	}
}

func TestDeletedStashIsNotWrittenBack(t *testing.T) {
	c, _, _ := embedController(t)
	s, err := c.stashCreate("", "Manuals", "", "")
	if err != nil {
		t.Fatal(err)
	}
	c.stashDelete(s.ID)
	os.MkdirAll(s.dir, 0o755) // as when the delete was between emptying the folder and removing it
	s.mu.Lock()
	_ = s.saveLocked()
	_ = s.saveIndexLocked()
	s.mu.Unlock()
	if left, _ := os.ReadDir(s.dir); len(left) != 0 {
		t.Errorf("written after the delete: %v", left)
	}
}

func TestAttachedDocumentAndItsNamesake(t *testing.T) {
	c := &Controller{}
	task := &Task{ID: "t", dir: t.TempDir()}
	doc := testZip(map[string]string{"word/document.xml": `<w:document ` + wNS + `><w:body><w:p><w:r><w:t>from the document</w:t></w:r></w:p></w:body></w:document>`})
	if err := c.applyAttachments(task, []attachedFile{{Name: "report.docx", Data: doc}, {Name: "report.docx.txt", Data: []byte("from the text file")}}); err != nil {
		t.Fatal(err)
	}
	var all string
	files, _ := filepath.Glob(filepath.Join(task.dir, "attachments", "*"))
	for _, f := range files {
		b, _ := os.ReadFile(f)
		all += string(b)
	}
	if len(files) != 2 || !strings.Contains(all, "from the document") || !strings.Contains(all, "from the text file") {
		t.Errorf("%v: %q", files, all)
	}
}

func TestManyDocumentsInOneZip(t *testing.T) {
	files := map[string]string{}
	for i := range 2000 {
		files[fmt.Sprintf("a-long-folder-name/table-%04d.csv", i)] = "a,b\n"
	}
	files["readme.txt"] = "the text that matters"
	text, _, err := extractDocumentMax("a.zip", testZip(files), maxDocBytes, maxDocText)
	if err != nil {
		t.Fatal(err)
	}
	_, notRead, ok := strings.Cut(text, "Not read: ")
	if !ok || len(notRead) > 400 || !strings.Contains(notRead, "and 1989 more documents") {
		t.Errorf("%d bytes of names: %s", len(notRead), clip(notRead, 300))
	}
}

func TestClipForEmbed(t *testing.T) {
	english := strings.Repeat("word ", 500)
	if clipForEmbed(english) != english {
		t.Error("an English passage of the largest size was cut")
	}
	if n := len([]rune(clipForEmbed(strings.Repeat("漢", 2520)))); n < 1500 || n > embedCtx {
		t.Errorf("Chinese: %d characters kept", n)
	}
}

func TestWhoseTurnIsFixedWhenTheAnswerStarts(t *testing.T) {
	c, ch := recallFixture(t)
	ctx := context.WithValue(context.Background(), ownersTurnKey{}, false) // an admin wrote
	if c.ownersTurn(ctx, ch.ID) {
		t.Error("a later click by the owner gave the admin's turn the owner's recall")
	}
	if !c.ownersTurn(context.Background(), ch.ID) {
		t.Error("without the mark, the chat's own record counts")
	}
}

func TestFetchedPageIsCutBetweenCharacters(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Write([]byte("a" + strings.Repeat("漢", webMaxText)))
	}))
	defer srv.Close()
	text, err := fetchPageText(context.Background(), srv.URL, true)
	if err != nil || !utf8.ValidString(text) || !strings.Contains(text, "[…cut]") {
		t.Errorf("err %v, valid %v", err, utf8.ValidString(text))
	}
}

func TestBlockedIPInsideIPv6(t *testing.T) {
	for s, want := range map[string]bool{
		"64:ff9b::a00:1": true, "64:ff9b::7f00:1": true, "64:ff9b:1::808:808": true, "2002:a00:1::1": true, "2002:7f00:1::": true,
		"64:ff9b::808:808": false, "2002:808:808::1": false, "2606:4700::1": false,
	} {
		if got := blockedIP(net.ParseIP(s)); got != want {
			t.Errorf("%s: %v, want %v", s, got, want)
		}
	}
	if !ipNever(net.ParseIP("64:ff9b::a9fe:a9fe")) || ipNever(net.ParseIP("64:ff9b::a00:1")) {
		t.Error("a link-local address inside an IPv6 one is refused for connectors too, a private one is judged like any other")
	}
}

func TestPausedScheduleMissesNothing(t *testing.T) {
	now := time.Now()
	recent, old := now.Add(-20*time.Minute), now.Add(-3*time.Hour)
	for _, all := range []bool{false, true} {
		paused := &now
		if all {
			paused = nil
		}
		b, _ := json.Marshal([]*Template{
			{ID: "a", Schedule: &Schedule{Every: "daily", At: "02:00"}, NextRun: &recent, Paused: paused},
			{ID: "b", Schedule: &Schedule{Every: "daily", At: "02:00"}, NextRun: &old, Paused: paused},
		})
		c := &Controller{dataDir: t.TempDir()}
		c.settings.SchedulesPaused = all
		if err := os.WriteFile(c.templatesPath(), b, 0o600); err != nil {
			t.Fatal(err)
		}
		c.loadTemplates()
		for _, x := range c.templates {
			if len(x.Runs) != 0 || x.LastNote != "" || !x.lateFrom.IsZero() || !x.NextRun.After(now) {
				t.Errorf("all paused %v: %+v", all, x)
			}
		}
	}
}

func TestSavedTaskLimitIsPerPerson(t *testing.T) {
	c := &Controller{dataDir: t.TempDir(), tasks: map[string]*Task{}, projects: map[string]*Project{}}
	for i := range maxTemplates {
		c.templates = append(c.templates, &Template{ID: fmt.Sprint(i), Owner: "u1"})
	}
	for uid, want := range map[string]int{"u1": 409, "u2": 200} {
		r := httptest.NewRequest("POST", "/", strings.NewReader(`{"request":{"prompt":"x"}}`))
		c.withUser(r, &User{ID: uid, Role: roleUser})
		rec := httptest.NewRecorder()
		c.handleNewTemplate(rec, r)
		if rec.Code != want {
			t.Errorf("%s: %d %s", uid, rec.Code, rec.Body)
		}
	}
}

func TestResearchOutOfTime(t *testing.T) {
	c := chatController(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Nanosecond)
	defer cancel()
	<-ctx.Done()
	st := &researchState{liveKey: "x", publish: func(*ResearchRun) {}, run: ResearchRun{Lanes: []ResearchLane{{Status: "working"}}}}
	msg := c.runResearch(ctx, st, []ChatMessage{{Role: "system"}, {Role: "user", Content: "q"}}, func() {})
	if !strings.Contains(msg.Error, "took longer than 45 minutes") || msg.Research.Lanes[0].Status != "stopped" {
		t.Errorf("%q %+v", msg.Error, msg.Research)
	}
}
