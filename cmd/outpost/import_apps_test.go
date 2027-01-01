package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

type importRig struct {
	*Controller
	t   *testing.T
	mux *http.ServeMux
}

func newImportRig(t *testing.T) *importRig {
	c, _, _ := clusterFixture(t)
	c.projects = map[string]*Project{}
	r := &importRig{c, t, http.NewServeMux()}
	r.mux.HandleFunc("GET /api/import", c.handleImportGet)
	r.mux.HandleFunc("POST /api/import", c.handleImportRead)
	r.mux.HandleFunc("POST /api/import/apply", c.handleImportApply)
	r.mux.HandleFunc("DELETE /api/import", c.handleImportDrop)
	r.mux.HandleFunc("DELETE /api/import/chats", c.handleImportChatsDelete)
	return r
}

type importPageView struct {
	Error  string `json:"error"`
	Chats  int    `json:"imported_chats"`
	Import *struct {
		ID      string         `json:"id"`
		State   string         `json:"state"`
		Result  importResult   `json:"result"`
		Found   []importedChat `json:"chats"`
		Servers []struct {
			Name  string   `json:"name"`
			Needs []string `json:"needs"`
		} `json:"servers"`
		Projects []struct {
			Key  string `json:"key"`
			Have bool   `json:"have"`
		} `json:"projects"`
		Instructions []struct {
			Text string `json:"text"`
		} `json:"instructions"`
		Memories []struct {
			Text string `json:"text"`
		} `json:"memories"`
		Skills []struct {
			Name string `json:"name"`
			Have bool   `json:"have"`
		} `json:"skills"`
	} `json:"import"`
	raw string
}

func (r *importRig) do(user, method, path, ctype string, body []byte) (int, importPageView) {
	r.t.Helper()
	i := slices.IndexFunc(r.users, func(u *User) bool { return u.ID == user })
	w, req := httptest.NewRecorder(), httptest.NewRequest(method, path, bytes.NewReader(body))
	req.Header.Set("Content-Type", ctype)
	r.withUser(req, r.users[i])
	r.mux.ServeHTTP(w, req)
	v := importPageView{raw: w.Body.String()}
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
		r.t.Fatalf("%s %s: %v in %s", method, path, err, v.raw)
	}
	return w.Code, v
}

func (r *importRig) upload(user string, files map[string]string) (int, importPageView) {
	r.t.Helper()
	var b bytes.Buffer
	m := multipart.NewWriter(&b)
	for name, text := range files {
		p, err := m.CreateFormFile(name, filepath.Base(name))
		if err != nil {
			r.t.Fatal(err)
		}
		p.Write([]byte(text))
	}
	m.Close()
	return r.do(user, "POST", "/api/import", m.FormDataContentType(), b.Bytes())
}

// apply imports what pick says and waits until it is saved.
func (r *importRig) apply(user string, pick map[string]any) importResult {
	r.t.Helper()
	b, _ := json.Marshal(pick)
	if code, v := r.do(user, "POST", "/api/import/apply", "application/json", b); code != 202 {
		r.t.Fatalf("apply: %d %s", code, v.raw)
	}
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if _, v := r.do(user, "GET", "/api/import", "", nil); v.Import != nil && v.Import.State == "done" {
			return v.Import.Result
		}
	}
	r.t.Fatal("the import did not end")
	return importResult{}
}

const claudeChats = `[
 {"uuid":"c1","name":"Garden plan","created_at":"2026-03-01T10:00:00Z","updated_at":"2026-03-02T10:00:00Z","chat_messages":[
  {"sender":"human","text":"What grows in shade?","created_at":"2026-03-01T10:00:00Z"},{"sender":"assistant","text":"Ferns.","created_at":"2026-03-01T10:00:05Z"}]},
 {"uuid":"c2","name":"Only an answer","created_at":"2026-04-01T10:00:00Z","updated_at":"2026-04-01T10:00:00Z","chat_messages":[{"sender":"assistant","text":"Hello again."}]}]`

