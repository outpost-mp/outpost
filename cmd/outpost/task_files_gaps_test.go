package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"mime/multipart"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Tests for what a person hands to a task (files, a zip of code), for the kept model calls and for the hardware
// advice, that mutation testing (testing/mutate) showed were missing.

// zipPairs makes an archive from name, text pairs, in that order.
func zipPairs(t *testing.T, pairs ...string) []byte {
	t.Helper()
	var b bytes.Buffer
	zw := zip.NewWriter(&b)
	for i := 0; i < len(pairs); i += 2 {
		w, err := zw.Create(pairs[i])
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprint(w, pairs[i+1])
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// treeOf is the files below dir with their text, as "path=text" lines in order.
func treeOf(t *testing.T, dir string) string {
	t.Helper()
	var out []string
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			b, _ := os.ReadFile(p)
			rel, _ := filepath.Rel(dir, p)
			out = append(out, filepath.ToSlash(rel)+"="+string(b))
		}
		return nil
	})
	return strings.Join(out, " ")
}

func TestAttachedZipLaysOutTheCode(t *testing.T) {
	for _, tc := range []struct {
		name  string
		files []string
		want  string
	}{
		{"one folder around everything is taken off", []string{"app-main/", "", "app-main/a.txt", "1", "app-main/src/b.txt", "2"}, "a.txt=1 src/b.txt=2"},
		{"files at the top stay where they are", []string{"src/b.txt", "2", "a.txt", "1"}, "a.txt=1 src/b.txt=2"},
		{"two folders are both kept", []string{"web/x", "1", "api/y", "2", "web/z", "3"}, "api/y=2 web/x=1 web/z=3"},
		{"folders that only start alike", []string{"app/x", "1", "app2/y", "2"}, "app/x=1 app2/y=2"},
		{"one file at the top", []string{"a.txt", "1"}, "a.txt=1"},
		{"made on Windows", []string{`app\a.txt`, "1", `app\src\b.txt`, "2"}, "a.txt=1 src/b.txt=2"},
		{"with ./ in front", []string{"./app/a.txt", "1", "./app/b.txt", "2"}, "a.txt=1 b.txt=2"},
		{"what a Mac adds does not count", []string{"app/a.txt", "1", "__MACOSX/app/._a.txt", "x", "app/.DS_Store", "x", "app/.git/hooks/pre-commit", "x", "app/sub/GIT~1/config", "x"}, "a.txt=1"},
		{"names that only look like git's", []string{"git~/a", "1", "git~x/b", "2", ".gitignore", "3", "git~12a/c", "4"}, ".gitignore=3 git~/a=1 git~12a/c=4 git~x/b=2"},
		{"nothing in it", nil, ""},
	} {
		dir := t.TempDir()
		n, err := unpackAttachedZip(zipPairs(t, tc.files...), dir)
		if got := treeOf(t, dir); err != nil || got != tc.want || n != strings.Count(got, "=") {
			t.Errorf("%s: %d files, %v\n got %s\nwant %s", tc.name, n, err, got, tc.want)
		}
	}
	if _, err := unpackAttachedZip([]byte("PK but not a zip"), t.TempDir()); err == nil || !strings.Contains(err.Error(), "not a valid zip") {
		t.Errorf("a damaged archive: %v", err)
	}
	out := t.TempDir()
	if _, err := unpackAttachedZip(zipPairs(t, "a/../../x", "1", "b", "2"), filepath.Join(out, "repo")); err == nil || !strings.Contains(err.Error(), "unsafe path") {
		t.Errorf("a path that leaves the folder: %v", err)
	}
	if _, err := os.Stat(filepath.Join(out, "x")); err == nil {
		t.Error("a file was written outside the folder")
	}
	// The folder cannot be written: an error, not a task that starts without its code.
	blocked := filepath.Join(t.TempDir(), "file")
	_ = os.WriteFile(blocked, nil, 0o600)
	if n, err := unpackAttachedZip(zipPairs(t, "a", "1"), blocked); err == nil || n != 0 {
		t.Errorf("into something that is no folder: %d %v", n, err)
	}
	taken := t.TempDir()
	_ = os.Mkdir(filepath.Join(taken, "a"), 0o755)
	if n, err := unpackAttachedZip(zipPairs(t, "a", "1", "b", "2"), taken); err == nil || n != 0 {
		t.Errorf("over a folder of the same name: %d %v", n, err)
	}
	// A file whose checksum is wrong was damaged on the way.
	bad := zipPairs(t, "a.txt", "some words that are stored and then damaged in the archive")
	i := bytes.Index(bad, []byte("a.txt")) + len("a.txt") + 4
	bad[i] ^= 0x55
	if _, err := unpackAttachedZip(bad, t.TempDir()); err == nil {
		t.Error("a file with a wrong checksum was accepted")
	}
}

func TestAttachedZipWithTooManyFiles(t *testing.T) {
	many := func(n int) []byte {
		var b bytes.Buffer
		zw := zip.NewWriter(&b)
		for i := range n {
			_, _ = zw.CreateHeader(&zip.FileHeader{Name: fmt.Sprintf(".git/%d", i)}) // left out when unpacked, so the test writes nothing
		}
		_ = zw.Close()
		return b.Bytes()
	}
	if _, err := unpackAttachedZip(many(maxZipEntries), t.TempDir()); err != nil {
		t.Errorf("exactly the limit: %v", err)
	}
	if _, err := unpackAttachedZip(many(maxZipEntries+1), t.TempDir()); err == nil || !strings.Contains(err.Error(), "20000 entries") {
		t.Errorf("one more than the limit: %v", err)
	}
}

