package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// Tests for looking up earlier chats that mutation testing (testing/mutate) showed were missing: which chats come
// first, what is shown of them, reading a long one page by page, and keeping the index small and whole.

// recallBox is a person with recall on and no chats but those the test adds.
type recallBox struct {
	c  *Controller
	ct *clusterTools
}

func newRecallBox(t *testing.T) *recallBox {
	c, u := recallFixture(t)
	c.chats = map[string]*Chat{u.ID: u}
	return &recallBox{c, recallCT(c, u.ID)}
}

func (b *recallBox) add(id, title string, age time.Duration, texts ...string) *Chat {
	at := time.Now().Add(-age)
	ch := &Chat{ID: id, Owner: "u1", Title: title, Created: at, Updated: at, dir: b.c.chatsDir()}
	for i, x := range texts {
		ch.Messages = append(ch.Messages, ChatMsg{ID: fmt.Sprint(i), Role: []string{"user", "assistant"}[i%2], Text: x, At: at})
	}
	b.c.chats[id] = ch
	return ch
}

func (b *recallBox) search(args string) string {
	return b.ct.run(context.Background(), toolCall{Name: toolSearchChats, Args: args}, 100000)
}

// order is the ids in a search's answer, in the order they are listed.
func (b *recallBox) order(args string) string {
	var ids []string
	for l := range strings.Lines(b.search(args)) {
		if x, ok := strings.CutPrefix(l, "- "); ok {
			ids = append(ids, strings.Fields(x)[0])
		}
	}
	return strings.Join(ids, " ")
}

func TestRecallSearchOrder(t *testing.T) {
	b := newRecallBox(t)
	b.add("c_title", "Backup plan", 4*time.Hour, "How often?", "Daily.")
	b.add("c_text", "Disks", 3*time.Hour, "Is a backup enough?", "A nightly BACKUP is.")
	b.add("c_both", "Weekend", 50*time.Hour, "words", "nightly backup job", "again the nightly backup")
	b.add("c_new", "Paint", time.Hour, "Which colour?")
	b.add("c_empty", "Backup", time.Hour)
	b.add("c_blank", "Zinc", time.Hour, "", "")
	for args, want := range map[string]string{
		`{"query":"backup"}`:                       "c_title c_text c_both", // a title counts for three; then the newer
		`{"query":"nightly backup"}`:               "c_both c_text c_title",
		`{"query":"  Colour?? "}`:                  "c_new",
		`{"query":"backup backup backup nightly"}`: "c_both c_text c_title", // the same word said again counts once
		`{"query":"backup","days":1}`:              "c_title c_text",
		`{"query":"backup","max_chats":1}`:         "c_title",
		`{"query":"backup","max_chats":-3}`:        "c_title c_text c_both",
		`{"query":"what about the"}`:               "c_new c_blank c_text c_title c_both", // nothing to look for: the latest
		`{"query":""}`:                             "c_new c_blank c_text c_title c_both",
		`{"days":99999999}`:                        "c_new c_blank c_text c_title c_both",
	} {
		got := b.order(args)
		if strings.HasPrefix(want, "c_new c_blank") { // two chats of the same hour
			got = strings.Replace(got, "c_blank c_new", "c_new c_blank", 1)
		}
		if got != want {
			t.Errorf("%s: %s, want %s", args, got, want)
		}
	}
	out := b.search(`{"query":"backup","max_chats":2}`)
	if !strings.HasPrefix(out, "3 of the person's chats match (the best 2 shown).") {
		t.Errorf("a cut list: %s", out)
	}
	if out := b.search(`{"query":"backup","max_chats":3}`); !strings.HasPrefix(out, "3 of the person's chats match. ") {
		t.Errorf("a whole list: %s", out)
	}
	if out := b.search(`{"query":"zebra"}`); !strings.HasPrefix(out, `No earlier chat matches "zebra".`) || !strings.Contains(out, "words only") {
		t.Errorf("no match: %s", out)
	}
	for i := range 12 {
		b.add(fmt.Sprintf("m%02d", i), "Many", time.Duration(100+i)*time.Hour, "backup")
	}
	if got := strings.Fields(b.order(`{"query":"backup"}`)); len(got) != recallHits {
		t.Errorf("%d chats shown", len(got))
	}
	if got := strings.Fields(b.order(`{"query":"backup","max_chats":50}`)); len(got) != recallHits {
		t.Errorf("%d chats shown when asked for 50", len(got))
	}
	e := newRecallBox(t)
	if out := e.search(`{}`); !strings.Contains(out, "no other chats yet") || strings.Contains(out, "matches") {
		t.Errorf("no chats: %s", out)
	}
	if notes := strings.Join(e.ct.allNotes(), "|"); !strings.Contains(notes, "Searched your chats (0 found)") {
		t.Errorf("note: %s", notes)
	}
}

