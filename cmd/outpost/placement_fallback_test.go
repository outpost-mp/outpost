package main

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestRoleFallbacksAreCleaned(t *testing.T) {
	got := roleLineup([]RoleCfg{
		{Role: roleCoding, Model: "a", Fallbacks: []string{"", "a", "b", "b", "c", "d", "e"}},
		{Role: roleEmbeddings, Fallbacks: []string{"x"}},
	})
	if fb := got[0].Fallbacks; strings.Join(fb, ",") != "b,c,d" {
		t.Errorf("coding fallbacks: %v", fb)
	}
	for _, r := range got {
		if r.Role == roleEmbeddings && len(r.Fallbacks) != 0 {
			t.Errorf("embeddings kept fallbacks: %v", r.Fallbacks)
		}
	}
	if ch := roleChain(RoleCfg{Model: "a", Fallbacks: []string{"b"}}); strings.Join(ch, "|") != "a|b|" {
		t.Errorf("pinned chain: %q", ch)
	}
	if ch := roleChain(RoleCfg{Fallbacks: []string{"b"}}); strings.Join(ch, "|") != "|b" {
		t.Errorf("auto chain: %q", ch)
	}
}

// A loaded fallback serves its role: the status says "fallback", and chat does not try to switch away from it.
func TestLoadedFallbackServesRole(t *testing.T) {
	fb := "qwen2.5-coder-3b-q4km"
	c := switchCtl(bigCPU(), fb)
	setConns(c, map[string]*nodeConn{"n": {}})
	c.settings.Placement = ""
	c.settings.Roles = []RoleCfg{{Role: roleGeneral, Model: "not-loaded-anywhere", Fallbacks: []string{fb}}}
	c.mu.Lock()
	st := c.roleStatusLocked()
	c.mu.Unlock()
	var gen RoleStatus
	for _, r := range st {
		if r.Role == roleGeneral {
			gen = r
		}
	}
	if gen.State != "fallback" || len(gen.Nodes) != 1 || !gen.Nodes[0].Fallback {
		t.Fatalf("general status: %+v", gen)
	}
	c.mu.Lock()
	ok, isFb := c.roleServesLocked(c.roleCfgLocked(roleGeneral), needGeneral, fb)
	c.mu.Unlock()
	if !ok || !isFb {
		t.Errorf("roleServes: %v %v", ok, isFb)
	}
}

// When the first choice fails to load, chat loads the next fallback and says so in the note and the log.
func TestChatSwitchFallsBackWhenLoadFails(t *testing.T) {
	first, fb := "qwen2.5-coder-7b-q4km", "qwen2.5-coder-3b-q4km"
	c := switchCtl(bigCPU(), "")
	c.settings.Placement, c.settings.PlacementAutoGB = "", 1000
	c.dataDir = t.TempDir()
	c.chats = map[string]*Chat{"c1": {ID: "c1"}}
	for _, id := range []string{first, fb} {
		libModel(c, id, true)
	}
	c.settings.Roles = []RoleCfg{{Role: roleCoding, Model: first, Fallbacks: []string{fb}}}
	var tried []string
	c.loadStub = func(ctx context.Context, p *chatLoadPlan) error {
		tried = append(tried, p.Model)
		if p.Model == first {
			return errors.New("out of memory")
		}
		return nil
	}
	oldOther, oldDL := chatAskOther, chatAskDownload
	chatAskOther, chatAskDownload = time.Minute, time.Minute // a prompt would hang the test
	defer func() { chatAskOther, chatAskDownload = oldOther, oldDL }()
	hist := []ChatMessage{{Role: "system"}, {Role: "user", Content: "fix the bug in main.go"}}
	done := make(chan struct{})
	var note string
	var abort *ChatMsg
	go func() { _, note, abort = c.chatSwitch(context.Background(), "c1", "auto", hist); close(done) }()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("chatSwitch waited for an answer")
	}
	if abort != nil || strings.Join(tried, ",") != first+","+fb {
		t.Fatalf("tried %v abort %+v", tried, abort)
	}
	if !strings.Contains(note, "out of memory") || !strings.Contains(note, "fallback") {
		t.Errorf("note: %q", note)
	}
	ev := c.placeEvents()
	if len(ev) != 1 || ev[0].Model != fb || !strings.Contains(ev[0].Why, "fallback") {
		t.Errorf("log: %+v", ev)
	}
}