func attachTask(t *testing.T) *Task { return &Task{ID: "t1", dir: t.TempDir()} }

func TestAttachmentsAreKeptUnderTheirNames(t *testing.T) {
	c := &Controller{}
	task := attachTask(t)
	csv := []byte("a,b\n1,2\n")
	files := []attachedFile{{"notes.txt", []byte("one")}, {"notes.txt", []byte("two")}, {"notes.txt", []byte("three")}, {"data.csv", csv},
		{"code.ZIP", zipPairs(t, "x/a.go", "package a")}}
	if err := c.applyAttachments(task, files); err != nil {
		t.Fatal(err)
	}
	if got, want := treeOf(t, filepath.Join(task.dir, "attachments")), "2-notes.txt=two 3-notes.txt=three data.csv=a,b\n1,2\n notes.txt=one"; got != want {
		t.Errorf("kept %q, want %q", got, want)
	}
	if got := treeOf(t, task.repoDir()); got != "a.go=package a" || !task.Seeded {
		t.Errorf("starting files %q, marked %v", got, task.Seeded)
	}
	var list []string
	for _, a := range task.Attachments {
		list = append(list, fmt.Sprintf("%s/%s/%d/%d", a.Name, a.Kind, a.Bytes, a.Files))
	}
	if got := strings.Join(list, " "); got != fmt.Sprintf("notes.txt/text/3/0 2-notes.txt/text/3/0 3-notes.txt/text/5/0 data.csv/text/8/0 code.ZIP/zip/%d/1", len(files[4].Data)) {
		t.Errorf("listed %s", got)
	}

	empty := attachTask(t)
	if err := c.applyAttachments(empty, []attachedFile{{"e.zip", zipPairs(t, ".git/x", "1")}}); err != nil || empty.Seeded {
		t.Errorf("an archive with nothing to use: %v, marked as starting files %v", err, empty.Seeded)
	}
	full := bytes.Repeat([]byte("x"), maxTextAttachment)
	if err := c.applyAttachments(attachTask(t), []attachedFile{{"big.txt", full}}); err != nil {
		t.Errorf("exactly 1 MB: %v", err)
	}
	for name, f := range map[string]attachedFile{
		"larger than 1 MB":     {"big.txt", append(full, 'x')},
		"is not a text file":   {"photo.raw", []byte{0xff, 0xfe, 'a'}},
		"is not a text file. ": {"tool.bin", []byte("text\x00more")},
		"code.zip: not a":      {"code.zip", []byte("nope")},
	} {
		task := attachTask(t)
		err := c.applyAttachments(task, []attachedFile{{"first.txt", []byte("1")}, f})
		if err == nil || !strings.Contains(err.Error(), name) || !strings.Contains(err.Error(), f.Name) {
			t.Errorf("%s: %v", f.Name, err)
		}
		if got := treeOf(t, task.dir); f.Name != "code.zip" && got != "" {
			t.Errorf("%s was refused, but the file before it was kept: %s", f.Name, got)
		}
	}
	// Nowhere to put them: the person hears of it, instead of a task that never saw the file.
	for name, block := range map[string]string{"attachments": "attachments", "a file": "attachments/x.txt"} {
		task := attachTask(t)
		p := filepath.Join(task.dir, block)
		if name == "attachments" {
			_ = os.WriteFile(p, nil, 0o600)
		} else {
			_ = os.MkdirAll(p, 0o755)
		}
		if err := c.applyAttachments(task, []attachedFile{{"x.txt", []byte("1")}}); err == nil || len(task.Attachments) != 0 {
			t.Errorf("%s cannot be saved: %v, listed %v", name, err, task.Attachments)
		}
	}
}

func TestAttachedDocumentsAreKeptAsText(t *testing.T) {
	c := &Controller{}
	doc := []byte(`{\rtf1 Quarterly figures}`)
	task := attachTask(t)
	if err := c.applyAttachments(task, []attachedFile{{"q.rtf", doc}, {"q.rtf", doc}, {"q.rtf.txt", []byte("typed")}}); err != nil {
		t.Fatal(err)
	}
	got := treeOf(t, filepath.Join(task.dir, "attachments"))
	if !strings.Contains(got, "2-q.rtf.txt=Quarterly figures") || !strings.Contains(got, " q.rtf.txt=Quarterly figures") || !strings.Contains(got, "2-q.rtf.txt.txt=") && strings.Count(got, "typed") != 1 {
		t.Errorf("kept %q", got)
	}
	if a := task.Attachments[0]; a.Kind != "doc" || a.Words != 2 || a.Bytes != int64(len(doc)) {
		t.Errorf("listed as %+v", a)
	}
	for _, block := range []string{"attachments", "attachments/q.rtf.txt"} {
		task := attachTask(t)
		if block == "attachments" {
			_ = os.WriteFile(filepath.Join(task.dir, block), nil, 0o600)
		} else {
			_ = os.MkdirAll(filepath.Join(task.dir, block), 0o755)
		}
		if err := c.applyAttachments(task, []attachedFile{{"q.rtf", doc}}); err == nil || len(task.Attachments) != 0 {
			t.Errorf("a document that cannot be saved: %v", err)
		}
	}
	if err := c.applyAttachments(attachTask(t), []attachedFile{{"q.docx", []byte("no document")}}); err == nil {
		t.Error("a damaged document was accepted")
	}
}

