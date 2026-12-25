//go:build !windows

package main

import (
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Small tests for gaps that a random sample of breaks (testing/mutate) found all over the program.

// What a sandboxed command left behind is read only when it is a plain file of a sane size: a pipe would wait for ever,
// and a link can lead anywhere.
func TestOnlyPlainFilesAreReadOutsideTheSandbox(t *testing.T) {
	dir := t.TempDir()
	file, link, pipe := filepath.Join(dir, "file"), filepath.Join(dir, "link"), filepath.Join(dir, "pipe")
	if err := errors.Join(os.WriteFile(file, []byte("12345"), 0o600), os.Symlink(file, link), syscall.Mkfifo(pipe, 0o600)); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		path string
		max  int64
		ok   bool
	}{{file, 5, true}, {file, 4, false}, {link, 5, false}, {pipe, 5, false}, {dir, 1 << 20, false}, {filepath.Join(dir, "none"), 5, false}} {
		f, err := openPlainFile(c.path, c.max)
		if (err == nil) != c.ok || (f != nil) != c.ok {
			t.Errorf("%s, at most %d: %v", filepath.Base(c.path), c.max, err)
		}
		if f != nil {
			f.Close()
		}
	}
	if _, err := openPlainFile(file, 4); !errors.Is(err, errPackageTooBig) {
		t.Errorf("too big: %v", err)
	}
}

// The line at the top of the web UI says which way the controller's clock is off, once two nodes agree on it.
func TestWhichWayTheClockIsOff(t *testing.T) {
	for _, c := range []struct {
		skews []time.Duration
		want  string
	}{
		{[]time.Duration{3 * time.Hour, 3 * time.Hour}, "2 of 2 nodes say it is 3 hours behind"},
		{[]time.Duration{-3 * time.Hour, -3 * time.Hour, 0}, "2 of 3 nodes say it is 3 hours ahead"},
		{[]time.Duration{clockOffShow, clockOffShow}, "2 minutes behind"},
		{[]time.Duration{clockOffShow - time.Second, clockOffShow - time.Second}, ""},
		{[]time.Duration{3 * time.Hour}, ""},
		{[]time.Duration{3 * time.Hour, -3 * time.Hour}, ""},
	} {
		x := &Controller{nodes: map[string]*NodeRec{}}
		for i, s := range c.skews {
			id := string(rune('a' + i))
			x.nodes[id] = &NodeRec{ID: id}
			x.liveLocked(id).conn = &nodeConn{}
			x.liveLocked(id).setSkew(s)
		}
		if got := x.clockWarningLocked(time.Now()); (c.want == "") != (got == "") || !strings.Contains(got, c.want) {
			t.Errorf("%v: %q, want %q", c.skews, got, c.want)
		}
	}
	for d, want := range map[time.Duration]string{
		0: "0 seconds", 53 * time.Second: "53 seconds", 54 * time.Second: "1 minute", time.Minute: "1 minute", 89 * time.Second: "1 minute", 91 * time.Second: "2 minutes",
		-3 * time.Hour: "3 hours", 23 * time.Hour: "1 day", 21 * time.Hour: "21 hours", 400 * 24 * time.Hour: "1 year", 300 * 24 * time.Hour: "300 days",
	} {
		if got := spanText(d); got != want {
			t.Errorf("%s: %q, want %q", d, got, want)
		}
	}
}

// Thinking that a server leaves in the answer is taken out, however the pieces of the tags come.
func TestThinkingIsTakenOutOfAStream(t *testing.T) {
	for _, c := range []struct{ all, think, text string }{
		{"<think>one</think>\n\nTwo", "one", "Two"},
		{" \n<think>\nno end", "no end", ""},
		{"plain <think>no</think>", "", "plain <think>no</think>"},
		{"<thin", "", "<thin"},
		{"<think>a </thin b</think>c", "a </thin b", "c"},
		{"<think>a</</think>c</think>d", "a</", "c</think>d"},
		{"<think></think>x", "", "x"},
	} {
		for size := 1; size <= len(c.all); size++ {
			var s thinkSplitter
			var think, text string
			for i := 0; i < len(c.all); i += size {
				a, b := s.feed(c.all[i:min(i+size, len(c.all))])
				think, text = think+a, text+b
			}
			a, b := s.end()
			if think, text = think+a, text+b; strings.TrimSpace(think) != c.think || strings.TrimSpace(text) != c.text {
				t.Errorf("%q in pieces of %d: thinking %q, answer %q", c.all, size, think, text)
			}
		}
	}
}