// A pinned model that fits no node is passed over for the first fallback that does, before any load.
func TestChatSwitchPlansFallbackWhenFirstCannotBePlaced(t *testing.T) {
	fb := "qwen2.5-coder-3b-q4km"
	c := switchCtl(bigCPU(), "")
	c.settings.Placement, c.settings.PlacementAutoGB = "", 1000
	c.dataDir = t.TempDir()
	c.chats = map[string]*Chat{"c1": {ID: "c1"}}
	libModel(c, fb, true)
	c.settings.Roles = []RoleCfg{{Role: roleCoding, Model: "no-such-model", Fallbacks: []string{fb}}}
	var got []string
	c.loadStub = func(ctx context.Context, p *chatLoadPlan) error { got = append(got, p.Model); return nil }
	hist := []ChatMessage{{Role: "system"}, {Role: "user", Content: "fix the bug in main.go"}}
	_, note, _ := c.chatSwitch(context.Background(), "c1", "auto", hist)
	if strings.Join(got, ",") != fb || !strings.Contains(note, "Loaded the fallback") || !strings.Contains(note, "no-such-model") {
		t.Fatalf("loads %v note %q", got, note)
	}
}

// Keeping a role ready moves on to its fallback when the first choice fails to load.
func TestFillLineupUsesFallback(t *testing.T) {
	first, fb := "qwen2.5-coder-7b-q4km", "qwen2.5-coder-3b-q4km"
	c := switchCtl(bigCPU(), "")
	setConns(c, map[string]*nodeConn{"n": {}})
	c.settings.Placement, c.settings.PlacementAutoGB = "", 1000
	c.dataDir = t.TempDir()
	for _, id := range []string{first, fb} {
		libModel(c, id, true)
	}
	c.settings.Roles = []RoleCfg{{Role: roleCoding, Model: first, Fallbacks: []string{fb}}, {Role: roleGeneral, Keep: "demand"}}
	var tried []string
	c.loadStub = func(ctx context.Context, p *chatLoadPlan) error {
		tried = append(tried, p.Model)
		if p.Model == first {
			return errors.New("out of memory")
		}
		return nil
	}
	c.fillLineup(context.Background())
	if strings.Join(tried, ",") != first+","+fb {
		t.Fatalf("tried %v", tried)
	}
	ev := c.placeEvents()
	if len(ev) != 1 || !strings.Contains(ev[0].Why, "fallback") || !strings.Contains(ev[0].Why, "out of memory") {
		t.Errorf("log: %+v", ev)
	}
}

func TestPlacementHTTPSavesFallbacks(t *testing.T) {
	c := switchCtl(bigCPU(), "")
	c.dataDir = t.TempDir()
	body := `{"roles":[{"role":"coding","model":"a","fallbacks":["b","a","c"]}]}`
	w := httptest.NewRecorder()
	c.handleSavePlacement(w, httptest.NewRequest("POST", "/api/placement", strings.NewReader(body)))
	if w.Code != 200 || strings.Join(c.settings.Roles[0].Fallbacks, ",") != "b,c" {
		t.Fatalf("%d %s %+v", w.Code, w.Body, c.settings.Roles)
	}
	for _, bad := range []string{`["a","b","c","d"]`, `["nomic-embed-text-v1.5-q8"]`} {
		w = httptest.NewRecorder()
		c.handleSavePlacement(w, httptest.NewRequest("POST", "/api/placement", strings.NewReader(`{"roles":[{"role":"coding","fallbacks":`+bad+`}]}`)))
		if w.Code != 400 {
			t.Errorf("%s: %d", bad, w.Code)
		}
	}
}
