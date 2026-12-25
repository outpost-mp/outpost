package main

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// deleteRig is three accounts, of which Bea and Cal each own one of everything.
func deleteRig(t *testing.T) *accountsRig {
	g := newAccountsRig(t)
	g.c.projects, g.c.tasks, g.c.chats, g.c.jobs = map[string]*Project{}, map[string]*Task{}, map[string]*Chat{}, map[string]*JobRec{}
	retireTasksAtCleanup(t, g.c)
	fillAccount(t, g, "sB", "uB")
	fillAccount(t, g, "sC", "uC")
	return g
}

// owned is what the confirm dialog shows for an account.
func (g *accountsRig) owned(t *testing.T, uid string) (o userOwned) {
	t.Helper()
	w := g.call("GET", "/api/users/"+uid+"/data", "", "sA")
	if err := json.Unmarshal(w.Body.Bytes(), &o); err != nil || w.Code != 200 {
		t.Fatalf("what %s owns: %d %s", uid, w.Code, w.Body.String())
	}
	return o
}

// Deleting one account leaves everything of another one, and is not held up by the other one's work.
func TestDeletingOneAccountLeavesTheOthers(t *testing.T) {
	g := deleteRig(t)
	c := g.c
	had := g.owned(t, "uC")
	if had.Chats != 1 || had.Tasks != 2 || had.Projects != 1 || had.Shared != 0 || had.SharedSk != 0 || had.Stashes != 1 || had.Memories != 1 ||
		had.Templates != 1 || had.Skills != 1 || had.Pictures != 1 || had.Models3D != 1 || had.Groups != 1 || had.Tokens != 1 {
		t.Fatalf("what Cal owns: %+v", had)
	}
	c.nt.mu.Lock()
	c.nt.recent = []Notification{{Title: "beas", Owner: "uB"}, {Title: "cals", Owner: "uC"}}
	c.nt.mu.Unlock()
	busy := c.getTask("task_uC")
	setStatus(busy, "running")
	if w := g.call("DELETE", "/api/users/uB", "", "sA"); w.Code != 200 || strings.TrimSpace(w.Body.String()) != `{"ok":true}` {
		t.Fatalf("delete: %d %s", w.Code, w.Body.String())
	}
	setStatus(busy, "done")
	if got := g.owned(t, "uC"); !reflect.DeepEqual(got, had) {
		t.Errorf("Cal had %+v, and now %+v", had, got)
	}
	if g.live() != "sA sC" {
		t.Errorf("signed in after it: %s", g.live())
	}
	c.nt.mu.Lock()
	if len(c.nt.recent) != 1 || c.nt.recent[0].Owner != "uC" {
		t.Errorf("notices that wait: %+v", c.nt.recent)
	}
	c.nt.mu.Unlock()
	if w := g.call("GET", "/api/users/uB/data", "", "sA"); w.Code != 404 || !strings.Contains(w.Body.String(), "error") {
		t.Errorf("what a deleted account owns: %d %s", w.Code, w.Body.String())
	}
	if n := g.savedSessions(t); n != 2 {
		t.Errorf("a restart finds %d sign-ins, want 2", n)
	}
}

// Someone else's task in a project of the account counts as work under way, too: it goes with the project.
func TestATaskInTheAccountsProjectHoldsUpTheDelete(t *testing.T) {
	g := deleteRig(t)
	other := g.c.getTask("ptask_uC")
	other.ProjectID = g.c.getTask("ptask_uB").ProjectID
	setStatus(other, "running")
	if w := g.call("DELETE", "/api/users/uB", "", "sA"); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "still working") {
		t.Fatalf("delete: %d %s", w.Code, w.Body.String())
	}
	if g.live() != "sA sB sC" || g.owned(t, "uB").Tasks != 2 {
		t.Error("a refused delete changed something")
	}
	setStatus(other, "done")
	if w := g.call("DELETE", "/api/users/uB", "", "sA"); w.Code != 200 {
		t.Fatalf("delete: %d %s", w.Code, w.Body.String())
	}
	if g.c.getTask("ptask_uC") != nil {
		t.Error("the task in the deleted project is still there")
	}
}

