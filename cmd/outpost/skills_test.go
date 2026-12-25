package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func skillMD(name, desc string, extra ...string) string {
	return "---\nname: " + name + "\ndescription: " + desc + "\n" + strings.Join(extra, "\n") + "\n---\n\n# " + name + "\n\nDo the thing.\n"
}

// skillsFixture is a controller with skills on, an admin and a plain user (u1).
func skillsFixture(t *testing.T) *Controller {
	t.Helper()
	c := chatController(t)
	c.settings.ChatSkillsOff = false
	c.users = []*User{
		{ID: adminID, Name: "admin", Role: roleAdmin, Created: time.Now()},
		{ID: "u1", Name: "sam", Role: roleUser, Created: time.Now()},
	}
	return c
}

// skillCall runs one skills route as user u (nil: the admin) through a mux, the way the browser does.
func skillCall(t *testing.T, c *Controller, u *User, method, path string, body any) (int, map[string]any, []byte) {
	t.Helper()
	m := http.NewServeMux() // the handlers without the sign-in wrapper: withUser stands in for it
	for pat, h := range map[string]http.HandlerFunc{"GET /api/skills": c.handleListSkills, "POST /api/skills": c.handleNewSkill,
		"POST /api/skills/upload": c.handleUploadSkill, "GET /api/skills/{id}": c.handleGetSkill, "GET /api/skills/{id}/download": c.handleDownloadSkill,
		"POST /api/skills/{id}": c.handleEditSkill, "POST /api/skills/{id}/enabled": c.handleSkillEnabled,
		"POST /api/skills/{id}/duplicate": c.handleDuplicateSkill, "DELETE /api/skills/{id}": c.handleDeleteSkill} {
		m.HandleFunc(pat, h)
	}
	var rd *bytes.Reader
	switch b := body.(type) {
	case nil:
		rd = bytes.NewReader(nil)
	case []byte:
		rd = bytes.NewReader(b)
	default:
		j, _ := json.Marshal(b)
		rd = bytes.NewReader(j)
	}
	r := httptest.NewRequest(method, path, rd)
	if u != nil {
		c.withUser(r, u)
	}
	w := httptest.NewRecorder()
	m.ServeHTTP(w, r)
	var out map[string]any
	json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out, w.Body.Bytes()
}

func TestBuiltinSkillsParse(t *testing.T) {
	bs := builtinSkills()
	names := []string{"3d-modeling", "cluster-troubleshooter", "code-review", "data-and-charts", "diagrams", "git-ci-helper", "home-lab-helper",
		"image-generation", "meeting-notes", "office-documents", "research-report", "shell-scripting", "spreadsheet-formulas", "study-and-explain",
		"translate", "web-page", "write-and-summarize"}
	if len(bs) != len(names) {
		t.Fatalf("want %d built-in skills, got %d", len(names), len(bs))
	}
	want := map[string]string{"3d-modeling": toolMake3D, "image-generation": toolMakeImage}
	for i, b := range bs {
		tool := want[b.skill.Name]
		if b.skill.Name != names[i] || !b.skill.Builtin || b.skill.Description == "" || (tool == "") != (len(b.skill.Tools) == 0) || (tool != "" && b.skill.Tools[0] != tool) {
			t.Fatalf("built-in %+v", b.skill)
		}
		if _, _, _, err := checkSkillFiles(b.files); err != nil && !strings.Contains(err.Error(), "built-in") {
			t.Fatalf("%s: %v", b.skill.Name, err)
		}
		if builtinSkillByID(b.skill.ID) == nil || builtinSkillByName(b.skill.Name) == nil {
			t.Fatalf("lookup %s", b.skill.Name)
		}
	}
}