func TestAttachmentsInThePlannersPrompt(t *testing.T) {
	c := &Controller{}
	if got := attachmentContext(attachTask(t), 1000); got != "" {
		t.Errorf("no files: %q", got)
	}
	task := attachTask(t)
	if err := c.applyAttachments(task, []attachedFile{{"code.zip", zipPairs(t, "a.go", "package secret")}, {"a.txt", []byte("alpha")}, {"q.rtf", []byte(`{\rtf1 Quarterly figures}`)}}); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(filepath.Join(task.dir, "attachments", "gone.txt"))
	task.Attachments = append(task.Attachments, Attachment{Name: "gone.txt", Kind: "text"})
	got := attachmentContext(task, 1000)
	if !strings.HasPrefix(got, "Attached files for context:\n<<<FILE a.txt>>>\nalpha\n<<<END>>>\n") || strings.Count(got, "Attached files") != 1 ||
		!strings.Contains(got, "Quarterly figures") || strings.Contains(got, "secret") || strings.Contains(got, "gone") || strings.Contains(got, "code.zip") || !strings.HasSuffix(got, "\n\n") {
		t.Errorf("the prompt:\n%s", got)
	}
	// The exact room a file needs, and one byte less.
	one := attachTask(t)
	_ = c.applyAttachments(one, []attachedFile{{"a.txt", []byte("alpha")}})
	if got := attachmentContext(one, 45); !strings.Contains(got, "alpha") {
		t.Errorf("just enough room: %s", got)
	}
	if got := attachmentContext(one, 44); strings.Contains(got, "alpha") || !strings.Contains(got, "a.txt>>>\n(left out: too long") || !strings.HasPrefix(got, "Attached files") {
		t.Errorf("one byte short: %s", got)
	}
	doc := attachTask(t)
	_ = c.applyAttachments(doc, []attachedFile{{"q.rtf", []byte(`{\rtf1 Quarterly figures}`)}, {"r.rtf", []byte(`{\rtf1 Second}`)}})
	if got := attachmentContext(doc, 17+80+6+80); strings.Count(got, "Attached files") != 1 || !strings.Contains(got, "Quarterly") || !strings.Contains(got, "Second") {
		t.Errorf("two documents with just enough room:\n%s", got)
	}
	if got := attachmentContext(doc, 96); !strings.HasPrefix(got, "Attached files") || strings.Contains(got, "Quarterly") || !strings.Contains(got, "document q.rtf: left out") {
		t.Errorf("a document that is too long:\n%s", got)
	}
}

// formBody is a new-task form with its JSON part and files as name, text pairs.
func formBody(t *testing.T, payload string, files ...string) (body *bytes.Buffer, ctype string) {
	t.Helper()
	body = &bytes.Buffer{}
	mw := multipart.NewWriter(body)
	if payload != "" {
		_ = mw.WriteField("payload", payload)
	}
	for i := 0; i < len(files); i += 2 {
		w, err := mw.CreateFormFile("files", files[i])
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprint(w, files[i+1])
	}
	_ = mw.Close()
	return body, mw.FormDataContentType()
}

func TestNewTaskFormIsRead(t *testing.T) {
	read := func(body *bytes.Buffer, ctype string) (createReq, []attachedFile, error) {
		r := httptest.NewRequest("POST", "/api/tasks", body)
		r.Header.Set("Content-Type", ctype)
		return readCreateRequest(httptest.NewRecorder(), r)
	}
	req, files, err := read(bytes.NewBufferString(`{"prompt":"make it"}`), "application/json")
	if err != nil || req.Prompt != "make it" || files != nil {
		t.Errorf("plain: %+v %v %v", req, files, err)
	}
	if _, _, err := read(bytes.NewBufferString(`{"prompt":`), "application/json"); err == nil {
		t.Error("half a request was accepted")
	}
	b, ct := formBody(t, `{"prompt":"make it","cap_usd":1.5}`, `C:\work\notes.txt`, "one", "dir/b.txt", "two", "/", "skipped")
	req, files, err = read(b, ct)
	if err != nil || req.Prompt != "make it" || req.CapUSD != 1.5 || len(files) != 2 || files[0].Name != "notes.txt" || files[1].Name != "b.txt" || string(files[1].Data) != "two" {
		t.Errorf("a form: %+v %v %v", req, files, err)
	}
	if b, ct := formBody(t, `{"prompt":`); true {
		if _, _, err := read(b, ct); err == nil || !strings.Contains(err.Error(), "write what the task") {
			t.Errorf("a form with half a request: %v", err)
		}
	}
	if _, _, err := read(bytes.NewBufferString("x"), "multipart/form-data"); err == nil {
		t.Error("a form with no boundary was accepted")
	}
	b, ct = formBody(t, `{"prompt":"x"}`, "a.txt", "some text")
	b.Truncate(b.Len() - 30)
	if _, _, err := read(b, ct); err == nil {
		t.Error("a form that broke off was accepted")
	}
}

func TestTaskAttachmentsLimitIsForAllTogether(t *testing.T) {
	half := strings.Repeat("x", maxAttachBytes/2)
	for extra, ok := range map[string]bool{"": true, "y": false} {
		b, ct := formBody(t, `{"prompt":"x"}`, "a.txt", half, "b.txt", half+extra)
		r := httptest.NewRequest("POST", "/api/tasks", b)
		r.Header.Set("Content-Type", ct)
		_, files, err := readCreateRequest(httptest.NewRecorder(), r)
		if (err == nil) != ok || ok && (len(files) != 2 || len(files[1].Data) != len(half)) || !ok && !strings.Contains(err.Error(), "larger than 50 MB") {
			t.Errorf("%d bytes over the limit: %d files, %v", len(extra), len(files), err)
		}
	}
}