// Marks count where a schema has keywords, not in names of properties or in data.
func TestMarksInASchema(t *testing.T) {
	for schema, want := range map[string]int{
		`{"x-mcp-header":"A"}`: 1,
		`{"properties":{"x-mcp-header":{"type":"string"},"b":{"x-mcp-header":"B"}}}`:       1,
		`{"anyOf":[{"x-mcp-header":"A"},{"items":{"x-mcp-header":"B"}}]}`:                  2,
		`{"default":{"x-mcp-header":"A"},"enum":[{"x-mcp-header":"A"}]}`:                   0,
		strings.Repeat(`{"items":`, 60) + `{"x-mcp-header":"A"}` + strings.Repeat("}", 60): 1,
		strings.Repeat(`{"items":`, 70) + `{"x-mcp-header":"A"}` + strings.Repeat("}", 70): 0, // too deep to follow
	} {
		var v any
		if err := json.Unmarshal([]byte(schema), &v); err != nil {
			t.Fatal(err)
		}
		if got := countMarks(v, 0); got != want {
			t.Errorf("%.80s: %d, want %d", schema, got, want)
		}
	}
	args := map[string]any{"a": map[string]any{"n": 3.0, "half": 0.5, "far": float64(1 << 53), "no": false, "s": "x", "list": []any{1}}}
	for k, want := range map[string]string{"n": "3", "half": "", "far": "", "no": "false", "s": "x", "list": "", "missing": ""} {
		if got, ok := argAt(args, []string{"a", k}); got != want || ok != (want != "") {
			t.Errorf("%s: %q %v, want %q", k, got, ok, want)
		}
	}
}