func TestRecallSearchShowsTheRightLine(t *testing.T) {
	b := newRecallBox(t)
	b.c.projects = map[string]*Project{"p1": {ID: "p1", Name: "Shed", Owner: "u1"}}
	pad := strings.Repeat("filler text here ", 20)
	ch := b.add("c1", "Notes", time.Hour, "Opening words.", "One about valves.", pad+"the valve and the gasket meet "+pad)
	ch.ProjectID, ch.Archived = "p1", true
	out := b.search(`{"query":"valve gasket"}`)
	if !strings.Contains(out, "the valve and the gasket meet") || strings.Contains(out, "One about") || strings.Contains(out, "Opening") || len(out) > 600 {
		t.Errorf("the message with most of the words is the one to show:\n%s", out)
	}
	if want := fmt.Sprintf("- c1 · “Notes” · last active %s · 3 messages · project Shed · archived\n  …", ch.Updated.Format("2006-01-02")); !strings.Contains(out, want) {
		t.Errorf("the line of the chat, want %q:\n%s", want, out)
	}
	b.add("c2", "Zinc roof", time.Hour, "", "Assistant first.", "Then the person.")
	if out := b.search(`{"query":"zinc"}`); !strings.Contains(out, "\n  Then the person.") || strings.Contains(out, "archived") || strings.Contains(out, "project") || strings.Contains(out, "close in meaning") {
		t.Errorf("a match in the title shows how the chat began:\n%s", out)
	}
	if out := b.search(`{}`); !strings.Contains(out, "\n  Opening words.") {
		t.Errorf("the list shows how each chat began:\n%s", out)
	}
	for _, tc := range [][3]string{{"gasket then valve", "valve gasket", "gasket then valve"}, {"  spaced \n out ", "", "spaced out"}, {"", "", ""}} {
		if got := recallSnippet(tc[0], strings.Fields(tc[1])); got != tc[2] {
			t.Errorf("snippet of %q: %q", tc[0], got)
		}
	}
	long := "gasket " + strings.Repeat("x", 300) + " valve"
	if got := recallSnippet(long, []string{"valve", "gasket"}); !strings.HasPrefix(got, "gasket") {
		t.Errorf("shown around the first word that is there: %q", got)
	}
	if got := recallWords("The CAT, the cat; a 3dp of x-ray 42 über!"); !slices.Equal(got, []string{"cat", "3dp", "ray", "über"}) {
		t.Errorf("words: %q", got)
	}
}