// When something cannot be removed from the disk, the account stays, switched off and signed out, the admin is told, and
// deleting once more, with the disk in order, finishes it.
func TestAnAccountThatCouldNotBeDeletedStaysSwitchedOff(t *testing.T) {
	for _, name := range []string{"memory.json", "groups.json", filepath.Join("skills", "index.json"), "project.json"} {
		t.Run(filepath.Base(name), func(t *testing.T) {
			g := deleteRig(t)
			c := g.c
			c.mu.Lock()
			c.userByIDLocked("uB").InviteHash = "an invite that was not used"
			for _, p := range c.projects { // Bea takes part in Cal's project
				if p.Owner == "uC" {
					p.Members = []ProjectMember{{UserID: "uA2", Role: "use"}, {UserID: "uB", Role: "use"}}
					p.MemberChats = map[string]string{"uB": "chat_uB", "uA2": "x"}
					if name == "project.json" {
						name = filepath.Join(p.dir, name)
					}
				}
			}
			c.mu.Unlock()
			file := name
			if !filepath.IsAbs(file) {
				file = filepath.Join(c.dataDir, name)
			}
			var kept []string // what is there now, set aside with its second copy, and a folder in its place
			for _, f := range []string{file, file + ".bak"} {
				if os.Rename(f, f+".aside") == nil {
					kept = append(kept, f)
				}
			}
			if err := os.MkdirAll(filepath.Join(file, "in the way"), 0o700); err != nil {
				t.Fatal(err)
			}
			w := g.call("DELETE", "/api/users/uB", "", "sA")
			if w.Code != 500 || !strings.Contains(w.Body.String(), "the account stays, disabled") {
				t.Fatalf("delete: %d %s", w.Code, w.Body.String())
			}
			c2 := &Controller{dataDir: c.dataDir}
			if err := c2.loadUsers(); err != nil {
				t.Fatal(err)
			}
			if u := c2.userByIDLocked("uB"); u == nil || !u.Disabled || u.InviteHash != "" {
				t.Errorf("after a restart the account is %+v", u)
			}
			if g.live() != "sA sC" {
				t.Errorf("signed in: %s", g.live())
			}
			os.RemoveAll(file)
			for _, f := range kept {
				if err := os.Rename(f+".aside", f); err != nil {
					t.Fatal(err)
				}
			}
			if w := g.call("DELETE", "/api/users/uB", "", "sA"); w.Code != 200 {
				t.Fatalf("once more: %d %s", w.Code, w.Body.String())
			}
			if b, _ := os.ReadFile(file); strings.Contains(string(b), `"uB"`) {
				t.Errorf("%s still names the account: %s", filepath.Base(file), b)
			}
			if g.owned(t, "uC").Projects != 1 {
				t.Error("Cal's project is gone")
			}
			for _, p := range c.projects {
				if len(p.Members) != 1 || p.Members[0].UserID != "uA2" || len(p.MemberChats) != 1 {
					t.Errorf("Cal's project: members %+v, conversations %v", p.Members, p.MemberChats)
				}
			}
		})
	}
}

// Two admins deleting each other: the one who is switched off already deletes nobody.
func TestASwitchedOffAdminDeletesNobody(t *testing.T) {
	g := newAccountsRig(t)
	g.c.users = append(g.c.users, &User{ID: "uD", Name: "Dee", Role: roleAdmin, Created: time.Now(), Disabled: true, Pw: quickPw("dees password")})
	g.signIn("sD", "uD")
	if w := g.call("DELETE", "/api/users/uB", "", "sD"); w.Code != 401 && w.Code != 403 {
		t.Errorf("delete: %d %s", w.Code, w.Body.String())
	}
	if len(g.c.users) != 4 || g.c.userByIDLocked("uB").Disabled {
		t.Error("the account was touched")
	}
}
