package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Tests for the parts of a chat that mutation testing (testing/mutate) showed were missing: typed commands, attached
// documents and links, pictures, personas, and the wrappers that keep a long or thinking answer in its limits.

func TestTypedCommandsReadTheirWords(t *testing.T) {
	c, a, u := clusterFixture(t)
	for i := range 3 {
		id := fmt.Sprint("task_", i)
		c.tasks[id] = &Task{ID: id, Title: fmt.Sprint("Job number ", i), Status: "done", Created: time.Now().Add(time.Duration(i) * time.Minute), dir: t.TempDir()}
	}
	_ = os.MkdirAll(c.tasks["task_1"].repoDir(), 0o755)
	_ = os.WriteFile(filepath.Join(c.tasks["task_1"].repoDir(), "a file.txt"), []byte("what is inside"), 0o600)
	req := httptest.NewRequest("POST", "/", nil)
	for text, want := range map[string]string{
		"  / STATUS ":              "gpu-box",
		"/task task_1":             "Job number 1",
		"/task\ttask_1":            "Job number 1",
		"/files task_1":            "a file.txt",
		"/files task_1 a file.txt": "what is inside",
		"/files":                   "Usage: /files <task> [path]",
		"/start":                   "Usage: /start <request>",
		"/load m on ":              "Usage: /load",
		"/load on gpu-box":         "Usage: /load",
		"/load m":                  "Usage: /load",
		"/unload":                  "Usage: /unload <node>  (a node name from /status)",
		"/ssh":                     "Usage: /ssh",
		"/ssh box":                 "Usage: /ssh",
		"/bogus":                   "There is no command /bogus.\nCommands you can type:\n/status",
	} {
		if out := c.runCommand(req, a, text); !strings.Contains(out, want) {
			t.Errorf("%q: %q, want %q", text, out, want)
		}
	}
	if out := c.runCommand(req, a, "/tasks"); !strings.Contains(out, "Job number 0") || !strings.Contains(out, "Job number 2") {
		t.Errorf("all tasks: %s", out)
	}
	if out := c.runCommand(req, a, "/tasks 1"); strings.Contains(out, "Job number 0") || !strings.Contains(out, "Job number 2") {
		t.Errorf("one task: %s", out)
	}
	// /ssh: an admin, in their own chat, outside projects.
	c.withUser(req, c.users[1])
	if out := c.runCommand(req, a, "/ssh box ls"); !strings.Contains(out, "only in an admin's own chat") {
		t.Errorf("typed by someone else: %q", out)
	}
	c.withUser(req, c.users[0])
	a.ProjectID = "p"
	if out := c.runCommand(req, a, "/ssh box ls"); !strings.Contains(out, "only in an admin's own chat") {
		t.Errorf("in a project: %q", out)
	}
	if out := c.runCommand(req, a, "/start build it"); !strings.Contains(out, "ask the planner") {
		t.Errorf("/start in a project: %q", out)
	}
	a.ProjectID = ""
	c.users[1].Disabled = true
	if out := c.runCommand(req, u, "/status"); !strings.Contains(out, "no active account") {
		t.Errorf("a disabled person: %q", out)
	}
}

// What a command left in the chat is saved, marked when it came from another machine, and leaves the chat ready.
func TestTypedCommandLeavesTheChatInOrder(t *testing.T) {
	c, a, _ := clusterFixture(t)
	req := httptest.NewRequest("POST", "/", nil)
	for text, want := range map[string]struct {
		cmd     string
		outside bool
	}{" /status ": {"/status", false}, "/ ssh box ls": {"/ssh", true}, "/SSH box ls": {"/ssh", true}, "/": {"/", false}} {
		a.Updated, a.Messages = time.Time{}, nil
		if !c.appendCommand(req, a, text) {
			t.Fatalf("%q was refused", text)
		}
		b, _ := os.ReadFile(filepath.Join(c.chatsDir(), a.ID+".json"))
		var saved Chat
		_ = json.Unmarshal(b, &saved)
		if len(saved.Messages) != 2 || saved.Busy != "" || a.Busy != "" || a.cancel != nil || time.Since(a.Updated) > time.Minute {
			t.Fatalf("%q: saved %+v, busy %q", text, saved.Messages, a.Busy)
		}
		if m := saved.Messages[1]; m.Cmd != want.cmd || m.Outside != want.outside || saved.Messages[0].Text != strings.TrimSpace(text) {
			t.Errorf("%q: %q marked %v, typed %q", text, m.Cmd, m.Outside, saved.Messages[0].Text)
		}
	}
	a.Busy = "answering"
	if c.appendCommand(req, a, "/status") || len(a.Messages) != 2 {
		t.Error("a command got into an answer that is being written")
	}
	a.Busy = ""
	// /load goes on in the background: skipped, stopped, and what the chat then says.
	a.Messages = nil
	card := answerCard(t, c, a, "no")
	if !c.appendCommand(req, a, "/load\nm on gpu-box") {
		t.Fatal("refused")
	}
	waitChatIdle(t, a, 2)
	if m := a.Messages[1]; m.Cmd != "/load" || m.Text == "" || a.cancel != nil {
		t.Errorf("after /load: %+v", m)
	}
	select {
	case <-card:
	default:
	}
	m := http.NewServeMux()
	m.HandleFunc("POST /api/chats/{id}/command", c.handleChatCommand)
	for path, tc := range map[string]struct {
		body string
		busy string
		code int
		say  string
	}{
		"nothere": {`{"text":"/status"}`, "", 404, "error"},
		"chat_a":  {`{"text":`, "", 400, "starts with /"},
		"chat_u":  {`{"text":"/status"}`, "answering", 409, "still running"},
	} {
		if ch := c.chats[path]; ch != nil {
			ch.Busy = tc.busy
		}
		rec := chatDo(m, "POST", "/api/chats/"+path+"/command", tc.body)
		if rec.Code != tc.code || !strings.Contains(rec.Body.String(), tc.say) {
			t.Errorf("%s: %d %s", path, rec.Code, rec.Body)
		}
	}
	if rec := chatDo(m, "POST", "/api/chats/chat_a/command", `{"text":"/status"}`); !strings.Contains(rec.Body.String(), "true") {
		t.Errorf("answer %s", rec.Body)
	}
}