// ---------- kept model calls ----------

func TestKeptCallsFitTheirRoom(t *testing.T) {
	c := stubController(t, "", "", "")
	keepOne := func(req, text, think string) *callCapture {
		c.settings.KeepCalls = 10
		c.recordCapture(chatCtx(), "n", "Chat", InferenceSpec{Messages: []ChatMessage{{Role: "user", Content: req, Images: []string{strings.Repeat("A", 4096)}}, {Role: "user", Content: "no picture"}}}, &InferenceOutput{Text: text, Reasoning: think}, nil)
		return c.captures.list[len(c.captures.list)-1]
	}
	cp := keepOne("hello", "answer", "thought")
	if cp.Cut || cp.Reply.Text != "answer" || cp.Reply.Reasoning != "thought" || !strings.Contains(string(cp.Request), "[picture, 4 KB, not kept]") || strings.Count(string(cp.Request), "images") != 1 {
		t.Errorf("a short call: %s %+v", cp.Request, cp.Reply)
	}
	room := captureMaxBytes - len(cp.Request)
	if cp := keepOne("hello", strings.Repeat("t", room-10), strings.Repeat("r", 10)); cp.Cut || len(cp.Reply.Text) != room-10 {
		t.Error("a reply that just fits was cut")
	}
	cp = keepOne("hello", strings.Repeat("t", room), strings.Repeat("r", room))
	if !cp.Cut || !strings.Contains(cp.Reply.Reasoning, "[… cut") || !strings.Contains(cp.Reply.Text, "[… cut") {
		t.Fatalf("a long reply is not marked as cut: %v", cp.Cut)
	}
	if n := strings.Count(cp.Reply.Reasoning, "r"); n < room/4 || n > room/4+10 {
		t.Errorf("%d characters of thinking kept, of room for %d", n, room/4)
	}
	if n := len(cp.Reply.Text) + len(cp.Reply.Reasoning); n < room || n > room+200 {
		t.Errorf("%d bytes kept in room for %d", n, room)
	}
	// Quotes are written twice: the text is cut until that fits too, and as little as possible.
	cp = keepOne(strings.Repeat(`"`, captureMaxBytes), "answer", "")
	if n := len(cp.Request); !cp.Cut || !json.Valid(cp.Request) || n > captureMaxBytes*3/4 || n < captureMaxBytes/3 || cp.Reply.Text != "answer" {
		t.Errorf("a request full of quotes: %d bytes, cut %v", n, cp.Cut)
	}
}