// Words and meaning are ranked together: a chat good at both beats one that is best at either.
func TestRecallRank(t *testing.T) {
	now := time.Now()
	ids := func(h []recallHit) string {
		recallRank(h)
		var out []string
		for _, x := range h {
			out = append(out, x.id)
		}
		return strings.Join(out, " ")
	}
	h := func(id string, score int, cos float32, age int) recallHit {
		return recallHit{id: id, score: score, cos: cos, byMeaning: cos > 0, updated: now.Add(-time.Duration(age) * time.Hour)}
	}
	for want, hits := range map[string][]recallHit{
		"both words meaning": {h("meaning", 0, .9, 1), h("words", 5, 0, 2), h("both", 4, .8, 9)},
		"b a c":              {h("a", 2, 0, 2), h("b", 3, 0, 3), h("c", 2, 0, 5)},
		"new mid old":        {h("old", 0, 0, 9), h("new", 0, 0, 1), h("mid", 0, 0, 5)},
		"m1 m2 m3":           {h("m3", 0, .6, 1), h("m1", 0, .8, 5), h("m2", 0, .7, 1)},
		"x y":                {h("y", 1, .7, 1), h("x", 3, .6, 9)}, // equal ranks: the better words
	} {
		if got := ids(hits); got != want {
			t.Errorf("order %s, want %s", got, want)
		}
	}
}

func TestRecallReadsALongChatInPages(t *testing.T) {
	b := newRecallBox(t)
	b.c.projects = map[string]*Project{"p1": {ID: "p1", Name: "Shed", Owner: "u1"}}
	read := func(args string) string {
		return b.ct.run(context.Background(), toolCall{Name: toolReadChat, Args: args}, 100000)
	}
	var texts []string
	for i := range 12 {
		texts = append(texts, fmt.Sprintf("<%d>", i)+strings.Repeat("é", 1500)+fmt.Sprintf("</%d>", i))
	}
	ch := b.add("c1", "Long", time.Hour, texts...)
	ch.Summary, ch.ProjectID = "It began with paint.", "p1"
	ch.Messages[2].Text = ""
	seen := map[int]int{}
	from, pages := 0, 0
	for from >= 0 {
		out := read(fmt.Sprintf(`{"chat_id":"c1","from":%d}`, from))
		if strings.Contains(out, "It began with paint.") != (from == 0) {
			t.Errorf("the summary belongs on the first page only (from %d)", from)
		}
		if len(out) > recallChatChars+500 {
			t.Errorf("a page of %d", len(out))
		}
		for i := range 12 {
			if strings.Contains(out, fmt.Sprintf("<%d>", i)) != strings.Contains(out, fmt.Sprintf("</%d>", i)) {
				t.Errorf("message %d is cut", i)
			}
			if strings.Contains(out, fmt.Sprintf("<%d>", i)) {
				seen[i]++
			}
		}
		next := -1
		if _, rest, ok := strings.Cut(out, "Call read_chat with from="); ok {
			fmt.Sscanf(rest, "%d", &next)
			if !strings.Contains(out, fmt.Sprintf("(Cut here: messages %d to 11 not shown.", next)) || next <= from {
				t.Fatalf("page from %d ends: %s", from, out[len(out)-200:])
			}
		}
		from = next
		if pages++; pages > 12 {
			t.Fatal("no end")
		}
	}
	for i := range 12 {
		if want := map[bool]int{true: 1}[i != 2]; seen[i] != want {
			t.Errorf("message %d was shown %d times", i, seen[i])
		}
	}
	if pages != 3 {
		t.Errorf("%d pages", pages)
	}
	out := read(`{"chat_id":"c1","from":-4}`)
	if !strings.Contains(out, "[0] Person, ") || !strings.Contains(out, "[1] Assistant, ") || strings.Contains(out, "[2]") || !strings.Contains(out, "12 messages. A record of an earlier conversation") {
		t.Errorf("from a number below zero: %.200s", out)
	}
	if notes := strings.Join(b.ct.allNotes(), "|"); !strings.Contains(notes, "Opened past chat “Long” [chat:c1:p1]") {
		t.Errorf("notes: %.300s", notes)
	}
	// One message longer than allowed is cut, and says so; one of just the length is not.
	b.add("c2", "Wall", time.Hour, strings.Repeat("ö", recallMsgChars), strings.Repeat("ü", recallMsgChars+1))
	out = read(`{"chat_id":"c2"}`)
	if n := strings.Count(out, "ö"); n != recallMsgChars || strings.Count(out, "(cut)") != 1 || strings.Count(out, "ü") != recallMsgChars {
		t.Errorf("%d kept, %d cut", n, strings.Count(out, "(cut)"))
	}
	if out := read(`{"chat_id":"chat_u"}`); !strings.Contains(out, "this chat") {
		t.Errorf("the chat being answered: %s", out)
	}
	// A message made from a web page marks the answer like one that read outside text.
	b.c.chats["c2"].Messages[0].Docs = []DocInfo{{Web: true}}
	b.ct = recallCT(b.c, "chat_u")
	read(`{"chat_id":"c2"}`)
	if !b.ct.isTainted() {
		t.Error("a chat with a web page in it did not mark the answer")
	}
}