// ---------- documents ----------

func b64(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

func TestChatDocumentsAreReadAndRefused(t *testing.T) {
	up := func(name, data string) imageUpload { return imageUpload{Name: name, Data: data} }
	docs, err := readChatDocs([]imageUpload{up(` C:\files\a.csv `, b64("a,b\n")), up("b.md", "data:text/markdown;base64,"+b64("# Head")), {Name: "c.txt", Data: b64("from a page"), Web: true}, up("empty.txt", b64("  \n"))})
	if err != nil || len(docs) != 4 {
		t.Fatalf("%d documents, %v", len(docs), err)
	}
	if d := docs[0]; d.info.Name != "a.csv" || string(d.raw) != "a,b\n" || d.info.Web || d.info.Warning != "" {
		t.Errorf("first: %+v", d.info)
	}
	if !strings.Contains(docs[1].text, "Head") || !docs[2].info.Web || docs[3].info.Warning != "No text was found in this file." {
		t.Errorf("the others: %+v", docs[1:])
	}
	six := make([]imageUpload, maxChatDocs+1)
	for i := range six {
		six[i] = up("a.txt", b64("x"))
	}
	if d, err := readChatDocs(six[:maxChatDocs]); err != nil || len(d) != maxChatDocs {
		t.Errorf("as many as allowed: %v", err)
	}
	big := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("x"), maxChatDocBytes/2))
	if _, err := readChatDocs([]imageUpload{up("a.txt", big), up("b.txt", big)}); err != nil {
		t.Errorf("exactly the limit: %v", err)
	}
	for say, in := range map[string][]imageUpload{
		"at most 5 documents":         six,
		"photo.png: attach PDF":       {up("photo.png", b64("x"))},
		"a.txt could not be read":     {up("a.txt", "not base64!")},
		"b.txt could not be read":     {up("b.txt", "")},
		"limited to 25 MB":            {up("a.txt", big), up("b.txt", big), up("c.txt", b64("x"))},
		"":                            {up("a.docx", b64("no document"))},
		"c.txt could not be read: it": {up("c.txt", "data:text/plain;base64,")},
	} {
		if _, err := readChatDocs(in); err == nil || !strings.Contains(err.Error(), say) {
			t.Errorf("%q: %v", say, err)
		}
	}
}

