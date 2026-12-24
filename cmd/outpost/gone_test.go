package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// Deleted means gone: the Go side of testing/e2e/gone.py, for what the rig cannot make (pictures, 3D models) and for
// the rules of deleting an account. Each test puts a marker in, deletes, and reads every file of the data folder.

const goneMark = "zqgonemark"

// leftIn lists the files under dir whose name or contents still hold the marker.
func leftIn(t *testing.T, dir string) []string {
	t.Helper()
	var left []string
	filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if strings.Contains(d.Name(), goneMark) {
			left = append(left, p+" (its name)")
		}
		if d.Type().IsRegular() {
			if b, _ := os.ReadFile(p); bytes.Contains(b, []byte(goneMark)) {
				left = append(left, p)
			}
		}
		return nil
	})
	return left
}

// fillAccount gives uid one of everything an account can own, each carrying the marker, and returns the ids.
func fillAccount(t *testing.T, g *accountsRig, cookie, uid string) (chatID, taskID, projID string) {
	t.Helper()
	c := g.c
	post := func(path, body string) map[string]any {
		t.Helper()
		w := g.call("POST", path, body, cookie)
		if w.Code != 200 {
			t.Fatalf("POST %s: %d %s", path, w.Code, w.Body.String())
		}
		var out map[string]any
		json.Unmarshal(w.Body.Bytes(), &out)
		return out
	}
	post("/api/memory", `{"text":"my dog is `+goneMark+`mem"}`)
	post("/api/groups", `{"name":"`+goneMark+`grp","color":"blue"}`)
	post("/api/templates", `{"name":"`+goneMark+`tpl","request":{"prompt":"build `+goneMark+`tplprompt","planner":"node:n1"}}`)
	post("/api/me/prefs", `{"chat_instructions":"call me `+goneMark+`pref"}`)
	post("/api/apitokens", `{"name":"`+goneMark+`tok","scope":""}`)
	st := post("/api/stash", `{"name":"`+goneMark+`stash","description":"about `+goneMark+`"}`)
	if w := g.call("POST", "/api/stash/"+st["id"].(string)+"/resources?name="+goneMark+"file.txt", "the light is called "+goneMark+"doc", cookie); w.Code != 200 {
		t.Fatalf("stash file: %d %s", w.Code, w.Body.String())
	}
	projID = post("/api/projects", `{"name":"`+goneMark+`proj","instructions":"rule `+goneMark+`instr"}`)["id"].(string)
	if w := g.call("POST", "/api/skills/upload", "---\nname: gone-skill-"+strings.ToLower(uid)+"\ndescription: Use for "+goneMark+"\n---\nSay "+goneMark+"skill.\n", cookie); w.Code != 201 {
		t.Fatalf("skill: %d %s", w.Code, w.Body.String())
	}

	// A chat with a picture, a document and a run's file; a finished task with a share link; one more task in the project.
	chatID = "chat_" + uid
	ch := &Chat{ID: chatID, Owner: uid, Title: goneMark + "chat", dir: c.chatsDir(), Messages: []ChatMsg{{ID: "m1", Role: "user", Text: "hello " + goneMark + "text"}}}
	for _, sub := range []string{"-images", "-docs", "-runs"} {
		os.MkdirAll(filepath.Join(c.chatsDir(), chatID+sub), 0o700)
		os.WriteFile(filepath.Join(c.chatsDir(), chatID+sub, "f.txt"), []byte(goneMark+sub), 0o600)
	}
	ch.mu.Lock()
	ch.saveLocked()
	ch.saveLocked() // twice: the previous copy holds it as well
	ch.mu.Unlock()
	c.chatMu.Lock()
	if c.chats == nil {
		c.chats = map[string]*Chat{}
	}
	c.chats[chatID] = ch
	c.chatMu.Unlock()
	mk := func(id, proj string) *Task {
		tk := &Task{ID: id, Owner: uid, ProjectID: proj, dir: filepath.Join(c.tasksDir(), id), Status: "done", Title: goneMark + "task", Prompt: "build " + goneMark + "prompt",
			Planner: "claude", CostUSD: 0.5, ClaudeCalls: 1, Created: time.Now(), resume: make(chan struct{}, 1)}
		os.MkdirAll(filepath.Join(tk.dir, "attachments"), 0o700)
		os.WriteFile(filepath.Join(tk.dir, "attachments", goneMark+".txt"), []byte(goneMark+"attached"), 0o600)
		tk.mu.Lock()
		tk.saveLocked()
		tk.mu.Unlock()
		c.mu.Lock()
		if c.tasks == nil {
			c.tasks = map[string]*Task{}
		}
		c.tasks[id] = tk
		c.mu.Unlock()
		return tk
	}
	taskID = "task_" + uid
	mk(taskID, "")
	mk("ptask_"+uid, projID)
	l := c.spendLedger() // their cost, under their titles
	l.mu.Lock()
	l.addLocked(time.Now(), "claude", taskID, goneMark+"task", "Claude", 1, 10, 10, 0.5, uid)
	l.addLocked(time.Now(), "claude", "ptask_"+uid, goneMark+"task", "Claude", 1, 10, 10, 0.5, uid)
	l.saveLocked()
	l.saveLocked()
	l.mu.Unlock()
	post("/api/tasks/"+taskID+"/shares", `{"expires_days":1}`)
	// A job record of the chat and a kept model call, as an answer leaves them in memory.
	c.mu.Lock()
	if c.jobs == nil {
		c.jobs = map[string]*JobRec{}
	}
	now := time.Now()
	c.addJobLocked(&JobRec{ID: "job_" + uid, Kind: "inference", Command: "Chat", Status: "succeeded", Ended: &now, Inference: &InferenceOutput{Text: goneMark + "answer"}, item: chatID})
	c.addJobLocked(&JobRec{ID: "jobrun_" + uid, Kind: "inference", Command: "Chat", Status: "running", item: chatID})
	c.addJobLocked(&JobRec{ID: "jobtask_" + uid, Kind: "exec", Command: "tests of " + goneMark + "task", Status: "failed", Ended: &now, item: taskID})
	c.mu.Unlock()
	c.captures.mu.Lock()
	c.captures.list = append(c.captures.list, &callCapture{ID: "cap_" + uid, At: now, Request: json.RawMessage(`"` + goneMark + `"`), chat: chatID})
	c.captures.mu.Unlock()
	c.deliverNotification("done", goneMark+"task", "finished", taskID)
	// A picture and a 3D model, each with a file and a job record.
	if c.gens == nil {
		c.gens = &genStore{recs: map[string]*GenRec{}}
	}
	if c.cad == nil {
		c.cad = &cadStore{recs: map[string]*CadRec{}, cancels: map[string]context.CancelFunc{}}
	}
	gen := &GenRec{ID: "gen_" + uid, Owner: uid, Kind: "image", Prompt: "a " + goneMark + "picture", Label: goneMark}
	c.gens.mu.Lock()
	c.gens.recs[gen.ID] = gen
	c.gens.mu.Unlock()
	c.saveGen(gen)
	os.WriteFile(filepath.Join(c.genDir(), gen.ID, "1.png"), []byte(goneMark+"png"), 0o600)
	cad := &CadRec{ID: "cad_" + uid, Owner: uid, Title: goneMark + "part", Prompt: "a " + goneMark + "bracket", Status: "done"}
	c.cad.mu.Lock()
	c.cad.recs[cad.ID] = cad
	c.cad.mu.Unlock()
	os.MkdirAll(filepath.Join(c.cadDir(), cad.ID), 0o700)
	os.WriteFile(filepath.Join(c.cadDir(), cad.ID, "model.scad"), []byte("// "+goneMark), 0o600)
	c.mu.Lock()
	c.addJobLocked(&JobRec{ID: "jobgen_" + uid, Kind: "exec", Command: "Picture: " + goneMark, Status: "succeeded", Ended: &now, item: gen.ID})
	c.addJobLocked(&JobRec{ID: "jobcad_" + uid, Kind: "inference", Command: "3D model", Status: "succeeded", Ended: &now, Inference: &InferenceOutput{Text: goneMark}, item: cad.ID})
	c.mu.Unlock()
	return chatID, taskID, projID
}

