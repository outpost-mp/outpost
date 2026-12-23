package main

import (
	"archive/zip"
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Tests for skills that mutation testing (testing/mutate) showed were missing: how SKILL.md is read, that a save
// which fails changes nothing, and that one person's limits and names do not touch another's.

func TestSkillFrontMatterForms(t *testing.T) {
	for in, want := range map[string]string{
		`"a \"b\" c"`: `a "b" c`, `"'quoted' \"both\""`: `'quoted' "both"`, `'it''s "fine"'`: `it's "fine"`, `'a \"b'`: `a \"b`, `""`: "", `"`: `"`, `"a'`: `"a'`, `" x "`: "x", `it's`: `it's`,
	} {
		if got := unquoteFM(in); got != want {
			t.Errorf("%s: %q, want %q", in, got, want)
		}
	}
	f, l, body, ok := parseFrontMatter("--- \n# a comment\n\nName: x\nnot a key line\n  belongs to nothing\nempty: |-\n\tone\n  'two'\ntools: [ \"a\", ,'b' ]\nmore:\n  -\n  - c\n---\nbody\n---\nstill body\n")
	if !ok || f["name"] != "x" || f["empty"] != "one two" || body != "body\n---\nstill body\n" || !slices.Equal(l["tools"], []string{"a", "b"}) || !slices.Equal(l["more"], []string{"c"}) {
		t.Errorf("%v %v %q %v", f, l, body, ok)
	}
	for _, in := range []string{"", "text\n---\nname: x\n---\n", "---\nname: x\n"} {
		if _, _, body, ok := parseFrontMatter(in); ok || body != in {
			t.Errorf("%q: %v %q", in, ok, body)
		}
	}
	long := strings.Repeat("é", maxSkillDesc)
	if m, _, err := skillMetaOf("---\nname: a\ndescription: " + long + "\nallowed-tools: make_image, make_image make_3d_model\n---\n"); err != nil || m.Description != long || !slices.Equal(m.Tools, []string{toolMakeImage, toolMake3D}) {
		t.Errorf("the longest description: %v %v", err, m.Tools)
	}
	for in, want := range map[string]string{
		"---\nname: a\ndescription: " + long + "x\n---\n":                 "longer than 1024",
		"---\nname: " + strings.Repeat("a", 65) + "\ndescription: d\n---": "at most 64",
		"---\nname: -a\ndescription: d\n---":                              "starting with",
	} {
		if _, _, err := skillMetaOf(in); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%.40q: %v", in, err)
		}
	}
}