func TestChatDocumentsAreSavedAndServed(t *testing.T) {
	c := chatController(t)
	ch := &Chat{ID: "c1", dir: c.chatsDir()}
	c.chats["c1"] = ch
	web := chatDoc{DocInfo{Name: "p.txt", Web: true}, "page", []byte("page")}
	got := ch.saveDocs("m1", []chatDoc{{DocInfo{Name: "a.csv"}, "text of a", []byte("raw of a")}, web, {DocInfo{Name: "big"}, "x", make([]byte, maxDocOrig+1)}, {DocInfo{Name: "full"}, "x", make([]byte, maxDocOrig)}})
	if len(got) != 4 || got[0].File != "m1-1.txt" || got[0].Orig != "m1-1.orig" || got[1].Orig != "" || got[2].Orig != "" || got[3].Orig == "" {
		t.Fatalf("saved as %+v", got)
	}
	if ch.docText(got[0]) != "text of a" || string(ch.docOrig(got[0])) != "raw of a" || ch.docOrig(got[1]) != nil {
		t.Error("read back wrong")
	}
	if ch.saveDocs("m2", nil) != nil {
		t.Error("no documents")
	}
	_ = os.WriteFile(filepath.Join(c.chatsDir(), "secret.txt"), []byte("secret"), 0o600)
	for _, name := range []string{"", "../secret.txt", `..\secret.txt`, "gone.txt"} {
		if s := ch.docText(DocInfo{File: name}); !strings.Contains(s, "not available") || ch.docOrig(DocInfo{Orig: name}) != nil {
			t.Errorf("%q: %q", name, s)
		}
	}
	m := http.NewServeMux()
	m.HandleFunc("GET /api/chats/{id}/doc", c.handleChatDoc)
	rec := chatDo(m, "GET", "/api/chats/c1/doc?file=m1-1.txt", "")
	if rec.Code != 200 || rec.Body.String() != "text of a" || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/plain") || rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("served: %d %q %v", rec.Code, rec.Body, rec.Header())
	}
	for _, p := range []string{"/api/chats/gone/doc?file=m1-1.txt", "/api/chats/c1/doc?file=m1-1.orig", "/api/chats/c1/doc?file=../secret.txt", "/api/chats/c1/doc"} {
		if rec := chatDo(m, "GET", p, ""); rec.Code != 404 || !strings.Contains(rec.Body.String(), "error") {
			t.Errorf("%s: %d %s", p, rec.Code, rec.Body)
		}
	}
	// No room for the text: the message says so instead of pointing at a file that is not there.
	block := &Chat{ID: "c2", dir: c.chatsDir()}
	_ = os.WriteFile(block.docsDir(), nil, 0o600)
	if d := block.saveDocs("m1", []chatDoc{{DocInfo{Name: "a"}, "x", []byte("x")}}); d[0].File != "" || d[0].Orig != "" || !strings.Contains(d[0].Warning, "could not be saved") {
		t.Errorf("could not be saved: %+v", d[0])
	}
}

func TestOutsideMarkOfDocumentsAndNobody(t *testing.T) {
	if chatOutside(nil) || lastUserOutside(nil) || chatHasWebDocs(nil) || lastUserOutside(&Chat{Messages: []ChatMsg{{Role: "assistant", Outside: true}}}) {
		t.Error("no chat, or no message of the person")
	}
	// A page stays in the conversation, so its mark never lapses.
	ch := &Chat{Messages: []ChatMsg{{Role: "user", Docs: []DocInfo{{Web: true}}}}}
	for range 5 {
		ch.Messages = append(ch.Messages, ChatMsg{Role: "assistant"}, ChatMsg{Role: "user"})
	}
	if !chatOutside(ch) || lastUserOutside(ch) {
		t.Error("a page from a link lost its mark")
	}
	if !lastUserOutside(&Chat{Messages: []ChatMsg{{Role: "user", Outside: true}}}) {
		t.Error("the only message of a chat")
	}
}

func TestLongMessagesAreClippedToTheContext(t *testing.T) {
	mk := func() []ChatMessage {
		return []ChatMessage{{Content: strings.Repeat("s", 500)}, {Content: strings.Repeat("a", 100)}, {Content: strings.Repeat("b", 101)}, {Content: "c" + strings.Repeat("é", 100)}}
	}
	kept := func(m ChatMessage) int { return strings.Index(m.Content+"\n…[cut here", "\n…[cut here") }
	m := mk()
	clipForContext(m, 100, 0)
	if kept(m[0]) != 500 || kept(m[1]) != 25 || kept(m[2]) != 25 || kept(m[3]) != 99 {
		t.Errorf("no budget given: %d %d %d %d", kept(m[0]), kept(m[1]), kept(m[2]), kept(m[3]))
	}
	m = mk()
	clipForContext(m, 100, 1<<20)
	if m[1].Content != strings.Repeat("a", 100) || kept(m[2]) != 100 {
		t.Errorf("all fits after the first cut: %d %d", kept(m[1]), kept(m[2]))
	}
	size := chatChars(m)
	m = mk()
	clipForContext(m, 100, size)
	if kept(m[2]) != 100 {
		t.Error("exactly the budget is enough")
	}
	m = mk()
	clipForContext(m, 100, size-1)
	if kept(m[2]) != 25 || kept(m[3]) != 99 {
		t.Errorf("one over: %d, the newest %d", kept(m[2]), kept(m[3]))
	}
}

// ---------- links ----------