func TestRecallReadMemoryNamesThePlace(t *testing.T) {
	b := newRecallBox(t)
	b.c.projects = map[string]*Project{"p1": {ID: "p1", Name: "Shed", Owner: "u1"}, "p2": {ID: "p2", Name: "Secret", Owner: adminID}}
	read := func() string {
		return b.ct.run(context.Background(), toolCall{Name: toolReadMemory, Args: `{}`}, 20000)
	}
	if out := read(); !strings.Contains(out, "not asked Outpost to remember anything") {
		t.Errorf("nothing yet: %s", out)
	}
	b.c.addMemory("u1", "Likes tea.", "", "")
	b.c.addMemory("u1", "Cedar only.", "p1", "")
	b.c.addMemory("u1", "Left the team.", "p2", "") // saved while they were in it
	day := time.Now().Format("2006-01-02")
	if out := read(); !strings.HasSuffix(out, "- Likes tea. (everywhere; saved "+day+")\n- Cedar only. (project Shed; saved "+day+")") {
		t.Errorf("facts: %s", out)
	}
	if notes := strings.Join(b.ct.allNotes(), "|"); !strings.Contains(notes, "Looked at your memory (2 facts)") {
		t.Errorf("notes: %s", notes)
	}
	b.c.settings.MemoryOff = true
	if out := (&recallTools{c: b.c, uid: "u1"}).readMemory(b.ct); !strings.Contains(out, "turned off") {
		t.Errorf("switched off meanwhile: %s", out)
	}
	if s := recallCT(b.c, "chat_u").recall.system(); strings.Contains(s, "read_memory") || !strings.Contains(s, "search_chats, then read_chat") {
		t.Errorf("the prompt offers memory although it is off: %s", s)
	}
}

func TestRecallSwitchIsKept(t *testing.T) {
	c, _ := recallFixture(t)
	c.saveUsersLocked()
	c.setChatRecall("u1", false)
	b, _ := os.ReadFile(filepath.Join(c.dataDir, "users.json"))
	if strings.Contains(string(b), `"chat_recall": true`) || strings.Contains(string(b), `"chat_recall":true`) {
		t.Error("switched off, but on again after a restart")
	}
	select {
	case <-c.recallIx.kicker():
	default:
		t.Error("the index is not told: what it holds stays until its next round")
	}
	// Without accounts it is the cluster's setting.
	c.users = nil
	for _, on := range []bool{true, false} {
		c.setChatRecall(adminID, on)
		if c.chatRecallOn(adminID) != on || c.settings.ChatRecall != on {
			t.Errorf("without accounts, set to %v", on)
		}
	}
	if (&Controller{}).newRecallTools("", "x") != nil {
		t.Error("tools for nobody")
	}
	if c.chatSentByOwner("chat_none") {
		t.Error("a chat that is gone is the owner's turn")
	}
	// Only a request that writes in the chat says who is writing.
	u := c.chats["chat_u"]
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/chats/{id}/export", func(http.ResponseWriter, *http.Request) {})
	c.noteChatSender(mux, httptest.NewRequest("GET", "/api/chats/chat_u/export", nil), &User{ID: adminID, Role: roleAdmin})
	if u.sender != "" {
		t.Error("reading a chat counted as writing in it")
	}
}