// Texts of other languages keep their shape: columns of a terminal, cuts, and which way round Hebrew and Arabic stand.
func TestTextsOfOtherLanguages(t *testing.T) {
	for s, want := range map[string]int{"abc": 3, "é": 1, "e\u0301": 1, "漢字": 4, "한": 2, "ｱ": 1, "Ａ": 2, "￥": 2, "🙂": 2, "🚀": 2, "🤖": 2, "豈": 2, "︰": 2, "𠀀": 2, "б": 1, "€": 1, "ﬀ": 1} {
		if got := columns(s); got != want {
			t.Errorf("%q takes %d columns, want %d", s, got, want)
		}
	}
	for n, want := range map[int]string{0: "", 1: "", 2: "é", 3: "é", 4: "éé", 9: "éé"} {
		if got := cutRunes("éé", n); got != want {
			t.Errorf("%d bytes of two letters: %q", n, got)
		}
	}
	for s, want := range map[string]int{"שלום": 1, "םולש": -1, "ם": 0, "שלום םולש": 0, "abc": 0, "": 0, "ארץ, מים": 2} {
		if got := endingsFit(s); got != want {
			t.Errorf("%q: %d, want %d", s, got, want)
		}
	}
	for in, want := range map[string]string{"\uFE8D": "ا", "\uFB2A": "שׁ", "a ½ ﬁ": "a ½ ﬁ", "\uFEFB x": "لا x"} {
		if got := plainForms(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{"": "", " ": "", "a": "a.", "a. ": "a."} {
		if got := sentence(in); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
}

// A model whose record names another one is not taken, and the others still are.
func TestARecordThatBelongsToAnotherModel(t *testing.T) {
	c := &Controller{dataDir: t.TempDir()}
	for dir, rec := range map[string]string{"right": `{"name":"right","status":"ready"}`, "wrong": `{"name":"right2","status":"ready"}`, "broken": `{"name":`} {
		p := filepath.Join(c.modelsStoreDir(), dir)
		if err := errors.Join(os.MkdirAll(p, 0o700), os.WriteFile(filepath.Join(p, "model.json"), []byte(rec), 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	c.loadModels()
	if len(c.models) != 1 || c.models["right"] == nil {
		t.Errorf("models after the start: %v", c.models)
	}
}

// A model server counts as killed for lack of memory only when it was killed and the machine's own count says so.
func TestKilledForMemoryNeedsBothSigns(t *testing.T) {
	killed, now := errors.New("signal: killed"), oomKills()
	if killedForMemory(killed, now) {
		t.Error("killed, but the machine did not run out of memory")
	}
	if now > 0 && !killedForMemory(killed, now-1) {
		t.Error("killed while the machine ran out of memory")
	}
	if now > 0 && (killedForMemory(errors.New("exit status 1"), now-1) || killedForMemory(nil, now-1)) {
		t.Error("it ended by itself")
	}
}

// Taking a file out of a resource leaves the word index and the vectors as if it had never been there.
func TestTheIndexAfterAFileIsRemoved(t *testing.T) {
	passages := func(res ...string) *stashIndex {
		ix := &stashIndex{dim: 2}
		for i, r := range res {
			ix.ps = append(ix.ps, Passage{Res: r, N: i + 1, Text: "the " + r + " pump needs " + strings.Repeat("oil ", len(r))})
			ix.vecs = append(ix.vecs, float32(len(r)), 1)
		}
		ix.build()
		return ix
	}
	ix := passages("one", "three", "eleven", "three", "nineteen")
	ix.drop(func(p Passage) bool { return p.Res == "none" })
	if len(ix.ps) != 5 {
		t.Fatal("something went without a reason")
	}
	ix.drop(func(p Passage) bool { return p.Res == "three" })
	want := passages("one", "eleven", "nineteen")
	if !slices.Equal(ix.vecs, want.vecs) || !slices.Equal(ix.lens, want.lens) || ix.sum != want.sum || ix.avg != want.avg || !ix.built() {
		t.Errorf("vectors %v, lengths %v, %d words, %v on average; want %v, %v, %d, %v", ix.vecs, ix.lens, ix.sum, ix.avg, want.vecs, want.lens, want.sum, want.avg)
	}
	for _, q := range []string{"nineteen pumps", "oil", "eleven", "three"} {
		got, _, _ := ix.bm25(q)
		exp, _, _ := want.bm25(q)
		if !maps.Equal(got, exp) {
			t.Errorf("%q: %v, want %v", q, got, exp)
		}
	}
	for n, want := range map[int][]int{1: {3}, 3: {3, 1, 2}, 9: {3, 1, 2, 4, 0}} {
		if got := best([]float32{1, 5, 5, 7, 2}, n); !slices.Equal(got, want) {
			t.Errorf("the best %d: %v, want %v", n, got, want)
		}
	}
}

// Someone who loses a project, or the account, has only that work stopped, and none of it goes on after a restart.
func TestWhoseWorkIsStopped(t *testing.T) {
	c := &Controller{dataDir: t.TempDir(), tasks: map[string]*Task{}, chats: map[string]*Chat{}}
	stopped := map[string]bool{}
	for _, x := range []struct{ id, owner, project, status string }{
		{"here", "u1", "p", "interrupted"}, {"asks", "u1", "p", "awaiting_approval"}, {"ended", "u1", "p", "done"}, {"failed", "u1", "p", "failed"},
		{"elsewhere", "u1", "q", "interrupted"}, {"theirs", "u2", "p", "interrupted"},
	} {
		c.tasks[x.id] = &Task{ID: x.id, Owner: x.owner, ProjectID: x.project, Status: x.status, AutoResume: true, dir: t.TempDir()}
		c.chats[x.id] = &Chat{ID: x.id, Owner: x.owner, ProjectID: x.project, cancel: func() { stopped[x.id] = true }}
	}
	now := func() string {
		var out []string
		for _, id := range slices.Sorted(maps.Keys(c.tasks)) {
			if tk := c.tasks[id]; tk.Status == "cancelled" && !tk.AutoResume {
				out = append(out, id)
			}
		}
		return strings.Join(out, " ")
	}
	c.stopWorkOf("u1", "p", "it is no longer shared with you")
	if got := now(); got != "asks here" {
		t.Errorf("tasks stopped: %q", got)
	}
	if got := strings.Join(slices.Sorted(maps.Keys(stopped)), " "); got != "asks ended failed here" {
		t.Errorf("conversations stopped: %q", got)
	}
	if m := c.tasks["here"].Messages; len(m) != 1 || !strings.Contains(m[0].Text, "no longer shared with you. Files written so far are kept") {
		t.Errorf("the task says %+v", m)
	}
	c.stopWorkOf("u1", "", "the account was switched off")
	if got := now(); got != "asks elsewhere here" || stopped["theirs"] || !stopped["elsewhere"] {
		t.Errorf("tasks stopped with the account: %q, conversations %v", got, stopped)
	}
}

// Damaged records are named in one notice and left where they are; the whole ones are used.
func TestDamagedRecordsAreNamed(t *testing.T) {
	c := &Controller{dataDir: t.TempDir()}
	type rec struct{ ID string }
	dir := filepath.Join(c.dataDir, "things")
	for id, text := range map[string]string{"a": `{"ID":"a"}`, "b": `{"ID":"other"}`, "c": `{"ID"`, "d": ""} {
		if err := os.MkdirAll(filepath.Join(dir, id), 0o700); err != nil {
			t.Fatal(err)
		}
		if id != "d" { // a folder somebody made
			if err := os.WriteFile(filepath.Join(dir, id, "rec.json"), []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "a file"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var used []string
	load := func(d string) {
		loadItems(c, "thing", d, "rec.json", func(x *rec) string { return x.ID }, func(folder string, x *rec) { used = append(used, filepath.Base(folder)+x.ID) })
	}
	load(dir)
	if !slices.Equal(used, []string{"aa"}) {
		t.Errorf("used: %q", used)
	}
	if n := c.recovered.notes; len(n) != 1 || !strings.HasPrefix(n[0], "2 things could not be read") || !strings.Contains(n[0], filepath.Join("things", "b", "rec.json")) || !strings.Contains(n[0], filepath.Join("things", "c", "rec.json")) {
		t.Errorf("notices: %q", n)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "c", "rec.json")); string(b) != `{"ID"` {
		t.Errorf("the damaged record was changed: %q", b)
	}
	if load(filepath.Join(c.dataDir, "missing")); len(c.recovered.notes) != 1 {
		t.Errorf("a folder that is not there yet: %q", c.recovered.notes)
	}
	if load(filepath.Join(dir, "a file")); len(c.recovered.notes) != 2 {
		t.Errorf("a folder that cannot be read: %q", c.recovered.notes)
	}
}

// Sign-ins that ran out while the controller was off are gone after the start.
func TestExpiredSignInsAreNotReadBack(t *testing.T) {
	c := sessionTestController(t.TempDir())
	for name, left := range map[string]time.Duration{"live": time.Hour, "over": -time.Minute} {
		c.sessions[sessionKey(name)] = savedSession{time.Now().Add(left), sessionMeta{User: "u1", Created: time.Now().Add(-2 * time.Hour)}}
	}
	if err := os.WriteFile(c.sessionsPath(), c.encodeSessionsLocked(), 0o600); err != nil {
		t.Fatal(err)
	}
	after := sessionTestController(c.dataDir)
	after.loadSessions()
	if _, ok := after.sessions[sessionKey("live")]; !ok || len(after.sessions) != 1 {
		t.Errorf("signed in after the start: %d", len(after.sessions))
	}
}