func TestLinksBecomeReadableFiles(t *testing.T) {
	page := func(title string) string {
		return "<html><head><title>" + title + "</title></head><body>Words</body></html>"
	}
	type ans struct{ ct, body string }
	answers := map[string]ans{
		"/":               {"text/html; charset=utf-8", page("")},
		"/a/b.html":       {"text/html", page(" ")},
		"/report.pdf":     {"text/html", page("")}, // a page about the file, not the file
		"/view":           {"text/html", page("Q3 figures.xlsx")},
		"/deck.pptx":      {"application/octet-stream", "PK"},
		"/paper.pdf":      {"application/octet-stream", "%PDF-1.4"},
		"/raw":            {"application/x-unknown", "%PDF-1.4"},
		"/data.json":      {"application/json", " {}\n"},
		"/feed":           {"application/atom+xml", "<a/>"},
		"/plain":          {"text/plain", "%PDF is not at the start of a PDF"},
		"/v1.2":           {"text/plain", "x"},
		"/long":           {"text/html", page(strings.Repeat("é", 70))},
		"/odd":            {"text/html", page(`a/b\c:d*e?f"g|h` + "\x01")},
		"/none":           {"", page("Old server")},
		"/notes/todo.md":  {"text/plain", "x"},
		"/html-about-pdf": {"text/html", "%PDF-1.4 is how a PDF starts"},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.UserAgent(), "Outpost/") || !strings.Contains(r.Header.Get("Accept"), "text/html") {
			t.Errorf("asked as %q, for %q", r.UserAgent(), r.Header.Get("Accept"))
		}
		a, ok := answers[r.URL.Path]
		if !ok {
			w.WriteHeader(410)
			return
		}
		w.Header()["Content-Type"] = []string{a.ct}
		if a.ct == "" {
			w.Header()["Content-Type"] = nil
		}
		fmt.Fprint(w, a.body)
	}))
	defer srv.Close()
	for p, want := range map[string]string{
		"/":               "127.0.0.1.txt",
		"/a/b.html":       "b.html",
		"/report.pdf":     "report.pdf.txt",
		"/view":           "Q3 figures.xlsx.txt",
		"/deck.pptx":      "deck.pptx",
		"/paper.pdf":      "paper.pdf",
		"/raw":            "raw.pdf",
		"/data.json":      "data.json",
		"/feed":           "feed.txt",
		"/plain":          "plain.txt",
		"/v1.2":           "v1.txt",
		"/long":           strings.Repeat("é", 60) + ".txt",
		"/odd":            "a-b-c-d-e-f-g-h-.txt",
		"/none":           "Old server.txt",
		"/notes/todo.md":  "todo.md",
		"/html-about-pdf": "html-about-pdf.txt",
	} {
		name, data, err := fetchURLDoc(t.Context(), " "+srv.URL+p+" ", true, 1<<20)
		if err != nil || name != want || len(data) == 0 {
			t.Errorf("%s: %q %q %v, want %q", p, name, data, err, want)
			continue
		}
		if strings.HasPrefix(answers[p].body, "<html>") && string(data) != "Words" {
			t.Errorf("%s: %q", p, data)
		}
		// What comes back can be attached.
		if strings.HasSuffix(name, ".txt") || strings.HasSuffix(name, ".md") {
			if _, err := readChatDocs([]imageUpload{{Name: name, Data: base64.StdEncoding.EncodeToString(data)}}); err != nil {
				t.Errorf("%s cannot be attached: %v", name, err)
			}
		}
	}
	if _, data, err := fetchURLDoc(t.Context(), srv.URL+"/v1.2", true, 1); err != nil || string(data) != "x" {
		t.Errorf("exactly as large as allowed: %v", err)
	}
	for _, bad := range []string{"", "/x", "http://", "https://:80/x", "file:///etc/passwd", "http://[bad"} {
		if _, _, err := fetchURLDoc(t.Context(), bad, true, 1<<20); err == nil || !strings.Contains(err.Error(), "not a web link") {
			t.Errorf("%q: %v", bad, err)
		}
	}
	if _, _, err := fetchURLDoc(t.Context(), srv.URL+"/gone", true, 1<<20); err == nil || !strings.Contains(err.Error(), "the link answered") {
		t.Errorf("a page that is gone: %v", err)
	}

	// The same through the page's route.
	c := &Controller{dataDir: t.TempDir()}
	post := func(body string) (int, map[string]any) {
		rec := httptest.NewRecorder()
		c.handleChatDocURL(rec, httptest.NewRequest("POST", "/", strings.NewReader(body)))
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}
	for _, body := range []string{`{"url":" "}`, `{"url":`} {
		if code, out := post(body); code != 400 || out["error"] != "paste a link" {
			t.Errorf("%s: %d %v", body, code, out)
		}
	}
	c.users = []*User{{ID: adminID, Role: roleAdmin}}
	c.settings.WebAllowPrivate = true
	answers["/blank"] = ans{"text/plain", " \n "}
	if code, out := post(`{"url":"` + srv.URL + `/blank"}`); code != 400 || out["error"] != "the link had no text" {
		t.Errorf("an empty page: %d %v", code, out)
	}
	code, out := post(`{"url":"` + srv.URL + `/v1.2"}`)
	if code != 200 || out["name"] != "v1.txt" || out["size"] != 1.0 || out["web"] != true || out["data"] != "data:application/octet-stream;base64,"+b64("x") {
		t.Errorf("a link: %d %v", code, out)
	}
}