func TestRecallVectorFilesRoundTrip(t *testing.T) {
	c, _, _ := recallEmbedFixture(t)
	ctx := context.Background()
	c.recallIndexPass(ctx)
	had := maps.Clone(c.recallIx.chats)
	total := c.recallIx.total
	os.WriteFile(c.recallFile("chat_gone"), []byte("x"), 0o600)
	os.WriteFile(filepath.Join(c.chatsDir(), "note.txt"), []byte("x"), 0o600)
	c.recallIx = recallIndex{}
	c.recallLoad()
	for id, was := range had {
		now := c.recallIx.get(id)
		if now == nil || !slices.Equal(now.vecs, was.vecs) || !slices.Equal(now.Hash, was.Hash) || !slices.Equal(now.Msg, was.Msg) || now.FP != was.FP {
			t.Errorf("%s after a restart: %+v, was %+v", id, now, was)
		}
	}
	if len(c.recallIx.chats) != len(had) || c.recallIx.total != total {
		t.Errorf("%d chats, %d pieces after a restart", len(c.recallIx.chats), c.recallIx.total)
	}
	if _, err := os.Stat(c.recallFile("chat_gone")); err == nil {
		t.Error("vectors of a deleted chat stay on disk")
	}
	if _, err := os.Stat(filepath.Join(c.chatsDir(), "note.txt")); err != nil {
		t.Error("another file was removed")
	}
	good, _ := os.ReadFile(c.recallFile("chat_s1"))
	for name, b := range map[string][]byte{"cut short": good[:len(good)-1], "longer": append(slices.Clone(good), 0), "no line": []byte("{}"), "not JSON": []byte("x\n"),
		"no size": []byte(`{"dim":0,"hash":[],"msg":[]}` + "\n"), "huge": []byte(`{"dim":8193,"hash":[],"msg":[]}` + "\n"), "uneven": []byte(`{"dim":1,"hash":[1],"msg":[]}` + "\n1234")} {
		os.WriteFile(c.recallFile("chat_s1"), b, 0o600)
		c.recallIx = recallIndex{}
		c.recallLoad()
		if _, err := os.Stat(c.recallFile("chat_s1")); err == nil || c.recallIx.get("chat_s1") != nil {
			t.Errorf("%s: a damaged file was used or kept", name)
		}
	}
	// The next round makes it again; a first search after a restart reads the files by itself.
	c.recallIndexPass(ctx)
	c.recallIx = recallIndex{}
	if hits, why := c.recallMeaning(ctx, "gitea worker", map[string]bool{"chat_s1": true, "chat_s2": true}); len(hits) != 1 || hits["chat_s1"].msg != 0 || why != "" {
		t.Errorf("after a restart: %v %s", hits, why)
	}
}

func TestRecallIndexCounts(t *testing.T) {
	var ix recallIndex
	v := func(n int) *recallVecs { return &recallVecs{Hash: make([]uint64, n)} }
	ix.put("a", v(3))
	ix.put("b", v(4))
	ix.put("a", v(5))
	if ix.total != 9 {
		t.Errorf("%d pieces", ix.total)
	}
	if !ix.drop("a") || ix.drop("a") || ix.total != 4 {
		t.Errorf("after dropping one: %d", ix.total)
	}
	ix.leaveAlone("x", time.Now())
	if ix.leftAlone("y", time.Now()) || !ix.leftAlone("x", time.Now()) || ix.leftAlone("x", time.Now().Add(2*recallRetry)) || len(ix.failed) != 0 {
		t.Error("left alone")
	}
}