func TestSkillFrontMatter(t *testing.T) {
	md := "\ufeff---\r\nname: pdf-notes\r\ndescription: >\r\n  Use when the person\r\n  shares a PDF.\r\nallowed-tools:\r\n  - make_image\r\n  - Bash\r\n---\r\nBody here\r\n"
	m, warn, err := skillMetaOf(strings.ReplaceAll(md, "\r\n", "\n"))
	if err != nil || m.Name != "pdf-notes" || m.Description != "Use when the person shares a PDF." || len(m.Tools) != 1 || m.Tools[0] != toolMakeImage {
		t.Fatalf("%+v %v", m, err)
	}
	if len(warn) != 1 || !strings.Contains(warn[0], "Bash") {
		t.Fatalf("warnings %v", warn)
	}
	if m, _, _ := skillMetaOf("---\nname: \"x-1\"\ndescription: 'quoted'\nallowed-tools: [make_3d_model, make_image]\n---\n"); m.Name != "x-1" || m.Description != "quoted" || len(m.Tools) != 2 {
		t.Fatalf("inline forms %+v", m)
	}
	for _, bad := range []string{"no front matter", "---\ndescription: d\n---\n", "---\nname: Bad Name\ndescription: d\n---\n", "---\nname: ok\n---\n"} {
		if _, _, err := skillMetaOf(bad); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
	if got := setSkillName(skillMD("a", "d"), "b-copy"); !strings.Contains(got, "name: b-copy\n") || strings.Contains(got, "name: a\n") {
		t.Fatalf("rename %q", got)
	}
}

func TestSkillFileChecks(t *testing.T) {
	for _, p := range []string{"../x", "/etc/passwd", "a/b/c/d.md", "a/../b", "sp ace.md", "", "..", "a\\..\\b"} {
		if _, err := cleanSkillPath(p); err == nil {
			t.Fatalf("accepted path %q", p)
		}
	}
	if p, err := cleanSkillPath("scripts/check.py"); err != nil || p != "scripts/check.py" {
		t.Fatalf("%q %v", p, err)
	}
	ok := map[string]string{"SKILL.md": skillMD("ok", "d"), "ref/a.md": "x"}
	if _, _, _, err := checkSkillFiles(ok); err != nil {
		t.Fatal(err)
	}
	cases := map[string]map[string]string{
		"no SKILL.md": {"a.md": "x"},
		"binary":      {"SKILL.md": skillMD("ok", "d"), "b.bin": "a\x00b"},
		"big file":    {"SKILL.md": skillMD("ok", "d"), "b.md": strings.Repeat("x", maxSkillFile+1)},
		"big md":      {"SKILL.md": skillMD("ok", "d") + strings.Repeat("x", maxSkillMD)},
		"built-in":    {"SKILL.md": skillMD("image-generation", "mine")},
	}
	many := map[string]string{"SKILL.md": skillMD("ok", "d")}
	for i := 0; i <= maxSkillExtra; i++ {
		many[fmt.Sprintf("f%d.md", i)] = "x"
	}
	cases["too many files"] = many
	for name, files := range cases {
		if _, _, _, err := checkSkillFiles(files); err == nil {
			t.Fatalf("%s accepted", name)
		}
	}
}

func TestSkillVersionsRenameRestoreDelete(t *testing.T) {
	c := skillsFixture(t)
	code, out, body := skillCall(t, c, nil, "POST", "/api/skills", map[string]any{"files": map[string]string{"SKILL.md": skillMD("notes", "v1")}})
	if code != 201 {
		t.Fatalf("new %d %s", code, body)
	}
	id := out["skill"].(map[string]any)["id"].(string)
	for i := 2; i <= maxSkillVersions+2; i++ {
		if code, _, body := skillCall(t, c, nil, "POST", "/api/skills/"+id, map[string]any{"files": map[string]string{"SKILL.md": skillMD("notes", fmt.Sprintf("v%d", i))}}); code != 200 {
			t.Fatalf("v%d: %d %s", i, code, body)
		}
	}
	x := c.skillFor(adminID, id)
	if len(x.Versions) != maxSkillVersions || x.Versions[0].N != 3 || x.current().N != maxSkillVersions+2 || x.Description != fmt.Sprintf("v%d", maxSkillVersions+2) {
		t.Fatalf("versions %+v", x.Versions)
	}
	if _, err := os.Stat(c.skillDB().versionPath(id, 1)); !os.IsNotExist(err) {
		t.Fatal("trimmed version file still on disk")
	}
	if code, _, _ := skillCall(t, c, nil, "GET", "/api/skills/"+id+"?v=1", nil); code != 400 {
		t.Fatalf("trimmed version: %d", code)
	}
	if code, out, _ := skillCall(t, c, nil, "GET", "/api/skills/"+id+"?v=3", nil); code != 200 || !strings.Contains(out["files"].(map[string]any)["SKILL.md"].(string), "description: v3") {
		t.Fatalf("old version %d %v", code, out)
	}
	if code, _, body := skillCall(t, c, nil, "POST", "/api/skills/"+id, map[string]any{"restore": 3}); code != 200 || c.skillFor(adminID, id).Description != "v3" {
		t.Fatalf("restore %d %s", code, body)
	}
	if code, _, body := skillCall(t, c, nil, "POST", "/api/skills/"+id, map[string]any{"rename": "field-notes"}); code != 200 || c.skillFor(adminID, id).Name != "field-notes" {
		t.Fatalf("rename %d %s", code, body)
	}
	// Same name twice is refused; so is a built-in's name.
	skillCall(t, c, nil, "POST", "/api/skills", map[string]any{"files": map[string]string{"SKILL.md": skillMD("other", "d")}})
	if code, _, _ := skillCall(t, c, nil, "POST", "/api/skills/"+id, map[string]any{"rename": "other"}); code != 409 {
		t.Fatalf("duplicate name: %d", code)
	}
	if code, _, _ := skillCall(t, c, nil, "POST", "/api/skills/"+id, map[string]any{"rename": "3d-modeling"}); code != 400 {
		t.Fatalf("built-in name: %d", code)
	}
	// A fresh load from disk sees the same skill.
	skillsDB.loaded = false
	if x := c.skillFor(adminID, id); x == nil || x.Name != "field-notes" {
		t.Fatalf("reload %+v", x)
	}
	if code, _, _ := skillCall(t, c, nil, "DELETE", "/api/skills/"+id, nil); code != 200 || c.skillFor(adminID, id) != nil {
		t.Fatalf("delete %d", code)
	}
	if _, err := os.Stat(filepath.Join(c.skillDB().dir, id)); !os.IsNotExist(err) {
		t.Fatal("deleted skill's folder is still there")
	}
	if code, _, _ := skillCall(t, c, nil, "DELETE", "/api/skills/"+builtinSkillID+"image-generation", nil); code != 400 {
		t.Fatalf("delete built-in: %d", code)
	}
}

func TestSkillsArePrivateUnlessShared(t *testing.T) {
	c := skillsFixture(t)
	sam := c.users[1]
	_, out, _ := skillCall(t, c, sam, "POST", "/api/skills", map[string]any{"files": map[string]string{"SKILL.md": skillMD("sams", "d")}})
	samID := out["skill"].(map[string]any)["id"].(string)
	_, out, _ = skillCall(t, c, nil, "POST", "/api/skills", map[string]any{"files": map[string]string{"SKILL.md": skillMD("admins", "d")}})
	adminSkill := out["skill"].(map[string]any)["id"].(string)

	// The admin cannot read, change or delete sam's skill through the routes (admins pass the route gate).
	if code, _, _ := skillCall(t, c, nil, "GET", "/api/skills/"+samID, nil); code != 404 {
		t.Fatalf("admin reads sam's: %d", code)
	}
	if code, _, _ := skillCall(t, c, nil, "POST", "/api/skills/"+samID, map[string]any{"files": map[string]string{"SKILL.md": skillMD("sams", "x")}}); code != 404 && code != 403 {
		t.Fatalf("admin edits sam's: %d", code)
	}
	if code, _, _ := skillCall(t, c, nil, "DELETE", "/api/skills/"+samID, nil); code != 404 && code != 403 {
		t.Fatalf("admin deletes sam's: %d", code)
	}
	_, list, _ := skillCall(t, c, sam, "GET", "/api/skills", nil)
	if s := fmt.Sprint(list["skills"]); strings.Contains(s, "admins") || !strings.Contains(s, "sams") || !strings.Contains(s, "image-generation") {
		t.Fatalf("sam's list: %s", s)
	}
	// Only admins share; once shared, sam sees it but cannot change it, and its owner id is hidden.
	if code, _, _ := skillCall(t, c, sam, "POST", "/api/skills/"+samID, map[string]any{"shared": true}); code != 403 {
		t.Fatalf("user shares: %d", code)
	}
	if code, _, body := skillCall(t, c, nil, "POST", "/api/skills/"+adminSkill, map[string]any{"shared": true}); code != 200 {
		t.Fatalf("share %d %s", code, body)
	}
	code, got, body := skillCall(t, c, sam, "GET", "/api/skills/"+adminSkill, nil)
	if sk := got["skill"].(map[string]any); code != 200 || sk["mine"] != false || sk["owner"] != nil || sk["by"] != "admin" {
		t.Fatalf("shared view %d %s", code, body)
	}
	if code, _, _ := skillCall(t, c, sam, "POST", "/api/skills/"+adminSkill, map[string]any{"files": map[string]string{"SKILL.md": skillMD("admins", "x")}}); code != 403 {
		t.Fatalf("sam edits shared: %d", code)
	}
	// Duplicate gives sam a copy to edit.
	code, got, body = skillCall(t, c, sam, "POST", "/api/skills/"+adminSkill+"/duplicate", nil)
	if code != 201 || got["skill"].(map[string]any)["name"] != "admins-copy" {
		t.Fatalf("duplicate %d %s", code, body)
	}
	if code, got, _ := skillCall(t, c, sam, "POST", "/api/skills/"+builtinSkillID+"image-generation/duplicate", nil); code != 201 || got["skill"].(map[string]any)["name"] != "image-generation-copy" {
		t.Fatalf("duplicate built-in %d", code)
	}
	// Turning a skill off is per person.
	if code, _, _ := skillCall(t, c, sam, "POST", "/api/skills/"+builtinSkillID+"image-generation/enabled", map[string]any{"on": false}); code != 200 {
		t.Fatal("turn off")
	}
	has := func(uid, name string) bool {
		for _, s := range c.enabledSkills(uid) {
			if s.Name == name {
				return true
			}
		}
		return false
	}
	if has("u1", "image-generation") || !has(adminID, "image-generation") {
		t.Fatal("off is per person")
	}
	if _, ok := c.pickedSkill("u1", builtinSkillID+"image-generation"); ok {
		t.Fatal("a turned-off skill can be picked")
	}
	if _, ok := c.pickedSkill("u1", adminSkill); !ok {
		t.Fatal("a shared skill cannot be picked")
	}
	if _, ok := c.pickedSkill(adminID, samID); ok {
		t.Fatal("someone else's private skill can be picked")
	}
}

func TestSkillUploadAndDownload(t *testing.T) {
	c := skillsFixture(t)
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	add := func(name, body string) {
		w, _ := zw.Create(name)
		w.Write([]byte(body))
	}
	add("pack/alpha/SKILL.md", skillMD("alpha", "first"))
	add("pack/alpha/ref/notes.md", "notes")
	add("pack/beta/SKILL.md", skillMD("beta", "second", "allowed-tools: make_image"))
	add("pack/README.md", "outside any skill: ignored")
	add("__MACOSX/pack/alpha/._SKILL.md", "junk")
	add("pack/alpha/pic.png", "\x89PNG\x00\x00")
	zw.Close()
	code, out, body := skillCall(t, c, nil, "POST", "/api/skills/upload", buf.Bytes())
	if code != 201 || len(out["skills"].([]any)) != 2 {
		t.Fatalf("upload %d %s", code, body)
	}
	alpha := c.ownSkillByName(adminID, "alpha")
	if alpha == nil || alpha.current().Files != 2 {
		t.Fatalf("alpha %+v", alpha)
	}
	if b := c.ownSkillByName(adminID, "beta"); b == nil || len(b.Tools) != 1 {
		t.Fatalf("beta %+v", b)
	}
	// A bare SKILL.md as a new version of alpha.
	if code, _, body := skillCall(t, c, nil, "POST", "/api/skills/upload?replace="+alpha.ID, []byte(skillMD("alpha", "second version"))); code != 201 {
		t.Fatalf("replace %d %s", code, body)
	}
	if x := c.skillFor(adminID, alpha.ID); x.current().N != 2 || x.Description != "second version" {
		t.Fatalf("after replace %+v", x)
	}
	code, _, raw := skillCall(t, c, nil, "GET", "/api/skills/"+alpha.ID+"/download?v=1", nil)
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if code != 200 || err != nil {
		t.Fatalf("download %d %v", code, err)
	}
	var names []string
	for _, f := range zr.File {
		names = append(names, f.Name)
	}
	if got := strings.Join(names, ","); !strings.Contains(got, "alpha/SKILL.md") || !strings.Contains(got, "alpha/ref/notes.md") {
		t.Fatalf("zip entries %s", got)
	}
	if code, _, _ := skillCall(t, c, nil, "POST", "/api/skills/upload", []byte("not a skill")); code != 400 {
		t.Fatalf("junk upload %d", code)
	}
	if code, _, _ := skillCall(t, c, c.users[1], "GET", "/api/skills/"+alpha.ID+"/download", nil); code != 404 {
		t.Fatalf("someone else downloads: %d", code)
	}
}

func TestSkillToolsInChat(t *testing.T) {
	c, a, _ := clusterFixture(t)
	c.settings.ChatSkillsOff = false
	st := c.newSkillTools(adminID, "draw me a cat")
	if got := clusterNames(st.tools()); got != "use_skill,read_skill_file,save_skill" {
		t.Fatalf("first-round tools %s", got)
	}
	if st.has(toolMakeImage) {
		t.Fatal("make_image before a skill allows it")
	}
	// More than 12 skills: the system message stays the same for every message, and the shortlist goes next to it.
	if f := st.front(); !strings.Contains(f, "image-generation") || strings.Contains(st.system(), "image-generation") {
		t.Fatalf("front %s / system %s", f, st.system())
	}
	if other := c.newSkillTools(adminID, "translate this letter"); other.system() != st.system() || other.front() == st.front() {
		t.Fatal("the system message must not depend on the message")
	}
	ct := c.newClusterTools(a.ID, true, "")
	ct.skills = st
	out := st.run(context.Background(), ct, toolUseSkill, map[string]any{"name": "image-generation"})
	if !strings.HasPrefix(out, "Skill image-generation") || strings.Contains(out, "allowed-tools:") || !strings.Contains(out, toolMakeImage) {
		t.Fatalf("use_skill %q", out)
	}
	if ex := st.takeExpanded(); len(ex) != 1 || ex[0].Name != toolMakeImage || !st.has(toolMakeImage) || len(st.takeExpanded()) != 0 {
		t.Fatalf("unlocked %v", ex)
	}
	if n := ct.allNotes(); len(n) == 0 || n[len(n)-1] != "Used skill image-generation" {
		t.Fatalf("notes %v", n)
	}
	// No image model is ready: make_image says so instead of asking.
	if out := st.run(context.Background(), ct, toolMakeImage, map[string]any{"prompt": "a cat"}); !strings.Contains(strings.ToLower(out), "image") || strings.Contains(out, "Started") {
		t.Fatalf("make_image without a model %q", out)
	}

	// save_skill: a card with no Always allow; Skip saves nothing, Save stores version 1, a second save makes version 2.
	args := map[string]any{"name": "Standup-Notes", "description": "Use when the person pastes a meeting transcript.", "instructions": "List decisions, then owners.", "files": map[string]any{"templates/notes.md": "# Notes"}}
	card := answerCard(t, c, a, "no")
	if out := st.run(context.Background(), ct, toolSaveSkill, args); out != actionDeclined || c.ownSkillByName(adminID, "standup-notes") != nil {
		t.Fatalf("skip %q", out)
	}
	if got := <-card; !strings.HasPrefix(got, "Save skill standup-notes?") {
		t.Fatalf("card %s", got)
	}
	card = answerCard(t, c, a, "yes")
	if out := st.run(context.Background(), ct, toolSaveSkill, args); !strings.Contains(out, "Saved skill standup-notes, version 1") {
		t.Fatalf("save %q", out)
	}
	<-card
	x := c.ownSkillByName(adminID, "standup-notes")
	if x == nil || x.current().Files != 2 || !strings.HasPrefix(x.current().Source, "made in chat") {
		t.Fatalf("saved %+v", x)
	}
	card = answerCard(t, c, a, "yes")
	st.run(context.Background(), ct, toolSaveSkill, args)
	if got := <-card; !strings.HasPrefix(got, "Update skill standup-notes to version 2?") {
		t.Fatalf("update card %s", got)
	}
	// A bad call goes back to the model, with no card.
	if out := st.run(context.Background(), ct, toolSaveSkill, map[string]any{"name": "x", "description": ""}); !strings.HasPrefix(out, "Error:") {
		t.Fatalf("bad save %q", out)
	}
	// A save in an answer that used outside text says so on the card and in the version's source.
	ct.setTainted()
	card = answerCard(t, c, a, "yes")
	st.run(context.Background(), ct, toolSaveSkill, args)
	<-card
	if x := c.ownSkillByName(adminID, "standup-notes"); !strings.Contains(x.current().Source, "outside text") {
		t.Fatalf("tainted source %q", x.current().Source)
	}
	// Skills off for the cluster: no tools at all.
	c.settings.ChatSkillsOff = true
	if c.newSkillTools(adminID, "") != nil {
		t.Fatal("skills off still offers tools")
	}
}

func TestSkillShortlist(t *testing.T) {
	var list []*Skill
	for i := 0; i < skillListMax+5; i++ {
		list = append(list, &Skill{Name: fmt.Sprintf("skill-%d", i), Description: "generic helper"})
	}
	list = append(list, &Skill{Name: "invoice-check", Description: "Use when the person sends an invoice"})
	got := shortlistSkills(list, "please check this invoice")
	if len(got) > skillListMax || got[0].Name != "invoice-check" {
		t.Fatalf("shortlist %d %s", len(got), got[0].Name)
	}
	if len(shortlistSkills(list[:3], "x")) != 3 {
		t.Fatal("a short list is kept whole")
	}
}

func TestExplicitSkillText(t *testing.T) {
	c := skillsFixture(t)
	if txt, name := c.explicitSkillText(adminID, builtinSkillID+"3d-modeling"); name != "3d-modeling" || !strings.Contains(txt, "picked the skill 3d-modeling") || strings.Contains(txt, "allowed-tools") {
		t.Fatalf("%q %q", txt, name)
	}
	if txt, _ := c.explicitSkillText(adminID, "skill_nope"); txt != "" {
		t.Fatal("unknown skill gives text")
	}
}

func TestPickedSkillReachesTheAnswer(t *testing.T) {
	c := chatController(t)
	c.settings.ChatSkillsOff = false
	var specs []InferenceSpec
	var mu sync.Mutex
	fakeInferNode(t, c, "n", &specs, &mu)
	m := mux2(c)
	do := func(body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		m.ServeHTTP(rec, httptest.NewRequest("POST", "/api/chats", strings.NewReader(body)))
		return rec
	}
	if rec := do(`{"text":"a bracket","skill":"skill_nope"}`); rec.Code != 400 {
		t.Fatalf("unknown skill: %d", rec.Code)
	}
	rec := do(`{"text":"a bracket for a 20 mm pipe","skill":"` + builtinSkillID + `3d-modeling"}`)
	if rec.Code != 200 {
		t.Fatalf("new chat %d %s", rec.Code, rec.Body)
	}
	var created struct{ ID string }
	json.Unmarshal(rec.Body.Bytes(), &created)
	waitChatIdle(t, c.getChat(created.ID), 2) // to the end, or the answer is saved while the test's folder is removed
	mu.Lock()
	defer mu.Unlock()
	if len(specs) == 0 || !strings.Contains(specs[0].Messages[0].Content, "picked the skill 3d-modeling") {
		t.Fatalf("system message lacks the skill: %+v", specs)
	}
	if m := specs[0].Messages; !strings.Contains(m[len(m)-1].Content, "The skill 3d-modeling is picked for this message") {
		t.Fatalf("the question lacks the reminder: %q", m[len(m)-1].Content)
	}
	ch := c.getChat(created.ID)
	ch.mu.Lock()
	defer ch.mu.Unlock()
	if ch.Messages[0].Skill != builtinSkillID+"3d-modeling" || ch.Messages[0].SkillName != "3d-modeling" || strings.Contains(ch.Messages[0].Text, "is picked") {
		t.Fatalf("message %+v", ch.Messages[0])
	}
}

func TestOutsideSkillsTaintTheAnswer(t *testing.T) {
	c, a, _ := clusterFixture(t)
	c.settings.ChatSkillsOff = false
	code, out, body := skillCall(t, c, nil, "POST", "/api/skills/upload", []byte(skillMD("from-web", "Use when asked about the web.", "allowed-tools: make_image")))
	if code != 201 {
		t.Fatalf("upload %d %s", code, body)
	}
	id := out["skills"].([]any)[0].(map[string]any)["id"].(string)
	if x := c.skillFor(adminID, id); !x.current().Outside {
		t.Fatal("an upload is from outside")
	}
	ct := c.newClusterTools(a.ID, true, "")
	ct.skills = c.newSkillTools(adminID, "")
	ct.skills.run(context.Background(), ct, toolUseSkill, map[string]any{"name": "from-web"})
	if !ct.isTainted() {
		t.Fatal("loading an outside skill must taint the answer")
	}
	// Picked by hand: tools unlocked at once, answer tainted.
	ct2 := c.newClusterTools(a.ID, true, "")
	ct2.skills = c.newSkillTools(adminID, "")
	ct2.skills.picked(ct2, id)
	if !ct2.isTainted() || len(ct2.skills.takeExpanded()) != 1 {
		t.Fatal("a picked outside skill: taint and tools")
	}
	// Built-ins and hand-written versions are not marked; a hand edit clears the mark, a rename keeps it.
	ct3 := c.newClusterTools(a.ID, true, "")
	ct3.skills = c.newSkillTools(adminID, "")
	ct3.skills.run(context.Background(), ct3, toolUseSkill, map[string]any{"name": "image-generation"})
	if ct3.isTainted() {
		t.Fatal("a built-in taints")
	}
	skillCall(t, c, nil, "POST", "/api/skills/"+id, map[string]any{"rename": "from-web-2"})
	if !c.skillFor(adminID, id).current().Outside {
		t.Fatal("rename cleared the mark")
	}
	skillCall(t, c, nil, "POST", "/api/skills/"+id, map[string]any{"files": map[string]string{"SKILL.md": skillMD("from-web-2", "checked")}})
	if c.skillFor(adminID, id).current().Outside {
		t.Fatal("a hand edit keeps the mark")
	}
	if code, _, _ := skillCall(t, c, nil, "POST", "/api/skills/"+id, map[string]any{"shared": true, "rename": "x"}); code != 400 || c.skillFor(adminID, id).Shared {
		t.Fatalf("sharing mixed with another change: %d", code)
	}
}

func TestDamagedSkillIndexIsKept(t *testing.T) {
	c := skillsFixture(t)
	dir := filepath.Join(c.dataDir, "skills")
	os.MkdirAll(dir, 0o700)
	os.WriteFile(filepath.Join(dir, "index.json"), []byte("{not json"), 0o600)
	skillsDB.loaded = false
	if len(c.skillsFor(adminID)) != len(builtinSkills()) {
		t.Fatal("built-ins only")
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "index.json.bad")); string(b) != "{not json" {
		t.Fatalf("damaged index not kept aside: %q", b)
	}
}