func TestYouTubeLinksAndCaptions(t *testing.T) {
	for link, want := range map[string]string{
		"https://WWW.youtube.com/watch?v=abcdefghijk&t=5": "abcdefghijk", "https://m.youtube.com/watch?v=abcdef": "abcdef", "https://music.youtube.com/watch?v=abcdefghijk": "abcdefghijk",
		"https://youtu.be/abcdefghijk/more": "abcdefghijk", "https://youtube.com/shorts/abcdefghijk/": "abcdefghijk", "https://youtube.com/live/abcdefghijk&x": "abcdefghijk",
		"https://youtube.com/watch?v=abcde": "", "https://youtube.com/watch?v=" + strings.Repeat("a", 20): strings.Repeat("a", 20), "https://youtube.com/watch?v=" + strings.Repeat("a", 21): "",
		"https://youtube.com/watch?v=abc.defgh": "", "https://notyoutube.com/watch?v=abcdefghijk": "", "https://youtube.com/channel?v=abcdefghijk": "",
	} {
		u, _ := url.Parse(link)
		if got := youtubeID(u); got != want {
			t.Errorf("%s: %q", link, got)
		}
	}
	for host, want := range map[string]bool{"youtube.com": true, "WWW.YouTube.com": true, "notyoutube.com": false, "youtube.com.example.org": false} {
		if ytHostOK(host) != want {
			t.Errorf("captions from %s: %v", host, !want)
		}
	}
	tr := func(lang, kind string) ytTrack { return ytTrack{Lang: lang, Kind: kind} }
	for _, tc := range []struct {
		in   []ytTrack
		want int
	}{{[]ytTrack{tr("de", "asr"), tr("fr", "")}, 1}, {[]ytTrack{tr("de", ""), tr("en", "asr"), tr("en-GB", ""), tr("en", "")}, 2}, {[]ytTrack{tr("de", ""), tr("en", "asr")}, 1}} {
		if got := ytPickTrack(tc.in); got != &tc.in[tc.want] {
			t.Errorf("picked %+v of %+v", got, tc.in)
		}
	}
	got, err := ytFormatCaptions([]byte(`{"events":[{"tStartMs":1000},{"tStartMs":2000,"segs":[{"utf8":"a\nb"}]},{"tStartMs":31999,"segs":[{"utf8":"c"}]},{"tStartMs":32000,"segs":[{"utf8":"d"}]},{"tStartMs":70000,"segs":[{"utf8":" \n"}]}]}`))
	if err != nil || got != "[0:02] a b c\n\n[0:32] d" {
		t.Errorf("captions %q %v", got, err)
	}

	var srv *httptest.Server
	pages := map[string]string{}
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Accept-Language") != "en" || !strings.Contains(r.UserAgent(), "Outpost/") {
			t.Errorf("asked as %q in %q", r.UserAgent(), r.Header.Get("Accept-Language"))
		}
		body, ok := pages[r.URL.Path]
		if !ok {
			w.WriteHeader(500)
			return
		}
		fmt.Fprint(w, body)
	}))
	defer srv.Close()
	oldBase, oldOK := ytWatchBase, ytHostOK
	ytWatchBase, ytHostOK = srv.URL, func(string) bool { return true }
	defer func() { ytWatchBase, ytHostOK = oldBase, oldOK }()
	fetch := func() (string, string, error) {
		return fetchedDoc(fetchURLDoc(t.Context(), "https://youtu.be/abcdefghijk", true, 1<<20))
	}
	try := func(step, say string) {
		t.Helper()
		if _, _, err := fetch(); err == nil || !strings.Contains(err.Error(), say) {
			t.Errorf("%s: %v", step, err)
		}
	}
	try("the page fails", "YouTube answered")
	list := `{"captionTracks":[{"baseUrl":"` + srv.URL + `/cap","languageCode":"en"}]}`
	pages["/watch"] = `<title>x</title>{"captionTracks":[{"baseUrl":` // cut off
	try("a page that broke off", "no captions")
	pages["/watch"] = list
	try("the captions fail", "YouTube answered")
	pages["/cap"] = "<html>"
	try("captions in another form", "cannot read")
	pages["/cap"] = `{"events":[]}`
	try("no words", "captions were empty")
	pages["/cap"] = `{"events":[{"tStartMs":0,"segs":[{"utf8":"Hi"}]}]}`
	name, text, err := fetch()
	if err != nil || name != "YouTube abcdefghijk (transcript).txt" || !strings.HasPrefix(text, "YouTube abcdefghijk\nhttps://www.youtube.com/watch?v=abcdefghijk\nTranscript (captions, language en)\n\n[0:00] Hi") {
		t.Errorf("no title: %q %q %v", name, text, err)
	}
	pages["/watch"] = "<title>" + strings.Repeat("é", 70) + " - YouTube</title>" + list
	if name, _, _ := fetch(); name != strings.Repeat("é", 60)+" (transcript).txt" {
		t.Errorf("a long title: %q", name)
	}
	pages["/watch"] = "<title>What? a/b - YouTube</title>" + list
	if name, _, _ := fetch(); name != "What- a-b (transcript).txt" {
		t.Errorf("a title with signs: %q", name)
	}
}