func TestDeleteAccountRemovesAllItOwns(t *testing.T) {
	g := newAccountsRig(t)
	c := g.c
	c.projects, c.tasks, c.chats, c.jobs = map[string]*Project{}, map[string]*Task{}, map[string]*Chat{}, map[string]*JobRec{}
	retireTasksAtCleanup(t, c)
	chatID, taskID, projID := fillAccount(t, g, "sB", "uB")
	// Cal keeps what is Cal's, and is a member of Bea's project with a conversation there.
	if w := g.call("POST", "/api/memory", `{"text":"cal keeps this"}`, "sC"); w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	if w := g.call("POST", "/api/projects/"+projID+"/share", `{"user_id":"uC","role":"use"}`, "sB"); w.Code != 200 {
		t.Fatalf("share: %d %s", w.Code, w.Body.String())
	}
	calChat := &Chat{ID: "chat_cal_in_bea", Owner: "uC", ProjectID: projID, dir: c.chatsDir(), Messages: []ChatMsg{{ID: "m1", Role: "user", Text: goneMark + " said in bea's project"}}}
	calChat.mu.Lock()
	calChat.saveLocked()
	calChat.mu.Unlock()
	c.chatMu.Lock()
	c.chats[calChat.ID] = calChat
	c.chatMu.Unlock()
	calOwn := g.call("POST", "/api/projects", `{"name":"cals own"}`, "sC")
	var calProj struct{ ID string }
	json.Unmarshal(calOwn.Body.Bytes(), &calProj)
	if w := g.call("POST", "/api/projects/"+calProj.ID+"/share", `{"user_id":"uB","role":"edit"}`, "sC"); w.Code != 200 {
		t.Fatalf("share: %d %s", w.Code, w.Body.String())
	}
	cp := c.getProject(calProj.ID) // Bea has a conversation of her own in Cal's project, and the second copy knows it
	cp.mu.Lock()
	cp.MemberChats = map[string]string{"uB": "chat_uB"}
	cp.mu.Unlock()
	cp.save()
	cp.save()
	// A second admin, who may not delete the first one, and an admin's API token, which may not delete anyone.
	c.mu.Lock()
	c.users = append(c.users, &User{ID: "uD", Name: "Dee", Role: roleAdmin, Created: time.Now(), Pw: quickPw("dees password")})
	c.mu.Unlock()
	g.signIn("sD", "uD")
	var tok struct{ Token string }
	json.Unmarshal(g.call("POST", "/api/apitokens", `{"name":"admins","scope":""}`, "sA").Body.Bytes(), &tok)
	if tok.Token == "" {
		t.Fatal("no admin token to try")
	}
	if w := g.call("DELETE", "/api/users/uB", "", "bearer "+tok.Token); w.Code != 401 && w.Code != 403 {
		t.Errorf("an API token deleted an account: %d %s", w.Code, w.Body.String())
	}
	if w := g.call("GET", "/api/users/uB/data", "", "bearer "+tok.Token); w.Code != 401 && w.Code != 403 {
		t.Errorf("an API token read what an account owns: %d", w.Code)
	}
	if len(leftIn(t, c.dataDir)) < 10 {
		t.Fatalf("the test did not put its marker on disk: %v", leftIn(t, c.dataDir))
	}

	// Who may, and whom.
	for _, tc := range []struct {
		who, id string
		code    int
	}{{"sB", "uC", 403}, {"sC", "uC", 403}, {"sA", adminID, 409}, {"sD", adminID, 409}, {"sD", "uD", 409}, {"sA", "nobody", 404}, {"", "uB", 401}} {
		if w := g.call("DELETE", "/api/users/"+tc.id, "", tc.who); w.Code != tc.code {
			t.Errorf("DELETE /api/users/%s as %q: %d, want %d (%s)", tc.id, tc.who, w.Code, tc.code, w.Body.String())
		}
	}
	// The dialog's numbers.
	var own userOwned
	json.Unmarshal(g.call("GET", "/api/users/uB/data", "", "sA").Body.Bytes(), &own)
	if own.Chats != 1 || own.Tasks != 2 || own.Projects != 1 || own.Shared != 1 || own.Stashes != 1 || own.Memories != 1 || own.Templates != 1 || own.Skills != 1 || own.Pictures != 1 || own.Models3D != 1 || own.Groups != 1 || own.Tokens != 1 {
		t.Errorf("what Bea owns: %+v", own)
	}
	if w := g.call("GET", "/api/users/uB/data", "", "sC"); w.Code != 403 {
		t.Errorf("another user read what Bea owns: %d", w.Code)
	}
	// A task still working stops the delete, and nothing is touched.
	c.mu.Lock()
	tk := c.tasks[taskID]
	c.mu.Unlock()
	tk.mu.Lock()
	tk.Status = "running"
	tk.mu.Unlock()
	if w := g.call("DELETE", "/api/users/uB", "", "sA"); w.Code != 409 || !strings.Contains(w.Body.String(), "still working") {
		t.Fatalf("delete with a running task: %d %s", w.Code, w.Body.String())
	}
	if c.getChat(chatID) == nil || g.call("GET", "/api/me", "", "sB").Code != 200 {
		t.Fatal("a refused delete removed something or signed Bea out")
	}
	tk.mu.Lock()
	tk.Status = "done"
	tk.mu.Unlock()

	if w := g.call("DELETE", "/api/users/uB", "", "sA"); w.Code != 200 {
		t.Fatalf("delete: %d %s", w.Code, w.Body.String())
	}
	// On disk: only the audit log still has it, in the lines for the token Bea made and the project Bea shared.
	left := slices.DeleteFunc(leftIn(t, c.dataDir), func(p string) bool { return filepath.Base(p) == "audit.log" })
	if len(left) != 0 {
		t.Errorf("still on disk after the account was deleted:\n%s", strings.Join(left, "\n"))
	}
	// In memory: the lists, the job records, the kept calls, the notifications.
	c.mu.Lock()
	for id, j := range c.jobs {
		if id != "jobrun_uB" { // still running: goes when it ends
			t.Errorf("job record %s (%s) is still there", id, j.Command)
		}
	}
	if run := c.jobs["jobrun_uB"]; run == nil || !run.dropped {
		t.Error("the running job of the deleted chat must be marked to go when it ends")
	} else {
		c.finishJobLocked(run, "cancelled", nil)
		if c.jobs["jobrun_uB"] != nil || len(c.jobOrder) != 0 {
			t.Error("the job of a deleted chat stayed after it ended")
		}
	}
	for _, id := range []string{chatID, taskID, "gen_uB", "cad_uB"} {
		if _, ok := c.forgotten[id]; !ok {
			t.Errorf("%s is not remembered as deleted, so a job sent for it just afterwards would keep its record", id)
		}
	}
	if len(c.tasks) != 0 || len(c.templates) != 0 || c.userByIDLocked("uB") != nil {
		t.Errorf("left: %d tasks, %d saved tasks, account %v", len(c.tasks), len(c.templates), c.userByIDLocked("uB"))
	}
	for _, tok := range c.apiTokens {
		if tok.Name != "admins" {
			t.Errorf("token %q is still there", tok.Name)
		}
	}
	c.mu.Unlock()
	if len(c.gens.recs) != 0 || len(c.cad.recs) != 0 {
		t.Errorf("left: %d pictures, %d 3D models", len(c.gens.recs), len(c.cad.recs))
	}
	c.deliverNotification("done", goneMark+"task", "a notice that was on its way when the task went", taskID)
	if n := len(c.captures.list); n != 0 {
		t.Errorf("%d kept model calls left", n)
	}
	if n := len(c.nt.recent); n != 0 {
		t.Errorf("%d notifications left", n)
	}
	if c.getChat(calChat.ID) != nil {
		t.Error("a conversation in the deleted project stayed")
	}
	if g.call("GET", "/api/me", "", "sB").Code == 200 {
		t.Error("the deleted account is still signed in")
	}
	// The spending record keeps the cost and loses the title.
	b, _ := os.ReadFile(filepath.Join(c.dataDir, "spend.json"))
	if !bytes.Contains(b, []byte(`"deleted":true`)) || bytes.Contains(b, []byte(goneMark)) {
		t.Errorf("spend.json after the delete: %s", b)
	}
	// Cal lost nothing of Cal's own, and Bea is out of Cal's project.
	var mems struct{ Memories []Memory }
	json.Unmarshal(g.call("GET", "/api/memory", "", "sC").Body.Bytes(), &mems)
	if len(mems.Memories) != 1 {
		t.Errorf("Cal's memories: %+v", mems.Memories)
	}
	p := c.getProject(calProj.ID)
	if p == nil || len(p.Members) != 0 {
		t.Errorf("Cal's project after Bea was deleted: %+v", p)
	}
	pj, _ := os.ReadFile(filepath.Join(p.dir, "project.json"))
	if bytes.Contains(pj, []byte(`"uB"`)) {
		t.Errorf("Cal's project.json still names the deleted account: %s", pj)
	}
	if pb, _ := os.ReadFile(filepath.Join(p.dir, "project.json.bak")); bytes.Contains(pb, []byte(`"uB"`)) {
		t.Errorf("the second copy of Cal's project.json still names the deleted account: %s", pb)
	}
	// A restart reads the same: nobody comes back.
	c2 := &Controller{dataDir: c.dataDir}
	if err := c2.loadUsers(); err != nil || c2.userByIDLocked("uB") != nil || len(c2.users) != 3 {
		t.Errorf("after a restart: %v, %d accounts", err, len(c2.users))
	}
	if b, _ := os.ReadFile(filepath.Join(c.dataDir, "audit.log")); !bytes.Contains(b, []byte(`"user.delete"`)) {
		t.Errorf("no audit line for the delete: %s", b)
	}
}