func TestSetSkillNameForms(t *testing.T) {
	for in, want := range map[string]string{
		"---\nname: a\ndescription: d\n---\nname: body\n":             "---\nname: new\ndescription: d\n---\nname: body\n",
		"---\r\nNAME: a\r\n---\r\nx":                                  "---\nname: new\n---\nx",
		"---\ndescription: d\n---\nname: body\n":                      "---\nname: new\ndescription: d\n---\nname: body\n",
		"just text":                                                   "---\nname: new\n---\njust text",
		"\ufeff---\nname: a\ndescription: from Notepad\n---\nhello\n": "---\nname: new\ndescription: from Notepad\n---\nhello\n",
	} {
		if got := setSkillName(in, "new"); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
}

func TestSkillPathsAndLimits(t *testing.T) {
	md := skillMD("ok", "d")
	for _, p := range []string{"a.md", "a/b/c.md", `a\b.md`, "..a/b", strings.Repeat("a", 200)} {
		if got, err := cleanSkillPath(p); err != nil || got != strings.ReplaceAll(p, `\`, "/") {
			t.Errorf("%s: %q %v", p, got, err)
		}
	}
	for _, p := range []string{strings.Repeat("a", 201), "a//b", "a/...", "é.md", "a/"} {
		if got, err := cleanSkillPath(p); err == nil {
			t.Errorf("%s: %q", p, got)
		}
	}
	fits := map[string]string{"skill.md": md + strings.Repeat("x", maxSkillMD-len(md)), "a.md": strings.Repeat("x", maxSkillFile), "b.md": strings.Repeat("x", maxSkillFile), "c.md": strings.Repeat("x", maxSkillTotal-maxSkillMD-2*maxSkillFile)}
	for i := range maxSkillExtra - 3 {
		fits[fmt.Sprintf("e%d.md", i)] = ""
	}
	out, _, _, err := checkSkillFiles(fits)
	if err != nil || out[skillMDName] == "" || len(out) != maxSkillExtra+1 || skillBytes(out) != maxSkillTotal {
		t.Errorf("exactly at every limit: %v, %d files, %d bytes", err, len(out), skillBytes(out))
	}
	fits["c.md"] += "x"
	if _, _, _, err := checkSkillFiles(fits); err == nil || !strings.Contains(err.Error(), "add up to more than 256 KB") {
		t.Errorf("%v", err)
	}
	for want, files := range map[string]map[string]string{
		"listed twice": {"SKILL.md": md, "skill.md": md}, "bad file name": {"SKILL.md": md, "/x": ""}, "text only": {"SKILL.md": md, "x": "\xff"}, "needs a SKILL.md": {},
	} {
		if _, _, _, err := checkSkillFiles(files); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v: %v", files, err)
		}
	}
	if got := skillFileList(map[string]string{"b": "", "SKILL.md": "", "a/z": "", "A": ""}); !slices.Equal(got, []string{"SKILL.md", "A", "a/z", "b"}) {
		t.Errorf("%v", got)
	}
}

func mustSaveSkill(t *testing.T, c *Controller, uid, name, desc string) *Skill {
	t.Helper()
	x, _, err := c.saveSkillVersion(uid, "", map[string]string{"SKILL.md": skillMD(name, desc)}, "test", false)
	if err != nil {
		t.Fatal(err)
	}
	return x
}

// A save that fails is told and leaves the skill as it was, now and after a restart.
func TestSkillSaveFailureChangesNothing(t *testing.T) {
	c := skillsFixture(t)
	x := mustSaveSkill(t, c, adminID, "notes", "first")
	other := mustSaveSkill(t, c, adminID, "other", "o")
	s := c.skillDB()
	index := filepath.Join(s.dir, "index.json")
	saved, err := os.ReadFile(index)
	if err != nil {
		t.Fatal(err)
	}
	os.Remove(index)
	if err := os.MkdirAll(index+"/x", 0o700); err != nil { // a folder in its place: no write can succeed
		t.Fatal(err)
	}
	if _, _, err := c.saveSkillVersion(adminID, x.ID, map[string]string{"SKILL.md": skillMD("renamed", "second")}, "test", true); err == nil {
		t.Error("a new version: no error")
	}
	if _, _, err := c.saveSkillVersion(adminID, "", map[string]string{"SKILL.md": skillMD("third", "d")}, "test", false); err == nil {
		t.Error("a new skill: no error")
	}
	if err := c.deleteSkill(adminID, x.ID); err == nil {
		t.Error("delete: no error")
	}
	if err := c.setSkillShared(adminID, true, x.ID, true); err == nil {
		t.Error("share: no error")
	}
	if len(s.list) != 2 || s.list[0].ID != x.ID || s.list[1].ID != other.ID {
		t.Fatalf("the list changed: %+v", s.list)
	}
	if got := s.list[0]; got.Name != "notes" || got.Description != "first" || len(got.Versions) != 1 || got.Shared {
		t.Errorf("%+v", got)
	}
	if _, err := os.Stat(s.versionPath(x.ID, 2)); !os.IsNotExist(err) {
		t.Error("the files of the version that was not saved are still there")
	}
	if f, _, err := c.skillFiles(adminID, x.ID, 0); err != nil || !strings.Contains(f[skillMDName], "first") {
		t.Errorf("%v %v", f, err)
	}
	os.RemoveAll(index)
	os.WriteFile(index, saved, 0o600)
	skillsDB.loaded = false
	if got := c.skillFor(adminID, x.ID); got == nil || got.Name != "notes" {
		t.Errorf("after a restart: %+v", got)
	}
}

func TestSkillVersionLimitDropsTheOldest(t *testing.T) {
	c := skillsFixture(t)
	x := mustSaveSkill(t, c, adminID, "notes", "v1")
	for i := 2; i <= maxSkillVersions; i++ {
		c.saveSkillVersion(adminID, x.ID, map[string]string{"SKILL.md": skillMD("notes", fmt.Sprint("v", i))}, "test", false)
	}
	if f, v, err := c.skillFiles(adminID, x.ID, 1); err != nil || v.N != 1 || !strings.Contains(f[skillMDName], "v1") {
		t.Errorf("version 1 of %d: %v", maxSkillVersions, err)
	}
	c.saveSkillVersion(adminID, x.ID, map[string]string{"SKILL.md": skillMD("notes", "last")}, "test", false)
	if _, _, err := c.skillFiles(adminID, x.ID, 1); err == nil {
		t.Error("version 1 is still there")
	}
	if _, _, err := c.skillFiles(adminID, x.ID, 2); err != nil {
		t.Errorf("version 2: %v", err)
	}
	if err := os.WriteFile(c.skillDB().versionPath(x.ID, 2), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.skillFiles(adminID, x.ID, 2); err == nil || !strings.Contains(err.Error(), "damaged") {
		t.Errorf("a damaged version: %v", err)
	}
	b := builtinSkills()[0].skill.ID
	if _, _, err := c.skillFiles("u1", b, 1); err != nil {
		t.Errorf("built in: %v", err)
	}
	if _, _, err := c.skillFiles("u1", b, 2); err == nil {
		t.Error("a second version of a built-in skill")
	}
}

// Names and the limit are each person's own.
func TestSkillsPerPerson(t *testing.T) {
	c := skillsFixture(t)
	mine := mustSaveSkill(t, c, adminID, "notes", "admin's")
	mustSaveSkill(t, c, "u1", "notes", "sam's")
	if _, _, err := c.saveSkillVersion(adminID, "", map[string]string{"SKILL.md": skillMD("notes", "again")}, "", false); skillCode(err) != 409 {
		t.Errorf("the same name twice: %v", err)
	}
	if _, _, err := c.saveSkillVersion("u1", mine.ID, map[string]string{"SKILL.md": skillMD("notes2", "x")}, "", false); !errors.Is(err, errSkillNotYours) {
		t.Errorf("%v", err)
	}
	if _, _, err := c.saveSkillVersion("u1", "nope", map[string]string{"SKILL.md": skillMD("notes2", "x")}, "", false); !errors.Is(err, errSkillNotFound) {
		t.Errorf("%v", err)
	}
	if err := c.deleteSkill("u1", mine.ID); !errors.Is(err, errSkillNotYours) {
		t.Errorf("%v", err)
	}
	if err := c.deleteSkill("u1", "nope"); !errors.Is(err, errSkillNotFound) {
		t.Errorf("%v", err)
	}
	if err := c.setSkillShared("u1", true, mine.ID, true); !errors.Is(err, errSkillNotYours) {
		t.Errorf("%v", err)
	}
	if err := c.setSkillShared(adminID, true, "nope", true); !errors.Is(err, errSkillNotFound) {
		t.Errorf("%v", err)
	}
	if got := c.freeSkillName(adminID, "notes"); got != "notes-2" {
		t.Errorf("%s", got)
	}
	if got := c.freeSkillName(adminID, "image-generation"); got != "image-generation-2" {
		t.Errorf("%s", got)
	}
	if got := c.freeSkillName(adminID, strings.Repeat("a", 57)+"-b"); got != strings.Repeat("a", 57) {
		t.Errorf("%s", got)
	}
	s := c.skillDB()
	for i := 1; i < maxSkillsPerOwner-1; i++ {
		s.list = append(s.list, &Skill{ID: fmt.Sprint("x", i), Owner: adminID, Name: fmt.Sprint("x", i)})
	}
	mustSaveSkill(t, c, adminID, "last", "d")
	if _, _, err := c.saveSkillVersion(adminID, "", map[string]string{"SKILL.md": skillMD("more", "d")}, "", false); err == nil || !strings.Contains(err.Error(), "delete some") {
		t.Errorf("one too many: %v", err)
	}
	if _, _, err := c.saveSkillVersion(adminID, mine.ID, map[string]string{"SKILL.md": skillMD("notes", "still editable")}, "", false); err != nil {
		t.Errorf("a new version at the limit: %v", err)
	}
	mustSaveSkill(t, c, "u1", "another", "d")
}

func TestSkillOrderAndOffSwitch(t *testing.T) {
	c := skillsFixture(t)
	for _, n := range []string{"zeta", "alpha"} {
		c.setSkillShared(adminID, true, mustSaveSkill(t, c, adminID, n, "d").ID, true)
		mustSaveSkill(t, c, "u1", "my-"+n, "d")
	}
	var names []string
	for _, x := range c.skillsFor("u1")[len(builtinSkills()):] {
		names = append(names, x.Name)
	}
	if !slices.Equal(names, []string{"my-alpha", "my-zeta", "alpha", "zeta"}) {
		t.Errorf("%v", names)
	}
	id := c.ownSkillByName("u1", "my-alpha").ID
	c.setSkillOff("u1", id, true)
	c.setSkillOff("u1", id, true)
	if got := c.skillsOff("u1"); !slices.Equal(got, []string{id}) {
		t.Errorf("%v", got)
	}
	c.setSkillOff("u1", id, false)
	if got := c.skillsOff("u1"); len(got) != 0 {
		t.Errorf("%v", got)
	}
	// The list of what is off does not grow with skills that are gone.
	for i := range 2 * maxSkillsPerOwner {
		c.users[1].Prefs.SkillsOff = append(c.users[1].Prefs.SkillsOff, fmt.Sprint("gone", i))
	}
	c.setSkillOff("u1", id, true)
	if got := c.skillsOff("u1"); !slices.Equal(got, []string{id}) {
		t.Errorf("%d kept", len(got))
	}
	// With no accounts it is kept in the settings.
	c.users = nil
	c.setSkillOff(adminID, "a", true)
	if got := c.skillsOff(adminID); !slices.Equal(got, []string{"a"}) || !slices.Equal(c.settings.SkillsOff, got) {
		t.Errorf("%v", got)
	}
}

// A skill written in Notepad starts with a byte order mark; it can be renamed and duplicated like any other.
func TestSkillWithByteOrderMark(t *testing.T) {
	c := skillsFixture(t)
	code, out, body := skillCall(t, c, nil, "POST", "/api/skills/upload", []byte("\ufeff"+strings.ReplaceAll(skillMD("notepad", "Say \"hi\""), "\n", "\r\n")))
	if code != 201 {
		t.Fatalf("%d %s", code, body)
	}
	id := out["skills"].([]any)[0].(map[string]any)["id"].(string)
	if code, _, body := skillCall(t, c, nil, "POST", "/api/skills/"+id, map[string]any{"rename": " Notes "}); code != 200 || c.skillFor(adminID, id).Name != "notes" {
		t.Errorf("rename: %d %s", code, body)
	}
	if code, _, body := skillCall(t, c, nil, "POST", "/api/skills/"+id+"/duplicate", nil); code != 201 || c.ownSkillByName(adminID, "notes-copy") == nil {
		t.Errorf("duplicate: %d %s", code, body)
	}
}

func TestSkillRouteRefusals(t *testing.T) {
	c := skillsFixture(t)
	id := mustSaveSkill(t, c, adminID, "notes", "d").ID
	builtin := builtinSkills()[0].skill.ID
	for _, tc := range []struct {
		method, path string
		body         any
		code         int
	}{
		{"POST", "/api/skills", []byte("{"), 400}, {"POST", "/api/skills", map[string]any{}, 400},
		{"POST", "/api/skills/" + id, []byte("{"), 400}, {"POST", "/api/skills/" + id, map[string]any{}, 400}, {"POST", "/api/skills/nope", map[string]any{}, 404},
		{"POST", "/api/skills/" + builtin, map[string]any{"rename": "x"}, 403}, {"POST", "/api/skills/" + id, map[string]any{"rename": "Not Good"}, 400},
		{"POST", "/api/skills/" + id, map[string]any{"restore": 7}, 400}, {"POST", "/api/skills/" + id, map[string]any{"shared": true, "restore": 1}, 400},
		{"POST", "/api/skills/" + id + "/enabled", []byte("{"), 400}, {"POST", "/api/skills/nope/enabled", map[string]any{"on": true}, 404},
		{"POST", "/api/skills/nope/duplicate", nil, 404}, {"DELETE", "/api/skills/nope", nil, 404}, {"GET", "/api/skills/nope", nil, 404},
		{"GET", "/api/skills/nope/download", nil, 404}, {"GET", "/api/skills/" + id + "/download?v=9", nil, 400},
		{"POST", "/api/skills/upload?replace=nope", []byte(skillMD("x", "d")), 404}, {"POST", "/api/skills/upload?replace=" + builtin, []byte(skillMD("x", "d")), 404},
		{"POST", "/api/skills/upload", bytes.Repeat([]byte("x"), maxSkillUpload+1), 400}, {"POST", "/api/skills/upload", []byte("PK\x03\x04broken"), 400},
	} {
		if code, out, body := skillCall(t, c, nil, tc.method, tc.path, tc.body); code != tc.code || out["error"] == nil {
			t.Errorf("%s %s: %d %.200s", tc.method, tc.path, code, body)
		}
	}
	if x := c.skillFor(adminID, id); len(x.Versions) != 1 || x.Shared || x.Name != "notes" {
		t.Errorf("%+v", x)
	}
	c.users = c.users[1:] // the owner's account is gone: the skill has no name to show
	c.skillDB().list[0].Owner, c.skillDB().list[0].Shared = "gone", true
	if _, out, _ := skillCall(t, c, c.users[0], "GET", "/api/skills/"+id, nil); out["skill"].(map[string]any)["by"] != "someone else" {
		t.Errorf("%v", out["skill"])
	}
}

func skillZip(t *testing.T, files ...string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for i := 0; i < len(files); i += 2 {
		w, err := zw.Create(files[i])
		if err != nil {
			t.Fatal(err)
		}
		w.Write([]byte(files[i+1]))
	}
	zw.Close()
	return buf.Bytes()
}

func TestSkillZipForms(t *testing.T) {
	md := skillMD("x", "d")
	// Files at the top, as when the folder's contents were zipped; one skill inside another keeps its own files.
	sets, skipped, err := readSkillUpload(skillZip(t, "SKILL.md", md, "a.md", "top", "inner/SKILL.md", skillMD("y", "d"), "inner/b.md", "in", "inner/.DS_Store", "x", "dir/", "", "bad name.md", "x", "big.md", strings.Repeat("x", maxSkillFile+1), "full.md", strings.Repeat("y", maxSkillFile)))
	if err != nil || len(sets) != 2 || len(sets[0]) != 3 || sets[0]["a.md"] != "top" || len(sets[0]["full.md"]) != maxSkillFile || len(sets[1]) != 2 || sets[1]["b.md"] != "in" {
		t.Errorf("%v: %d sets, left out %v", err, len(sets), skipped)
	}
	if len(skipped) != 2 || !strings.Contains(skipped[0], "bad name.md (bad name)") || !strings.Contains(skipped[1], "big.md (too large)") {
		t.Errorf("%v", skipped)
	}
	// Older Windows tools write folders with backslashes.
	sets, _, err = readSkillUpload(skillZip(t, `pack\SKILL.md`, md, `pack\ref\a.md`, "a"))
	if err != nil || len(sets) != 1 || sets[0]["ref/a.md"] != "a" || sets[0][skillMDName] != md {
		t.Errorf("backslashes: %v %v", err, sets)
	}
	var many, entries []string
	for i := range maxSkillsPerUpload {
		many = append(many, fmt.Sprintf("s%d/SKILL.md", i), skillMD(fmt.Sprint("s", i), "d"))
	}
	if sets, _, err := readSkillUpload(skillZip(t, many...)); err != nil || len(sets) != maxSkillsPerUpload {
		t.Errorf("%d skills: %v", len(sets), err)
	}
	if _, _, err := readSkillUpload(skillZip(t, append(many, "more/SKILL.md", md)...)); err == nil || !strings.Contains(err.Error(), "more than 10 skills") {
		t.Errorf("%v", err)
	}
	for i := range maxSkillZipEntries - 1 {
		entries = append(entries, fmt.Sprintf("other/%d", i), "")
	}
	entries = append(entries, "s/SKILL.md", md)
	if sets, _, err := readSkillUpload(skillZip(t, entries...)); err != nil || len(sets) != 1 || len(sets[0]) != 1 {
		t.Errorf("%v %v", err, sets)
	}
	if _, _, err := readSkillUpload(skillZip(t, append(entries, "one more", "")...)); err == nil || !strings.Contains(err.Error(), "entries") {
		t.Errorf("%v", err)
	}
	if _, _, err := readSkillUpload(skillZip(t, "a.md", "x")); err == nil || !strings.Contains(err.Error(), "no SKILL.md") {
		t.Errorf("%v", err)
	}
	// Everything unpacked from one zip has a limit, however well it was packed.
	bomb := []string{"SKILL.md", md}
	for i := range maxSkillZipUnpacked/maxSkillFile + 5 {
		bomb = append(bomb, fmt.Sprintf("f%d.md", i), strings.Repeat("x", maxSkillFile))
	}
	sets, skipped, err = readSkillUpload(skillZip(t, bomb...))
	if err != nil || skillBytes(sets[0]) > maxSkillZipUnpacked || len(skipped) < 5 {
		t.Errorf("%v, %d bytes, %d left out", err, skillBytes(sets[0]), len(skipped))
	}
}

// Of several skills in one zip, those that can be added are, and the others are named.
func TestSkillUploadPartly(t *testing.T) {
	c := skillsFixture(t)
	mustSaveSkill(t, c, adminID, "taken", "d")
	code, out, body := skillCall(t, c, nil, "POST", "/api/skills/upload", skillZip(t, "a/SKILL.md", skillMD("fresh", "d", "allowed-tools: Bash"), "b/SKILL.md", skillMD("taken", "d"), "c/SKILL.md", "no front matter"))
	w := fmt.Sprint(out["warnings"])
	if code != 201 || len(out["skills"].([]any)) != 1 || !strings.Contains(w, "taken: you already have") || !strings.Contains(w, "a skill: SKILL.md must start") || !strings.Contains(w, "Bash is not a tool") {
		t.Errorf("%d %s", code, body)
	}
	if code, out, _ := skillCall(t, c, nil, "POST", "/api/skills/upload", []byte(skillMD("taken", "d"))); code != 400 || !strings.Contains(fmt.Sprint(out["error"]), "nothing was added: taken: you already have") {
		t.Errorf("%d %v", code, out)
	}
	id := c.ownSkillByName(adminID, "taken").ID
	if code, _, _ := skillCall(t, c, nil, "POST", "/api/skills/upload?replace="+id, skillZip(t, "a/SKILL.md", skillMD("p", "d"), "b/SKILL.md", skillMD("q", "d"))); code != 400 || len(c.skillFor(adminID, id).Versions) != 1 {
		t.Errorf("two skills as one new version: %d", code)
	}
}