func fetchedDoc(name string, data []byte, err error) (string, string, error) {
	return name, string(data), err
}

// ---------- pictures ----------

func TestChatPicturesAreKeptAndServed(t *testing.T) {
	c := chatController(t)
	ch := &Chat{ID: "c1", dir: c.chatsDir()}
	c.chats["c1"] = ch
	png := llmImage{Media: "image/png", B64: onePixelPNG}
	names, err := ch.saveImages([]llmImage{png, png})
	if err != nil || len(names) != 2 || names[0] == names[1] {
		t.Fatalf("saved %v %v", names, err)
	}
	if got := ch.imageURI(names[0]); got != "data:image/png;base64,"+onePixelPNG {
		t.Errorf("read back %q", got)
	}
	_ = os.WriteFile(filepath.Join(ch.imagesDir(), "page.png"), []byte("<html>"), 0o600)
	if ch.imageURI("page.png") != "" || ch.imageURI("gone.png") != "" {
		t.Error("something that is no picture")
	}
	if n, err := ch.saveImages(nil); n != nil || err != nil {
		t.Errorf("nothing to save: %v %v", n, err)
	}
	if _, err := os.Stat((&Chat{ID: "c3", dir: ch.dir}).imagesDir()); err == nil {
		t.Error("a folder for a chat without pictures")
	}
	m := http.NewServeMux()
	m.HandleFunc("GET /api/chats/{id}/image", c.handleChatImage)
	rec := chatDo(m, "GET", "/api/chats/c1/image?name="+names[0], "")
	if rec.Code != 200 || rec.Header().Get("Content-Type") != "image/png" || base64.StdEncoding.EncodeToString(rec.Body.Bytes()) != onePixelPNG || !strings.HasPrefix(rec.Header().Get("Cache-Control"), "private") {
		t.Errorf("served: %d %v", rec.Code, rec.Header())
	}
	for _, p := range []string{"/api/chats/gone/image?name=" + names[0], "/api/chats/c1/image?name=gone.png", "/api/chats/c1/image?name=page.png", "/api/chats/c1/image"} {
		if rec := chatDo(m, "GET", p, ""); rec.Code != 404 || !strings.Contains(rec.Body.String(), "error") {
			t.Errorf("%s: %d %s", p, rec.Code, rec.Body)
		}
	}
	block := &Chat{ID: "c2", dir: c.chatsDir()}
	_ = os.WriteFile(block.imagesDir(), nil, 0o600)
	if n, err := block.saveImages([]llmImage{png}); err == nil || n != nil {
		t.Errorf("nowhere to save: %v %v", n, err)
	}
}

func TestWhichNodeCanReadAPicture(t *testing.T) {
	c := twoNodeChat(t)
	c.models["see"] = &ModelRec{Name: "see", HFFiles: []string{"mmproj-x.gguf"}}
	if !c.models["see"].hasVision() {
		t.Fatal("the test's model reads no pictures")
	}
	c.conns["n"], c.conns["n2"] = &nodeConn{}, &nodeConn{}
	c.lastHB["n2"].LoadedModel = "see"
	for pref, want := range map[string]bool{"": true, "auto": true, "n": false, "n2": true, "model:see": true, "model:m": false, "model:gone": false} {
		if c.anyVisionNode(pref) != want {
			t.Errorf("%q: %v", pref, !want)
		}
	}
}

func TestPersonaLimits(t *testing.T) {
	got := cleanPersonas([]ChatPersona{{ID: strings.Repeat("i", 40), Name: strings.Repeat("é", 40), Text: "x"}, {ID: strings.Repeat("i", 41), Name: strings.Repeat("ü", 41), Text: "x"}, {ID: "a b", Name: "c", Text: "x"}, {ID: "a<b", Name: "d", Text: "x"}})
	if len(got) != 4 || len(got[0].ID) != 40 || got[0].Name != strings.Repeat("é", 40) || got[1].Name != strings.Repeat("ü", 40) || len(got[1].ID) > 40 || got[2].ID == "a b" || got[3].ID == "a<b" {
		t.Errorf("%+v", got)
	}
	if b, _ := json.Marshal(personasOrEmpty(nil)); string(b) != "[]" || len(personasOrEmpty(got)) != 4 {
		t.Errorf("none: %s", b)
	}
}

// ---------- long and thinking answers ----------