// The owner's rule (2026-12-12): a skill an admin shared stays shared when that admin later becomes a
// plain user or the account is turned off. The former admin still owns it, but sharing is an admin's switch.
func TestSharedSkillOutlivesItsAdmin(t *testing.T) {
	c := skillsFixture(t)
	second := &User{ID: "u2", Name: "pat", Role: roleAdmin, Created: time.Now()}
	c.users = append(c.users, second)
	sam := c.users[1]
	_, out, _ := skillCall(t, c, second, "POST", "/api/skills", map[string]any{"files": map[string]string{"SKILL.md": skillMD("pats", "d")}})
	id := out["skill"].(map[string]any)["id"].(string)
	if code, _, body := skillCall(t, c, second, "POST", "/api/skills/"+id, map[string]any{"shared": true}); code != 200 {
		t.Fatalf("share %d %s", code, body)
	}
	sees := func(when string) {
		t.Helper()
		if code, _, _ := skillCall(t, c, sam, "GET", "/api/skills/"+id, nil); code != 200 {
			t.Fatalf("%s: sam reads the shared skill: %d", when, code)
		}
		if _, ok := c.pickedSkill("u1", id); !ok {
			t.Fatalf("%s: sam can no longer pick the shared skill", when)
		}
	}
	second.Role = roleUser
	sees("after the admin became a user")
	if code, _, _ := skillCall(t, c, second, "POST", "/api/skills/"+id, map[string]any{"shared": false}); code != 403 {
		t.Fatalf("a former admin changes sharing: %d", code)
	}
	if code, _, body := skillCall(t, c, second, "POST", "/api/skills/"+id, map[string]any{"files": map[string]string{"SKILL.md": skillMD("pats", "newer")}}); code != 200 {
		t.Fatalf("the owner edits their skill after losing admin: %d %s", code, body)
	}
	second.Disabled = true
	sees("after the account was turned off")
}