// The last change to a list file must not leave what it removed in the second copy beside the file.
func TestRemovedTextIsNotInTheSecondCopy(t *testing.T) {
	g := newAccountsRig(t)
	c := g.c
	c.settings = defaultSettings()
	var grp Group
	json.Unmarshal(g.call("POST", "/api/groups", `{"name":"`+goneMark+`","color":"blue"}`, "sA").Body.Bytes(), &grp)
	if w := g.call("DELETE", "/api/groups/"+grp.ID, "", "sA"); w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	c.mu.Lock()
	c.settings.InstanceName = goneMark
	if err := c.saveSettingsLocked(); err != nil {
		t.Fatal(err)
	}
	c.settings.InstanceName = ""
	if err := c.saveSettingsLocked(); err != nil {
		t.Fatal(err)
	}
	c.mu.Unlock()
	if left := leftIn(t, c.dataDir); len(left) != 0 {
		t.Errorf("removed text is still readable in: %v", left)
	}
	for _, f := range []string{"groups.json.bak", "settings.json.bak"} { // the second copy is still kept: it is what a damaged file is read from
		if _, err := os.Stat(filepath.Join(c.dataDir, f)); err != nil {
			t.Errorf("%s: %v", f, err)
		}
	}
}

// A model call that ends after its chat was deleted is not kept, and a late spending line does not bring a title back.
func TestNothingComesBackAfterTheDelete(t *testing.T) {
	c := &Controller{dataDir: t.TempDir(), chats: map[string]*Chat{"c1": {ID: "c1"}}}
	c.settings = defaultSettings()
	c.settings.KeepCalls = 10
	ctx, ids := withCaptureIDs(context.Background(), "c1")
	c.recordCapture(ctx, "n1", "Chat", InferenceSpec{Messages: []ChatMessage{{Role: "user", Content: goneMark}}}, &InferenceOutput{Text: "a"}, nil)
	if len(ids.list()) != 1 {
		t.Fatal("the capture of a live chat must be kept (or this test proves nothing)")
	}
	c.removeChat("c1")
	if len(c.captures.list) != 0 {
		t.Fatal("deleting the chat kept its captures")
	}
	c.recordCapture(ctx, "n1", "Chat", InferenceSpec{Messages: []ChatMessage{{Role: "user", Content: goneMark}}}, &InferenceOutput{Text: "late"}, nil)
	if len(c.captures.list) != 0 {
		t.Error("a call that ended after the chat was deleted was kept")
	}

	l := c.spendLedger()
	l.mu.Lock()
	l.addLocked(time.Now(), "claude", "t1", goneMark+" title", "Claude", 1, 10, 10, 0.1, adminID)
	l.saveLocked()
	l.mu.Unlock()
	c.spendDeleted("t1")
	l.mu.Lock()
	l.addLocked(time.Now(), "claude", "t1", goneMark+" title", "Claude", 1, 10, 10, 0.1, adminID) // the call that was under way
	l.saveLocked()
	l.mu.Unlock()
	if left := leftIn(t, c.dataDir); len(left) != 0 {
		t.Errorf("the title of a deleted task is still in: %v", left)
	}
}