func TestSpeedAChatCountsOn(t *testing.T) {
	c := &Controller{nodes: map[string]*NodeRec{"gen": {Bench: &NodeBench{GenTPS: 20, TokPerSec: 9}}, "old": {Bench: &NodeBench{TokPerSec: 9}}, "none": {}}, lastHB: map[string]*Heartbeat{}}
	for id, want := range map[string]float64{"gen": 20, "old": 9, "none": 0, "gone": 0} {
		if got := c.nodeSpeed(id); got != want {
			t.Errorf("%s: %v", id, got)
		}
		if got := c.chatSpeed(id); got != want {
			t.Errorf("%s in a chat: %v", id, got)
		}
	}
	if n := thinkBudgetOf(1000); n != 550 {
		t.Errorf("thinking share %d", n)
	}
}

func TestThinkingLimitSaysWhy(t *testing.T) {
	infer := func(_ context.Context, s InferenceSpec) (*InferenceOutput, error) {
		return &InferenceOutput{FinishReason: "think_limit"}, nil
	}
	for budget, want := range map[int]string{thinkBudgetOf(4096): "share of the length limit", 512: "slow node"} {
		note := ""
		if _, err := withThinkBudget(infer, 4096, budget, &note)(t.Context(), InferenceSpec{Params: InferenceParams{MaxTokens: 4096}}); err != nil || !strings.Contains(note, want) {
			t.Errorf("%d: %q", budget, note)
		}
	}
	note := ""
	fails := func(_ context.Context, s InferenceSpec) (*InferenceOutput, error) { return nil, errors.New("gone") }
	if _, err := withThinkBudget(fails, 4096, 512, &note)(t.Context(), InferenceSpec{Params: InferenceParams{MaxTokens: 4096}}); err == nil || note != "" {
		t.Errorf("a node that failed: %v %q", err, note)
	}
	own := 0
	seen := func(_ context.Context, s InferenceSpec) (*InferenceOutput, error) {
		own = s.Params.ThinkBudget
		return &InferenceOutput{FinishReason: "think_limit"}, nil
	}
	if withThinkBudget(seen, 4096, 512, &note)(t.Context(), InferenceSpec{Params: InferenceParams{MaxTokens: 4096, ThinkBudget: 99}}); own != 99 || note != "" {
		t.Errorf("a call with a budget of its own: %d %q", own, note)
	}
}

func TestCutOffThinkingBecomesNotes(t *testing.T) {
	var got InferenceSpec
	think := strings.Repeat("é", 10000)
	infer := func(_ context.Context, s InferenceSpec) (*InferenceOutput, error) {
		got = s
		if s.Params.NoThink {
			return &InferenceOutput{Text: "plan"}, nil
		}
		return &InferenceOutput{FinishReason: "think_limit", Reasoning: " " + think + " END "}, nil
	}
	run := func(ctxTok int, second InferenceSpec) (notes int, used bool) {
		f := thinkingAsNotes(infer, ctxTok, &used)
		_, _ = f(t.Context(), InferenceSpec{Messages: []ChatMessage{{Role: "user", Content: "q"}}})
		second.Params.NoThink = true
		_, _ = f(t.Context(), second)
		_, after, ok := strings.Cut(got.Messages[len(got.Messages)-1].Content, "<notes>\n")
		if !ok {
			return 0, used
		}
		in, _, _ := strings.Cut(after, "\n</notes>")
		if !strings.HasSuffix(in, " END") {
			t.Errorf("the end of the thinking is missing: %q", in[max(0, len(in)-20):])
		}
		return len(in), used
	}
	ask := InferenceSpec{Messages: []ChatMessage{{Role: "user", Content: "q"}}, Params: InferenceParams{MaxTokens: 1000}}
	if n, used := run(100000, ask); !used || n < maxThinkNotes-5 || n > maxThinkNotes+5 {
		t.Errorf("with room: %d bytes, %v", n, used)
	}
	if ask.Messages[0].Content != "q" {
		t.Error("the caller's message was changed")
	}
	// Room is what the context leaves after the answer, the messages and the tools: 3 characters a token, less 400.
	room := func(ctxTok int) int { return (ctxTok-1000)*3 - 400 - 1 - 4 - 4 }
	if n, used := run(2000, ask); !used || n < room(2000)-5 || n > room(2000)+5 {
		t.Errorf("little room: %d bytes of %d", n, room(2000))
	}
	if n, used := run(1469, ask); used || n != 0 { // 998 bytes left
		t.Errorf("no room: %d bytes, %v", n, used)
	}
	pic := ask
	pic.Messages = []ChatMessage{{Role: "user", Content: "q", Images: []string{"x"}}}
	if _, used := run(3000, pic); used {
		t.Error("a picture takes room too")
	}
	tools := ask
	tools.Tools = []ToolDef{{}}
	tools.Tools[0].Function.Description = strings.Repeat("d", 2000)
	if _, used := run(2000, tools); used {
		t.Error("tools take room too")
	}
	after := ask
	after.Messages = []ChatMessage{{Role: "user", Content: "q"}, {Role: "tool", Content: "result"}}
	if n, used := run(100000, after); used || n != 0 {
		t.Errorf("after a tool's result: %d bytes, %v", n, used)
	}
}