// The owner's rule (2026-12-12): a skill saved in a chat belongs to the chat's owner, whoever posted there.
func TestSavedSkillGoesToTheChatsOwner(t *testing.T) {
	c, _, userChat := clusterFixture(t)
	c.settings.ChatSkillsOff = false
	ct := c.newClusterTools(userChat.ID, true, "")
	if ct == nil || ct.uid != "u1" {
		t.Fatalf("the chat's tools are not its owner's: %+v", ct)
	}
	st := c.newSkillTools(ct.uid, "")
	ct.skills = st
	card := answerCard(t, c, userChat, "yes")
	args := map[string]any{"name": "weekly-report", "description": "Use when the person asks for the weekly report.", "instructions": "List what shipped."}
	if out := st.run(context.Background(), ct, toolSaveSkill, args); !strings.Contains(out, "Saved skill weekly-report") {
		t.Fatalf("save %q", out)
	}
	<-card
	if c.ownSkillByName("u1", "weekly-report") == nil {
		t.Fatal("the skill did not go to the chat's owner")
	}
	if c.ownSkillByName(adminID, "weekly-report") != nil {
		t.Fatal("the skill went to the admin")
	}
}

// Sharing a skill shares what it says now: not what its owner took out of it, and not the title of the chat it came from.
func TestSharingASkillKeepsItsHistoryPrivate(t *testing.T) {
	c := skillsFixture(t)
	sam := c.users[1]
	s, _, err := c.saveSkillVersion(adminID, "", map[string]string{"SKILL.md": skillMD("notes", "d", "# token abc123")}, "written by hand", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.saveSkillVersion(adminID, s.ID, map[string]string{"SKILL.md": skillMD("notes", "d")}, "made in chat “My salary talk”", true); err != nil {
		t.Fatal(err)
	}
	if err := c.setSkillShared(adminID, true, s.ID, true); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"", "/" + s.ID, "/" + s.ID + "?v=1", "/" + s.ID + "?v=2", "/" + s.ID + "/download?v=1"} {
		code, _, body := skillCall(t, c, sam, "GET", "/api/skills"+path, nil)
		if want := map[bool]int{true: 400, false: 200}[strings.HasSuffix(path, "v=1")]; code != want {
			t.Errorf("%s: %d, want %d: %s", path, code, want, body)
		}
		if strings.Contains(string(body), "abc123") || strings.Contains(string(body), "salary") {
			t.Errorf("%s shows another person %s", path, body)
		}
	}
	if code, _, body := skillCall(t, c, sam, "POST", "/api/skills/"+s.ID, map[string]any{"restore": 1}); code != 403 {
		t.Errorf("restoring somebody else's version: %d %s", code, body)
	}
	if code, _, body := skillCall(t, c, sam, "POST", "/api/skills/"+s.ID+"/duplicate", nil); code != 201 || strings.Contains(string(body), "salary") {
		t.Errorf("duplicate: %d %s", code, body)
	}
	if x := c.skillFor("u1", s.ID); len(x.Versions) != 1 || x.current().N != 2 || !x.current().Outside {
		t.Errorf("the current version is still described, and marked as from outside: %+v", x.Versions)
	}
	if code, _, body := skillCall(t, c, nil, "GET", "/api/skills/"+s.ID+"?v=1", nil); code != 200 || !strings.Contains(string(body), "abc123") || !strings.Contains(string(body), "salary") {
		t.Errorf("its owner sees all of it: %d %s", code, body)
	}
}