func claudeExport() map[string]string {
	return map[string]string{
		"export/conversations.json":                                 claudeChats,
		"export/projects/0f6b1c1e-2222-4a4a-9b9b-000000000001.json": `{"uuid":"0f6b1c1e-2222-4a4a-9b9b-000000000001","name":"Shed","prompt_template":"Use metric.","docs":[{"filename":"../../plan.md","content":"Two walls."},{"filename":"plan.md","content":"Four walls."}]}`,
		"export/memories.json":                                      `[{"conversations_memory":"- Lives near a lake.","project_memories":{"0f6b1c1e-2222-4a4a-9b9b-000000000001":"- The shed is red."}}]`,
		".claude/CLAUDE.md":                                         "Write short functions.",
		".claude/skills/tidy/SKILL.md":                              "---\nname: tidy\ndescription: Tidies a list.\n---\nSort it.",
		"Claude/claude_desktop_config.json":                         `{"mcpServers":{"hub":{"command":"npx","args":["-y","hub-mcp","--token","arg-SECRET-1"],"env":{"HUB_KEY":"env-SECRET-2"}}}}`,
	}
}

func TestImportFromAnotherApp(t *testing.T) {
	r := newImportRig(t)
	code, v := r.upload("u1", claudeExport())
	if code != 200 || v.Import == nil {
		t.Fatalf("upload: %d %s", code, v.raw)
	}
	x := v.Import
	if len(x.Found) != 2 || len(x.Projects) != 1 || len(x.Memories) != 2 || len(x.Skills) != 1 || len(x.Instructions) != 1 || len(x.Servers) != 1 {
		t.Fatalf("found: %s", v.raw)
	}
	if strings.Contains(v.raw, "SECRET") || !slices.Contains(x.Servers[0].Needs, "HUB_KEY") {
		t.Errorf("a key is in what the page is sent, or its name is not: %+v", x.Servers)
	}
	// Nothing is saved before the person says so, and nobody else sees it.
	if n := len(r.importedChats("u1")) + len(r.importedProjects("u1")); n != 0 {
		t.Errorf("%d things were saved by looking", n)
	}
	if _, o := r.do(adminID, "GET", "/api/import", "", nil); o.Import != nil {
		t.Error("another person sees the import")
	}
	pick := map[string]any{"id": x.ID, "instructions": []map[string]string{{"text": "Write short functions.", "to": "chat"}}, "memories": []int{0, 1, 99, -1},
		"projects": []string{x.Projects[0].Key, "nope"}, "skills": []int{0}, "chats": []string{x.Found[0].Key, x.Found[1].Key}}
	b, _ := json.Marshal(pick)
	if code, o := r.do(adminID, "POST", "/api/import/apply", "", b); code != 409 {
		t.Errorf("another person's import could be saved: %d %s", code, o.raw)
	}
	res := r.apply("u1", pick)
	if res.Chats != 2 || res.Projects != 1 || res.Memories != 2 || res.Skills != 1 || res.Instructions != 1 {
		t.Fatalf("result: %+v", res)
	}
	for key, ch := range r.importedChats("u1") {
		ch.mu.Lock()
		if !ch.Archived || ch.Messages[0].Role != "user" || ch.Owner != "u1" {
			t.Errorf("chat %s: archived %v, first message %q, owner %s", key, ch.Archived, ch.Messages[0].Role, ch.Owner)
		}
		for _, m := range ch.Messages {
			if !m.Outside || m.ID == "" || m.At.IsZero() {
				t.Errorf("chat %s: message %+v", key, m)
			}
		}
		if ch.Title == "Garden plan" && ch.Updated.Month() != time.March {
			t.Errorf("the chat lost its date: %v", ch.Updated)
		}
		ch.mu.Unlock()
	}
	p := r.importedProjects("u1")[x.Projects[0].Key]
	if p == nil || !p.InstrOthers || p.Instructions != "Use metric." {
		t.Fatalf("project: %+v", p)
	}
	names := []string{}
	filepath.WalkDir(p.dir, func(path string, d os.DirEntry, err error) error {
		if err == nil && strings.Contains(d.Name(), "plan") {
			names = append(names, d.Name())
		}
		return nil
	})
	if len(names) != 2 {
		t.Errorf("two documents of one name became %v", names)
	}
	inProject := 0
	for _, m := range r.mem().all() {
		if m.Owner == "u1" && m.Project == p.ID {
			inProject++
		}
	}
	if inProject != 1 {
		t.Errorf("%d facts in the project, want 1", inProject)
	}
	s := r.ownSkillByName("u1", "tidy")
	if s == nil {
		t.Fatal("no skill")
	}
	if slices.ContainsFunc(r.enabledSkills("u1"), func(k *Skill) bool { return k.ID == s.ID }) {
		t.Error("the skill is switched on")
	}
	if chat, _ := r.ownInstructions("u1"); chat != "Write short functions." {
		t.Errorf("instructions: %q", chat)
	}
	if other, _ := r.ownInstructions(adminID); strings.Contains(other, "short functions") {
		t.Error("the instructions went to another person")
	}

	// The same file again brings nothing twice.
	_, v = r.upload("u1", claudeExport())
	if !v.Import.Found[0].Have || !v.Import.Projects[0].Have || !v.Import.Skills[0].Have {
		t.Errorf("not marked as here already: %s", v.raw)
	}
	pick["id"] = v.Import.ID
	delete(pick, "skills")
	if res = r.apply("u1", pick); res.Chats != 0 || res.Projects != 0 {
		t.Errorf("imported twice: %+v", res)
	}
	if chat, _ := r.ownInstructions("u1"); chat != "Write short functions." {
		t.Errorf("instructions were added twice: %q", chat)
	}

	// Taking the chats back leaves one that was used since.
	for _, ch := range r.importedChats("u1") {
		ch.mu.Lock()
		if ch.Title == "Garden plan" {
			ch.Archived, ch.Updated = false, time.Now()
		}
		ch.mu.Unlock()
	}
	if code, o := r.do("u1", "DELETE", "/api/import/chats", "", nil); code != 200 || !strings.Contains(o.raw, `"removed":1`) || !strings.Contains(o.raw, `"kept":1`) {
		t.Errorf("remove: %d %s", code, o.raw)
	}
	if code, _ := r.do("u1", "DELETE", "/api/import", "", nil); code != 200 {
		t.Errorf("drop: %d", code)
	}
	if left, _ := os.ReadDir(r.importsDir()); len(left) != 0 {
		t.Errorf("%d folders left in imports", len(left))
	}
}