func TestKeptCallsCanBeReadOnceKept(t *testing.T) {
	g := newAccountsRig(t)
	g.c.settings.KeepCalls = 10
	for _, text := range []string{"first", "second", "third"} {
		g.c.recordCapture(chatCtx(), "n", "Chat", InferenceSpec{}, &InferenceOutput{Text: text, Model: "m"}, errors.New("late"))
	}
	ids := []string{}
	for _, cp := range g.c.captures.list {
		ids = append(ids, cp.ID)
	}
	w := g.call("GET", "/api/calls/"+ids[1], "", "sA")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"second"`) || !strings.Contains(w.Body.String(), "late") {
		t.Errorf("one call: %d %s", w.Code, w.Body)
	}
	if log := auditText(g.c); !strings.Contains(log, "calls.view") || !strings.Contains(log, ids[1]) {
		t.Errorf("reading a kept call is not in the audit log: %s", log)
	}
	for _, cp := range g.c.captures.list[:2] {
		cp.At = time.Now().Add(-captureLife - time.Second)
	}
	if w := g.call("GET", "/api/calls/"+ids[1], "", "sA"); w.Code != 404 || !strings.Contains(w.Body.String(), "no longer kept") {
		t.Errorf("one that is a day old: %d %s", w.Code, w.Body)
	}
	if n := len(g.c.captures.list); n != 1 {
		t.Errorf("%d kept", n)
	}
	g.c.clearCaptures()
	if w := g.call("GET", "/api/calls", "", "sA"); w.Code != 200 || !strings.Contains(w.Body.String(), `"calls":[]`) {
		t.Errorf("after clearing: %d %s", w.Code, w.Body)
	}
	// Never for an answer that nobody would be told about.
	g.c.recordCapture(withoutCapture(chatCtx()), "n", "Chat", InferenceSpec{}, nil, nil)
	g.c.settings.KeepCalls = 0
	g.c.recordCapture(chatCtx(), "n", "Chat", InferenceSpec{}, nil, nil)
	if n := len(g.c.captures.list); n != 0 {
		t.Errorf("%d calls kept that must not be", n)
	}
}

// ---------- hardware advice ----------

func TestAdviceNamesTheCheapestChange(t *testing.T) {
	const gb = int64(1) << 30
	cat := []CatalogEntry{{ID: "big", Label: "Big", Bytes: 60 * gb, Ctx: 4096}, {ID: "mid", Label: "Mid", Bytes: 20 * gb, Ctx: 4096}, {ID: "small", Label: "Small", Bytes: 4 * gb, Ctx: 4096},
		{ID: "tiny", Label: "Tiny", Bytes: 1 * gb, Ctx: 4096}, {ID: "pick", Label: "Pick", Bytes: 19 * gb, Ctx: 4096, Decision: true}, {ID: "newer", Label: "Newer", Bytes: 19 * gb, Ctx: 4096, NeedsBuild: "b9999"}}
	need := func(b int64) int64 { return estimateModelBytes(b, 4096) }
	card := advisorNode{Name: "card", VRAM: 8 * gb, RAM: 32 * gb, CanGPU: true, HasCard: true}
	box := advisorNode{Name: "box", RAM: 24 * gb, CanGPU: true}
	mac := advisorNode{Name: "mac", RAM: 64 * gb}

	got := adviceFor(cat, nil, []advisorNode{box, card}, 0)
	if len(got) != 2 || got[0].ID != "mid" || got[1].ID != "big" {
		t.Fatalf("the nearest step up comes first, without what cannot run at all: %+v", got)
	}
	vram := ceilGB(need(20*gb)*100/92 - 8*gb)
	if a := got[0]; a.Fit != fitSplit || a.Node != "card" || a.VNode != "card" || a.AddVRAM != vram || a.AddRAM != 0 ||
		a.Text != fmt.Sprintf("Runs on card only by spilling from the GPU into RAM, which is slow. About %d GB of GPU memory in card would run it fully on a GPU.", vram) {
		t.Errorf("mid: %+v", a)
	}
	ram := ceilGB((need(60*gb)-8*gb*92/100)*100/75 - 32*gb)
	if a := got[1]; a.Fit != fitNo || a.Node != "card" || a.AddRAM != ram || !strings.HasPrefix(a.Text, fmt.Sprintf("Fits no node today. About %d GB more RAM in card would let it run, slowly, from memory. ", ram)) {
		t.Errorf("big, wants %d GB: %+v", ram, a)
	}
	if got := adviceFor(cat, nil, []advisorNode{box, card}, 1); len(got) != 1 {
		t.Errorf("asked for one: %d", len(got))
	}
	// Without a card anywhere, what runs from RAM is fine, and a card would be a new one.
	got = adviceFor(cat, nil, []advisorNode{box}, 0)
	if len(got) == 0 || got[0].ID != "mid" || got[0].Node != "box" || got[0].VNode != "box (a new card)" || got[0].AddRAM != ceilGB(need(20*gb)*100/75-24*gb) {
		t.Errorf("one plain computer: %+v", got)
	}
	// A Mac shares its memory: no card to add, and it runs from RAM what fits there.
	got = adviceFor(cat, nil, []advisorNode{card, mac}, 0)
	last := got[len(got)-1]
	if last.ID != "big" || last.VNode != "card" {
		t.Errorf("a Mac and a card: %+v", got)
	}
	if got := adviceFor(cat[2:4], nil, []advisorNode{card}, 0); got == nil || len(got) != 0 {
		t.Errorf("everything runs well: %#v", got)
	}
	ramOnly := advisorNode{Name: "ram", RAM: 200 * gb, CanGPU: true}
	got = adviceFor(cat, nil, []advisorNode{card, ramOnly}, 0)
	if last := got[len(got)-1]; last.Fit != fitRAM || last.Node != "ram" || !strings.HasPrefix(last.Text, "Runs on ram from RAM on the CPU, which is slow.") {
		t.Errorf("runs from RAM elsewhere: %+v", last)
	}
	for b, want := range map[int64]int{1: 1, gb: 1, gb + 1: 2, 0: 1} {
		if got := ceilGB(b); got != want {
			t.Errorf("%d bytes: %d GB", b, got)
		}
	}
}

func TestAdviceReadsTheNodes(t *testing.T) {
	const gb = 1 << 30
	c := &Controller{nodes: map[string]*NodeRec{
		"z": {ID: "z", Name: "zeta", Hello: &Hello{OS: "linux", Arch: "amd64", VulkanAvailable: true, RAMBytes: 32 * gb, GPUs: []GPUInfo{{Vendor: "nvidia", VRAMBytes: 8 * gb}}}},
		"a": {ID: "a", Name: "Alpha", Hello: &Hello{OS: "darwin", Arch: "arm64", RAMBytes: 16 * gb, GPUs: []GPUInfo{{Vendor: "apple", VRAMBytes: 12 * gb}}}},
		"b": {ID: "b", Name: "beta", Hello: &Hello{OS: "linux", Arch: "amd64", VulkanAvailable: true, RAMBytes: 8 * gb}},
		"n": {ID: "n", Name: "new"},
	}}
	got := c.advisorNodesLocked()
	if len(got) != 3 || got[0].Name != "Alpha" || got[1].Name != "beta" || got[2].Name != "zeta" {
		t.Fatalf("nodes: %+v", got)
	}
	if a, b, z := got[0], got[1], got[2]; a.CanGPU || a.HasCard || !b.CanGPU || b.HasCard || !z.CanGPU || !z.HasCard || z.VRAM <= 0 || z.VRAM > 8*gb || a.VRAM != 0 {
		t.Errorf("what can be added: %+v", got)
	}
}

// attachRig is a controller with one project that has files, and a function that asks for a task with zips in it.
func attachRig(t *testing.T) (c *Controller, p *Project, create func(img string, zips ...[]byte) (*Task, int, error)) {
	c = chatController(t)
	c.tasks = map[string]*Task{}
	p = &Project{ID: "pA", Name: "A", dir: filepath.Join(c.dataDir, "projects", "pA"), slot: make(chan struct{}, 1)}
	c.projects = map[string]*Project{"pA": p}
	writeAt(t, filepath.Join(p.repoDir(), "main.go"), "mine")
	writeAt(t, filepath.Join(p.repoDir(), "same.go"), "same")
	retireTasksAtCleanup(t, c)
	return c, p, func(img string, zips ...[]byte) (*Task, int, error) {
		req := createReq{Project: "pA", Prompt: "p", Planner: "node:n"}
		if img != "" {
			req.Images = []imageUpload{{Name: "a.png", Data: img}}
		}
		var files []attachedFile
		for i, z := range zips {
			files = append(files, attachedFile{fmt.Sprintf("%d.zip", i), z})
		}
		return c.createTask(req, files, createOpts{Owner: adminID})
	}
}

func TestRefusedTaskLeavesTheProjectAlone(t *testing.T) {
	c, p, create := attachRig(t)
	writeAt(t, filepath.Join(p.repoDir(), "dir", "x.go"), "x")
	was := treeOf(t, p.repoDir())
	good := zipPairs(t, "x/main.go", "from the zip", "x/new.go", "n")
	for name, tc := range map[string]struct {
		img  string
		zips [][]byte
	}{
		"a picture that cannot be read": {"data:image/png;base64,bm90IGEgcGljdHVyZQ==", [][]byte{good}},
		"a second zip that is damaged":  {"", [][]byte{good, []byte("junk")}},
		"a path outside, further on":    {"", [][]byte{zipPairs(t, "a.go", "1", "z/../../../x", "2")}},
		"a file where a folder is":      {"", [][]byte{zipPairs(t, "a.go", "1", "dir", "2")}},
		"a folder where a file is":      {"", [][]byte{zipPairs(t, "a.go", "1", "main.go/b", "2")}},
	} {
		if _, code, err := create(tc.img, tc.zips...); err == nil || code != 400 {
			t.Errorf("%s: %d %v", name, code, err)
		}
		if got := treeOf(t, p.repoDir()); got != was {
			t.Errorf("%s: the project is now %s", name, got)
		}
	}
	if left, _ := os.ReadDir(c.tasksDir()); len(c.tasks) != 0 || len(left) != 0 {
		t.Errorf("%d tasks, %d folders left", len(c.tasks), len(left))
	}
}

func TestAttachedZipWaitsForTheTaskThatWorksInTheProject(t *testing.T) {
	_, p, create := attachRig(t)
	was := treeOf(t, p.repoDir())
	p.slot <- struct{}{} // another task works
	tk, _, err := create("", zipPairs(t, "main.go", "from the zip", "same.go", "same", "new.go", "n"))
	if err != nil {
		t.Fatal(err)
	}
	said := func(text string) bool {
		tk.mu.Lock()
		defer tk.mu.Unlock()
		for _, m := range tk.Messages {
			if strings.Contains(m.Text, text) {
				return true
			}
		}
		return false
	}
	waitFor(t, func() bool { return said("Another task in this project is not finished") })
	if got := treeOf(t, p.repoDir()); got != was {
		t.Errorf("under a running task the project became %s", got)
	}
	<-p.slot
	waitFor(t, func() bool { return said("Put 3 attached files into the project; 1 of them replaced") })
	want := "main.go=from the zip new.go=n same.go=same"
	if got := treeOf(t, p.repoDir()); got != want {
		t.Errorf("then it is %s", got)
	}
	if fileExists(tk.startDir()) {
		t.Error("the waiting files are still there")
	}
	waitFor(t, func() bool { return len(p.slot) == 0 })
	// What was replaced is kept, and other tasks see it as this task's change; an Undo or an edited request leaves it.
	if rounds := keptRounds(tk); len(rounds) != 1 || rounds[0].n != 0 || tk.fileBefore("main.go", 0).content != "mine" || len(rounds[0].m.Files) != 2 {
		t.Errorf("kept: %+v", rounds)
	}
	if len(tk.roundNumbers()) != 0 {
		t.Error("the files count as a request")
	}
	if n, err := tk.rewindTo(0); n != 0 || err != nil || treeOf(t, p.repoDir()) != want {
		t.Errorf("an edited request took back %d of its starting files: %v", n, err)
	}
}

func TestAttachedZipSurvivesAStopAndARestartOnTheWay(t *testing.T) {
	c, p, _ := attachRig(t)
	tk := &Task{ID: "t1", ProjectID: "pA", dir: filepath.Join(c.tasksDir(), "t1"), repo: p.repoDir(), Round: 1}
	t.Cleanup(tk.retire)
	if err := c.applyAttachments(tk, []attachedFile{{"a.zip", zipPairs(t, "main.go", "new", "b.go", "b")}}); err != nil || !tk.Seeded {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if c.placeStart(ctx, tk) || len(p.slot) != 0 || !strings.Contains(treeOf(t, p.repoDir()), "main.go=mine") {
		t.Error("a stopped task changed the project, or holds it")
	}
	// Cut off after the first file: the second run ends the work and still knows the original.
	if err := tk.keepStart(t.Context(), []string{"main.go", "b.go"}); err != nil {
		t.Fatal(err)
	}
	writeAt(t, filepath.Join(p.repoDir(), "main.go"), "new")
	if !c.placeStart(t.Context(), tk) || treeOf(t, p.repoDir()) != "b.go=b main.go=new same.go=same" || tk.fileBefore("main.go", 0).content != "mine" {
		t.Errorf("after a restart: %s", treeOf(t, p.repoDir()))
	}
	if !c.placeStart(t.Context(), tk) { // nothing left to do
		t.Error("the next planning does not start")
	}
}

func TestAttachedZipThatCannotBePlacedChangesNothing(t *testing.T) {
	c, p, _ := attachRig(t)
	tk := &Task{ID: "t1", ProjectID: "pA", dir: filepath.Join(c.tasksDir(), "t1"), repo: p.repoDir(), Round: 1, Status: "planning"}
	t.Cleanup(tk.retire)
	if err := c.applyAttachments(tk, []attachedFile{{"a.zip", zipPairs(t, "main.go", "new", "z", "z")}}); err != nil {
		t.Fatal(err)
	}
	writeAt(t, filepath.Join(p.repoDir(), "z", "x"), "x") // the task before made a folder there
	was := treeOf(t, p.repoDir())
	if c.placeStart(t.Context(), tk) {
		t.Error("the planning goes on")
	}
	tk.mu.Lock()
	status, why := tk.Status, tk.Error
	tk.mu.Unlock()
	if status != "failed" || !strings.Contains(why, "z is a folder") || treeOf(t, p.repoDir()) != was || len(p.slot) != 0 {
		t.Errorf("%s %q: %s", status, why, treeOf(t, p.repoDir()))
	}
	if err := os.RemoveAll(filepath.Join(p.repoDir(), "z")); err != nil {
		t.Fatal(err)
	}
	if !c.placeStart(t.Context(), tk) || treeOf(t, p.repoDir()) != "main.go=new same.go=same z=z" { // Try again
		t.Errorf("tried again: %s", treeOf(t, p.repoDir()))
	}
}

func TestTaskThatWaitsForItsProjectIsNotAtWork(t *testing.T) {
	c, p, create := attachRig(t)
	p.slot <- struct{}{} // the task ahead waits for a person
	tk, _, err := create("", zipPairs(t, "main.go", "z"))
	if err != nil {
		t.Fatal(err)
	}
	waits := func() bool {
		tk.mu.Lock()
		defer tk.mu.Unlock()
		return tk.projectWaits > 0
	}
	waitFor(t, waits)
	if c.checkStalled(time.Now().Add(20*time.Minute)) != 0 || c.tasksBusy() || c.anyTaskWorking() {
		t.Error("it counts as stuck or at work")
	}
	tk.mu.Lock()
	if tk.Status != "planning" { // where a restart has to go on
		t.Errorf("status %s", tk.Status)
	}
	for i := range tk.Events {
		tk.Events[i].Time = time.Now().Add(-time.Hour)
	}
	tk.placeMu.Lock() // the wait ends, the files are not there yet
	tk.mu.Unlock()
	<-p.slot
	waitFor(t, func() bool { return !waits() })
	if c.checkStalled(time.Now()) != 0 || !c.tasksBusy() || !c.anyTaskWorking() {
		t.Error("after the wait it is not at work, or stuck at once")
	}
	tk.placeMu.Unlock()
}

// placeRig is a project task with a zip that is not in the project yet, and a function that makes another task of the project.
func placeRig(t *testing.T, pairs ...string) (c *Controller, p *Project, tk *Task, mate func(id string) *Task) {
	c, p, _ = attachRig(t)
	mate = func(id string) *Task {
		x := &Task{ID: id, Title: id, ProjectID: "pA", dir: filepath.Join(c.tasksDir(), id), repo: p.repoDir(), Round: 1, Status: "done"}
		c.tasks[id] = x
		return x
	}
	tk = mate("zip")
	if err := c.applyAttachments(tk, []attachedFile{{"a.zip", zipPairs(t, pairs...)}}); err != nil {
		t.Fatal(err)
	}
	return c, p, tk, mate
}

func TestAttachedZipKeepsWorkDoneSinceARestartOnTheWay(t *testing.T) {
	c, p, tk, mate := placeRig(t, "main.go", "zip", "b.go", "b", "same.go", "new")
	if err := tk.keepStart(t.Context(), []string{"main.go", "b.go", "same.go"}); err != nil {
		t.Fatal(err)
	}
	writeAt(t, filepath.Join(p.repoDir(), "same.go"), "new") // this one was put there before the restart
	other := mate("t2")
	for _, f := range []string{"main.go", "b.go"} {
		if err := other.writeFile(f, "work of t2"); err != nil {
			t.Fatal(err)
		}
	}
	if !c.placeStart(t.Context(), tk) || treeOf(t, p.repoDir()) != "b.go=b main.go=zip same.go=new" {
		t.Errorf("the project is %s", treeOf(t, p.repoDir()))
	}
	for f, want := range map[string]string{"main.go": "work of t2", "b.go": "work of t2", "same.go": "same"} {
		if got := tk.fileBefore(f, 0).content; got != want {
			t.Errorf("kept of %s: %q", f, got)
		}
	}
	if _, err := c.putBack(other, 0); err == nil || !strings.Contains(err.Error(), "the files attached to") || strings.Contains(err.Error(), "Undo it there") {
		t.Errorf("undo of the other task: %v", err)
	}
	if err := mate("t3").writeFile("main.go", "later"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.putBack(tk, -1); err == nil || !strings.Contains(err.Error(), "Undo it there first") {
		t.Errorf("a later request can be undone, but the answer is %v", err)
	}
}

func TestFailedPlacementSparesWorkDoneSinceARestart(t *testing.T) {
	c, p, tk, mate := placeRig(t, "main.go", "zip", "same.go", "new", "z", "z")
	if err := tk.keepStart(t.Context(), []string{"main.go", "same.go", "z"}); err != nil {
		t.Fatal(err)
	}
	writeAt(t, filepath.Join(p.repoDir(), "same.go"), "new")
	if err := mate("t2").writeFile("main.go", "work of t2"); err != nil {
		t.Fatal(err)
	}
	writeAt(t, filepath.Join(p.repoDir(), "z", "x"), "x") // a folder where a file must go
	if c.placeStart(t.Context(), tk) || treeOf(t, p.repoDir()) != "main.go=work of t2 same.go=same z/x=x" {
		t.Errorf("the project is %s", treeOf(t, p.repoDir()))
	}
}

func TestStopOrDeleteDuringThePlacementPutsEverythingBack(t *testing.T) {
	for _, how := range []string{"stop", "delete"} {
		const n = 300
		var pairs []string
		for i := range n {
			pairs = append(pairs, fmt.Sprintf("d/f%03d.txt", i), "zip", fmt.Sprintf("new/f%03d.txt", i), "zip")
		}
		c, p, tk, _ := placeRig(t, append(pairs, "g", "g")...)
		for i := range n {
			writeAt(t, filepath.Join(p.repoDir(), fmt.Sprintf("d/f%03d.txt", i)), "mine")
		}
		was := treeOf(t, p.repoDir())
		ctx, cancel := context.WithCancel(t.Context())
		ended := make(chan bool, 1)
		go func() { ended <- c.placeStart(ctx, tk) }()
		waitFor(t, func() bool { return textAt(filepath.Join(p.repoDir(), "d/f003.txt")) == "zip" })
		if how == "delete" {
			c.deleteTaskNow(tk) // no run is noted in the task, as when the wait for it was given up
			if got := treeOf(t, p.repoDir()); got != was {
				t.Error("the delete ended with files of the zip in the project")
			}
		} else {
			cancel()
		}
		if <-ended {
			t.Errorf("%s: planning goes on", how)
		}
		cancel()
		if treeOf(t, p.repoDir()) != was || len(p.slot) != 0 || fileExists(filepath.Join(p.repoDir(), "new")) {
			t.Errorf("%s: the project is not as it was", how)
		}
		if how == "stop" && (!c.placeStart(t.Context(), tk) || textAt(filepath.Join(p.repoDir(), "new/f299.txt")) != "zip") {
			t.Error("a later message does not put the files there")
		}
		if how == "delete" && fileExists(tk.dir) {
			t.Error("the task's folder came back")
		}
	}
}

func TestFailureSaysWhenTheProjectIsNotAsItWas(t *testing.T) {
	c, p, tk, _ := placeRig(t, "main.go", "zip", "z", "z")
	if err := tk.keepStart(t.Context(), []string{"main.go"}); err != nil {
		t.Fatal(err)
	}
	writeAt(t, filepath.Join(p.repoDir(), "main.go"), "zip")
	writeAt(t, filepath.Join(p.repoDir(), "z", "x"), "x") // this fails it
	orig := filepath.Join(tk.roundDir(0), "orig", "main.go")
	if err := os.Rename(orig, orig+".away"); err != nil { // and this cannot be put back
		t.Fatal(err)
	}
	if c.placeStart(t.Context(), tk) {
		t.Error("planning goes on")
	}
	if strings.Contains(tk.Error, "left as it was") || !strings.Contains(tk.Error, "z is a folder") || !strings.Contains(tk.Error, "1 file of the project could not be put back") {
		t.Errorf("it says %q", tk.Error)
	}
	if err := os.Rename(orig+".away", orig); err != nil {
		t.Fatal(err)
	}
	if c.placeStart(t.Context(), tk) || textAt(filepath.Join(p.repoDir(), "main.go")) != "mine" || !strings.Contains(tk.Error, "left as it was") {
		t.Errorf("tried again: %q", tk.Error)
	}
}

// A restart cut the placing short, and the task is deleted before a run went on with it.
func TestDeleteAfterARestartDuringThePlacementPutsEverythingBack(t *testing.T) {
	c, p, tk, _ := placeRig(t, "main.go", "zip", "new.go", "n")
	was := treeOf(t, p.repoDir())
	if err := tk.keepStart(t.Context(), []string{"main.go", "new.go"}); err != nil {
		t.Fatal(err)
	}
	writeAt(t, filepath.Join(p.repoDir(), "main.go"), "zip")
	writeAt(t, filepath.Join(p.repoDir(), "new.go"), "n")
	c.deleteTaskNow(tk)
	if now := treeOf(t, p.repoDir()); now != was {
		t.Errorf("the project was %s and is %s", was, now)
	}
	if _, err := os.Stat(tk.dir); !os.IsNotExist(err) {
		t.Errorf("the task's folder: %v", err)
	}
}

// An update must not restart the controller while a finished task still commits and pushes.
func TestTaskThatStillPushesHoldsAnUpdate(t *testing.T) {
	c, _, tk, _ := placeRig(t, "main.go", "zip")
	if c.tasksBusy() {
		t.Fatal("busy with nothing going on")
	}
	tk.setHoldsProject(true)
	if !c.tasksBusy() {
		t.Error("the commit and push do not count")
	}
	tk.setHoldsProject(false)
	if c.tasksBusy() {
		t.Error("still busy afterwards")
	}
}