// When the index is full, the chats quiet for longest give way, never newer ones.
func TestRecallMakesRoom(t *testing.T) {
	c, _ := recallFixture(t)
	now := time.Now()
	up := map[string]time.Time{"old": now.Add(-3 * time.Hour), "mid": now.Add(-2 * time.Hour), "new": now}
	fill := func() {
		c.recallIx = recallIndex{}
		for id := range up {
			c.recallIx.put(id, &recallVecs{Hash: make([]uint64, 10)})
		}
		c.recallIx.total = recallIdxMaxTotal - 5
	}
	for _, tc := range []struct {
		age  time.Duration
		grow int
		ok   bool
		left string
	}{{time.Hour, 5, true, "mid new old"}, {time.Hour, 6, true, "mid new"}, {time.Hour, 16, true, "new"}, {time.Hour, 26, false, "new"}, {4 * time.Hour, 6, false, "mid new old"}} {
		fill()
		ok := c.recallMakeRoom("x", now.Add(-tc.age), tc.grow, up)
		if left := strings.Join(slices.Sorted(maps.Keys(c.recallIx.chats)), " "); ok != tc.ok || left != tc.left {
			t.Errorf("room for %d from %v ago: %v, left %s", tc.grow, tc.age, ok, left)
		}
	}
	fill()
	c.recallMakeRoom("x", now.Add(-time.Hour), 6, up)
	if !c.recallIx.leftAlone("old", now) {
		t.Error("the one that gave way is indexed again at once, and pushes out another")
	}
}