func TestCarriedOnAnswerIsJoined(t *testing.T) {
	var outs []InferenceOutput
	calls := 0
	infer := func(_ context.Context, s InferenceSpec) (*InferenceOutput, error) {
		calls++
		if calls > len(outs) {
			return nil, errors.New("gone")
		}
		return &outs[calls-1], nil
	}
	run := func(ctxTok int, o ...InferenceOutput) (*InferenceOutput, string) {
		outs, calls = o, 0
		note := ""
		out, err := withAutoContinue(infer, ctxTok, 100, &note)(t.Context(), InferenceSpec{Params: InferenceParams{MaxTokens: 100}})
		if err != nil {
			t.Fatal(err)
		}
		return out, note
	}
	first := InferenceOutput{Text: "one ", FinishReason: "length", PromptTokens: 50, OutputTokens: 100, Reasoning: "hm", ThinkSecs: 3, TokensPerSec: 10, Model: "a"}
	out, note := run(0, first, InferenceOutput{Text: "two", FinishReason: "stop", OutputTokens: 5, Reasoning: "ah", ThinkSecs: 2, Model: "b"})
	if out.Text != "one two" || out.Reasoning != "hm\n\nah" || out.ThinkSecs != 5 || out.Model != "b" || out.TokensPerSec != 10 || note != "Carried on automatically 1 time after hitting the length limit." {
		t.Errorf("%+v %q", out, note)
	}
	out, note = run(0, first, InferenceOutput{Text: "two ", FinishReason: "length", TokensPerSec: 12}, InferenceOutput{Text: "three", FinishReason: "stop", TokensPerSec: 8})
	if out.Text != "one two three" || out.TokensPerSec != 8 || !strings.Contains(note, "2 times") {
		t.Errorf("%+v %q", out, note)
	}
	// The rest fails, or says nothing: what there is stays, still marked as cut.
	for _, more := range [][]InferenceOutput{nil, {{Text: " ", FinishReason: "stop"}}} {
		if out, note := run(0, append([]InferenceOutput{first}, more...)...); out.Text != "one " || out.FinishReason != "length" || note != "" {
			t.Errorf("%+v %q", out, note)
		}
	}
	// 50 + 100 + 100 tokens are needed.
	if run(250, first, InferenceOutput{Text: "x", FinishReason: "stop"}); calls != 2 {
		t.Errorf("just enough room: %d calls", calls)
	}
	if run(249, first, InferenceOutput{Text: "x", FinishReason: "stop"}); calls != 1 {
		t.Errorf("one token short: %d calls", calls)
	}
	tool := first
	tool.ToolCalls = make([]WireToolCall, 1)
	if run(0, tool, tool); calls != 1 {
		t.Error("a tool call was carried on")
	}
	if tailBytes("aéb", 2) != "b" || tailBytes("aéb", 3) != "éb" || tailBytes("aéb", 4) != "aéb" || tailBytes("\xa9\xa9\xa9", 2) != "" {
		t.Error("the end of a text")
	}
}

func TestAnswerAfterThinkingKeepsWhatItHas(t *testing.T) {
	think := &InferenceOutput{Reasoning: "so", ThinkSecs: 3, FinishReason: "stop"}
	try := func(ctx context.Context, noThink bool, second *InferenceOutput, err error) (*InferenceOutput, error, int) {
		calls := 0
		out, e := withAnswerAfterThinking(func(context.Context, InferenceSpec) (*InferenceOutput, error) {
			if calls++; calls == 1 {
				return think, nil
			}
			return second, err
		})(ctx, InferenceSpec{Params: InferenceParams{NoThink: noThink}})
		return out, e, calls
	}
	if out, err, _ := try(t.Context(), false, nil, errors.New("gone")); err != nil || out != think {
		t.Errorf("the second try failed: %+v %v", out, err)
	}
	if out, err, _ := try(t.Context(), false, nil, nil); err != nil || out != think {
		t.Errorf("no second answer: %+v %v", out, err)
	}
	if out, _, _ := try(t.Context(), false, &InferenceOutput{ToolCalls: make([]WireToolCall, 1)}, nil); len(out.ToolCalls) != 1 || out.Reasoning != "so" {
		t.Errorf("a tool call: %+v", out)
	}
	if out, _, _ := try(t.Context(), false, &InferenceOutput{Text: "a", Reasoning: "own", ThinkSecs: 1}, nil); out.Reasoning != "own" || out.ThinkSecs != 1 {
		t.Errorf("thinking of its own: %+v", out)
	}
	if _, _, calls := try(t.Context(), true, nil, nil); calls != 1 {
		t.Error("asked again though it was not to think")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if out, err, _ := try(ctx, false, nil, context.Canceled); err == nil || out != nil {
		t.Errorf("stopped by the person: %+v %v", out, err)
	}
}