func TestImportSaysWhatDoesNotFit(t *testing.T) {
	r := newImportRig(t)
	if code, v := r.upload("u1", map[string]string{"notes.json": `{"a":1}`}); code != 400 || v.Error == "" {
		t.Errorf("a file of nothing known: %d %s", code, v.raw)
	}
	if left, _ := os.ReadDir(r.importsDir()); len(left) != 0 {
		t.Error("a refused upload left its files")
	}
	if code, v := r.upload("u1", map[string]string{"a.zip": "PK\x03\x04 broken"}); code != 400 {
		t.Errorf("a broken zip: %d %s", code, v.raw)
	}
	_, v := r.upload("u1", map[string]string{"CLAUDE.md": "Be brief."})
	b := fmt.Appendf(nil, `{"id":%q,"instructions":[{"text":%q,"to":"chat"}]}`, v.Import.ID, strings.Repeat("x", maxChatInstructions+1))
	if code, o := r.do("u1", "POST", "/api/import/apply", "", b); code != 400 || !strings.Contains(o.Error, "characters") {
		t.Errorf("instructions that are too long: %d %s", code, o.raw)
	}
	// The import is still open after that.
	if _, o := r.do("u1", "GET", "/api/import", "", nil); o.Import == nil || o.Import.State != "" {
		t.Errorf("the import is gone: %s", o.raw)
	}
}

func TestImportIsForgottenAfterAWhile(t *testing.T) {
	old := importKeep
	importKeep = 30 * time.Millisecond
	t.Cleanup(func() { importKeep = old })
	r := newImportRig(t)
	if code, v := r.upload("u1", map[string]string{"CLAUDE.md": "Be brief."}); code != 200 {
		t.Fatalf("%d %s", code, v.raw)
	}
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		left, _ := os.ReadDir(r.importsDir())
		if r.imports.get("u1") == nil && len(left) == 0 {
			return
		}
		if time.Now().After(end) {
			t.Fatal("the import and its files are still there")
		}
	}
}