func TestRecallPassStopsAndGoesOn(t *testing.T) {
	c, _, f := recallEmbedFixture(t)
	ctx := context.Background()
	add := func(id string, age time.Duration, texts ...string) *Chat {
		ch := &Chat{ID: id, Owner: "u1", Updated: time.Now().Add(-age), dir: c.chatsDir()}
		for _, x := range texts {
			ch.Messages = append(ch.Messages, ChatMsg{Role: "user", Text: x})
		}
		c.chats[id] = ch
		return ch
	}
	embed := func(fn func(texts []string) (*EmbedResult, error)) {
		recallEmbedFn = func(c *Controller, ctx context.Context, role string, texts []string) (*EmbedResult, error) {
			if r, err := fn(texts); r != nil || err != nil {
				return r, err
			}
			return f.embed(c, ctx, role, texts)
		}
	}
	indexed := func() string { return strings.Join(slices.Sorted(maps.Keys(c.recallIx.chats)), " ") }
	c.chats = map[string]*Chat{}
	// A chat with nothing to index, one being answered, and one that changed a moment ago wait; the rest is done.
	add("blank", time.Hour, "")
	add("busy", time.Hour, "soup").Busy = "answering"
	add("fresh", time.Second, "soup")
	add("empty", time.Hour)
	add("fine", time.Hour, "soup")
	if more := c.recallIndexPass(ctx); more || indexed() != "fine" {
		t.Fatalf("indexed %q, more %v", indexed(), more)
	}
	if !c.recallIx.leftAlone("blank", time.Now()) || c.recallIx.leftAlone("busy", time.Now()) {
		t.Error("which are left alone")
	}
	// The newest first; a cancelled round says there is more to do.
	c.recallIx = recallIndex{loaded: true}
	c.chats = map[string]*Chat{}
	add("one", 3*time.Hour, "soup one")
	add("two", 1*time.Hour, "soup two")
	add("three", 2*time.Hour, "soup three")
	var asked []string
	cctx, cancel := context.WithCancel(ctx)
	embed(func(texts []string) (*EmbedResult, error) {
		asked = append(asked, texts...)
		if len(asked) == 2 {
			cancel()
		}
		return nil, nil
	})
	if more := c.recallIndexPass(cctx); !more || indexed() != "three two" || !slices.Equal(asked, []string{"Person: soup two", "Person: soup three"}) {
		t.Errorf("a stopped round: %q, asked %q", indexed(), asked)
	}
	// Three failures in a row: the node or the model, so the rest waits for the next round, not for an hour.
	c.recallIx = recallIndex{loaded: true}
	add("four", 4*time.Hour, "soup four")
	tries := 0
	embed(func([]string) (*EmbedResult, error) { tries++; return nil, errors.New("no node") })
	if more := c.recallIndexPass(ctx); more || tries != 3 || c.recallIx.leftAlone("four", time.Now()) || !c.recallIx.leftAlone("two", time.Now()) {
		t.Errorf("failing: %d tries, more %v", tries, more)
	}
	if c.recallIx.warned == "" {
		t.Error("nothing is logged")
	}
	c.recallIx = recallIndex{loaded: true}
	tries = 0
	embed(func([]string) (*EmbedResult, error) { tries++; return nil, context.DeadlineExceeded })
	c.recallIndexPass(ctx)
	if tries != 1 || c.recallIx.leftAlone("two", time.Now()) {
		t.Errorf("out of time: %d tries", tries)
	}
	// An answer from another model, or with vectors missing, is not mixed in.
	for _, r := range []*EmbedResult{{Model: "other", Vectors: [][]float32{{1}}}, {Model: "nomic-embed-text-v1.5-q8"}} {
		c.recallIx = recallIndex{loaded: true}
		embed(func([]string) (*EmbedResult, error) { return r, nil })
		if more := c.recallIndexPass(ctx); !more || indexed() != "" {
			t.Errorf("%s with %d vectors: %q, more %v", r.Model, len(r.Vectors), indexed(), more)
		}
	}
	// Vectors of another length than the ones kept: the chat starts over later.
	c.recallIx = recallIndex{loaded: true}
	embed(func([]string) (*EmbedResult, error) { return nil, nil })
	c.recallIndexPass(ctx)
	if c.recallIx.warned != "" || indexed() != "four one three two" {
		t.Fatalf("all indexed: %q, warned %q", indexed(), c.recallIx.warned)
	}
	c.chats["two"].Messages = append(c.chats["two"].Messages, ChatMsg{Role: "user", Text: "more"})
	embed(func([]string) (*EmbedResult, error) {
		return &EmbedResult{Model: "nomic-embed-text-v1.5-q8", Vectors: [][]float32{{1, 0}}}, nil
	})
	c.recallIndexPass(ctx)
	if indexed() != "four one three" || !c.recallIx.leftAlone("two", time.Now()) {
		t.Errorf("another length: %q", indexed())
	}
	if _, err := os.Stat(c.recallFile("two")); err == nil {
		t.Error("its file is kept")
	}
	// Switched off, or deleted, while the node was at it: nothing is kept.
	for name, stop := range map[string]func(){"switched off": func() { c.setChatRecall("u1", false) }, "deleted": func() { c.chats["one"].mu.Lock(); c.chats["one"].deleted = true; c.chats["one"].mu.Unlock() }} {
		c.setChatRecall("u1", true)
		c.recallIx = recallIndex{loaded: true}
		c.chats = map[string]*Chat{}
		add("one", time.Hour, "soup one")
		os.Remove(c.recallFile("one"))
		embed(func([]string) (*EmbedResult, error) { stop(); return nil, nil })
		c.recallIndexPass(ctx)
		if _, err := os.Stat(c.recallFile("one")); err == nil || indexed() != "" {
			t.Errorf("%s during the round: %q", name, indexed())
		}
	}
}

// One round embeds a bounded number of pieces, so a node is not held for long.
func TestRecallPassBudget(t *testing.T) {
	c, _, f := recallEmbedFixture(t)
	c.chats = map[string]*Chat{}
	for i := range 10 {
		ch := &Chat{ID: fmt.Sprintf("c%d", i), Owner: "u1", Updated: time.Now().Add(-time.Duration(i+1) * time.Hour), dir: c.chatsDir()}
		for j := range 60 {
			ch.Messages = append(ch.Messages, ChatMsg{Role: "user", Text: fmt.Sprintf("chat %d question %d", i, j)})
		}
		c.chats[ch.ID] = ch
	}
	if more := c.recallIndexPass(context.Background()); !more || f.count() != 480 || len(c.recallIx.chats) != 8 {
		t.Fatalf("first round: %d pieces, %d chats, more %v", f.count(), len(c.recallIx.chats), more)
	}
	if more := c.recallIndexPass(context.Background()); more || f.count() != 600 || c.recallIx.total != 600 {
		t.Fatalf("second round: %d pieces, more %v", f.count(), more)
	}
}