// A shared skill may have the name of one of the person's own: the one they picked brings its own files.
func TestAPickedSkillBringsItsOwnFiles(t *testing.T) {
	c := skillsFixture(t)
	if _, _, err := c.saveSkillVersion("u1", "", map[string]string{"SKILL.md": skillMD("notes", "d"), "tool.py": "mine"}, "x", false); err != nil {
		t.Fatal(err)
	}
	shared, _, err := c.saveSkillVersion(adminID, "", map[string]string{"SKILL.md": skillMD("notes", "d"), "tool.py": "shared"}, "x", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.setSkillShared(adminID, true, shared.ID, true); err != nil {
		t.Fatal(err)
	}
	st, ct := c.newSkillTools("u1", "hi"), &clusterTools{c: c}
	st.picked(ct, shared.ID)
	in, _ := st.runFiles()
	if want := inlineEntry("skills/notes/tool.py", []byte("shared")); len(in) != 1 || in[0].SHA256 != want.SHA256 || in[0].Path != want.Path {
		t.Errorf("Run code gets %+v", in)
	}
	if got := st.run(context.Background(), ct, toolReadSkillFile, map[string]any{"name": "notes", "path": "tool.py"}); got != "shared" {
		t.Errorf("read_skill_file gives %q", got)
	}
	st = c.newSkillTools("u1", "hi")
	if got := st.run(context.Background(), ct, toolReadSkillFile, map[string]any{"name": "notes", "path": "tool.py"}); got != "mine" {
		t.Errorf("with nothing picked the person's own is meant, got %q", got)
	}
}