func TestRecallMeaningCuts(t *testing.T) {
	c, _, _ := recallEmbedFixture(t)
	c.recallIx.loaded = true
	const m = "nomic-embed-text-v1.5-q8"
	put := func(id, model string, vecs ...float32) {
		c.recallIx.put(id, &recallVecs{Model: model, Dim: 2, Hash: make([]uint64, len(vecs)/2), Msg: []int{-1, 4, 7}[:len(vecs)/2], vecs: vecs})
	}
	put("best", m, 0.1, 0, 0.9, 0, 0.3, 0)
	put("near", m, 0.76, 0)
	put("behind", m, 0.74, 0)
	put("low", m, 0.5, 0)
	put("older-model", "other", 1, 0)
	put("theirs", m, 1, 0)
	recallEmbedFn = func(*Controller, context.Context, string, []string) (*EmbedResult, error) {
		return &EmbedResult{Model: m, Vectors: [][]float32{{1, 0}}}, nil
	}
	may := map[string]bool{"best": true, "near": true, "behind": true, "low": true, "older-model": true}
	hits, why := c.recallMeaning(context.Background(), "q", may)
	if len(hits) != 2 || hits["best"] != (recallMeaningHit{0.9, 4}) || hits["near"].msg != -1 || why != "" {
		t.Errorf("hits: %v %s", hits, why)
	}
	if hits, why := c.recallMeaning(context.Background(), "q", map[string]bool{"older-model": true}); hits != nil || !strings.Contains(why, "not indexed") {
		t.Errorf("only vectors of another model: %v %s", hits, why)
	}
	recallEmbedFn = func(*Controller, context.Context, string, []string) (*EmbedResult, error) {
		return &EmbedResult{Model: m}, nil
	}
	if hits, why := c.recallMeaning(context.Background(), "q", may); hits != nil || !strings.Contains(why, "no vector") {
		t.Errorf("no vector: %v %s", hits, why)
	}
}

func TestRecallChunksKeepTurnsWhole(t *testing.T) {
	ch := &Chat{Title: " Paint ", Messages: []ChatMsg{{Role: "assistant", Text: "Hello."}, {Role: "user", Text: "Which?"}, {Role: "system", Text: "hidden"}, {Role: "assistant", Text: "Blue."}, {Role: "assistant", Text: "Or red."}}}
	got := recallChunks(ch)
	want := []recallChunk{{-1, "Chat: Paint"}, {0, "Assistant: Hello."}, {1, "Person: Which?\n\nAssistant: Blue.\n\nAssistant: Or red."}}
	if !slices.Equal(got, want) {
		t.Errorf("pieces: %+v", got)
	}
	ch = &Chat{Messages: []ChatMsg{{Role: "user", Text: strings.Repeat("é", recallIdxMsgChars) + "END"}}}
	n := 0
	for _, x := range recallChunks(ch) {
		n += strings.Count(x.text, "é")
		if strings.Contains(x.text, "END") {
			t.Error("past the limit of one message")
		}
	}
	if n != recallIdxMsgChars {
		t.Errorf("%d letters indexed", n)
	}
	ch = &Chat{}
	for i := range recallIdxMaxChunks + 10 {
		ch.Messages = append(ch.Messages, ChatMsg{Role: "user", Text: fmt.Sprint(i)})
	}
	got = recallChunks(ch)
	if len(got) != recallIdxMaxChunks || got[0].msg != 0 || got[31].msg != 31 || got[32].msg != 42 || got[63].msg != recallIdxMaxChunks+9 {
		t.Errorf("a long chat keeps its start and end: %v", got)
	}
}
