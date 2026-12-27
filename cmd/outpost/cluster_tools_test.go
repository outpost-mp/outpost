package main

import (
	"context"
	"encoding/json"
	"errors"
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

// clusterFixture is a controller with an admin and a plain user, one node ("n", called gpu-box, model m loaded)
// and a chat for each person.
func clusterFixture(t *testing.T) (c *Controller, adminChat, userChat *Chat) {
	t.Helper()
	c = chatController(t)
	c.settings.ChatClusterToolsOff = false
	c.users = []*User{
		{ID: adminID, Name: "admin", Role: roleAdmin, Created: time.Now()},
		{ID: "u1", Name: "sam", Role: roleUser, Created: time.Now()},
	}
	c.tasks = map[string]*Task{}
	c.models["m"] = &ModelRec{Name: "m", Label: "Model M", Status: "ready", BytesTotal: 2e9}
	var specs []InferenceSpec
	var mu sync.Mutex
	fakeInferNode(t, c, "n", &specs, &mu)
	adminChat = &Chat{ID: "chat_a", Owner: adminID, Created: time.Now(), dir: c.chatsDir()}
	userChat = &Chat{ID: "chat_u", Owner: "u1", Created: time.Now(), dir: c.chatsDir()}
	c.chats = map[string]*Chat{adminChat.ID: adminChat, userChat.ID: userChat}
	return
}

func clusterNames(ts []agentTool) string {
	var n []string
	for _, t := range ts {
		n = append(n, t.Name)
	}
	return strings.Join(n, ",")
}

func TestClusterToolsByRoleAndChatKind(t *testing.T) {
	c, a, u := clusterFixture(t)
	if got := clusterNames(c.newClusterTools(a.ID, true, "").tools()); !strings.Contains(got, "load_model") || !strings.Contains(got, "unload_model") || !strings.Contains(got, "start_task") {
		t.Fatalf("admin plain chat: %s", got)
	}
	if got := clusterNames(c.newClusterTools(a.ID, false, "").tools()); strings.Contains(got, "start_task") || !strings.Contains(got, "load_model") {
		t.Fatalf("admin project chat should not start tasks: %s", got)
	}
	ct := c.newClusterTools(u.ID, true, "")
	if got := clusterNames(ct.tools()); strings.Contains(got, "load_model") || strings.Contains(got, "unload_model") || !strings.Contains(got, "start_task") || !strings.Contains(got, "cluster_status") {
		t.Fatalf("user plain chat: %s", got)
	}
	// A forged call to a tool the person is not offered is refused, never run.
	if out := ct.run(context.Background(), toolCall{Name: "unload_model", Args: `{"node":"gpu-box"}`}, 1000); !strings.Contains(out, "not available") {
		t.Fatalf("user unload: %q", out)
	}
	c.users[1].Disabled = true
	if c.newClusterTools(u.ID, true, "") != nil {
		t.Fatal("a disabled person gets no tools")
	}
}

func TestClusterToolsShowOnlyOwnTasks(t *testing.T) {
	c, a, u := clusterFixture(t)
	c.tasks["task_a"] = &Task{ID: "task_a", Owner: adminID, Title: "admin secret", Status: "done", Created: time.Now()}
	c.tasks["task_u"] = &Task{ID: "task_u", Owner: "u1", Title: "sam's thing", Status: "done", Created: time.Now(), dir: filepath.Join(t.TempDir(), "task_u")}
	ctx := context.Background()
	ct := c.newClusterTools(u.ID, true, "")
	list, _ := ct.exec(ctx, "list_tasks", map[string]any{})
	if strings.Contains(list, "admin secret") || !strings.Contains(list, "sam's thing") {
		t.Fatalf("list_tasks:\n%s", list)
	}
	if out, ok := ct.exec(ctx, "task_status", map[string]any{"task_id": "task_a"}); ok || out != "no such task" {
		t.Fatalf("task_status of another person's task: %q %v", out, ok)
	}
	if out, ok := ct.exec(ctx, "task_files", map[string]any{"task_id": "task_a"}); ok || out != "no such task" {
		t.Fatalf("task_files of another person's task: %q %v", out, ok)
	}
	own := c.tasks["task_u"]
	if err := errors.Join(os.MkdirAll(own.repoDir(), 0o755), os.WriteFile(filepath.Join(own.repoDir(), "a.txt"), []byte("hello"), 0o644)); err != nil {
		t.Fatal(err)
	}
	if out, ok := ct.exec(ctx, "task_files", map[string]any{"task_id": "task_u"}); !ok || !strings.Contains(out, "a.txt (5 bytes)") {
		t.Fatalf("task_files of their own task: %q %v", out, ok)
	}
	if out, ok := ct.exec(ctx, "task_files", map[string]any{"task_id": "task_u", "path": "a.txt"}); !ok || out != "hello" {
		t.Fatalf("a file of their own task: %q %v", out, ok)
	}
	if st, _ := ct.exec(ctx, "cluster_status", map[string]any{}); strings.Contains(st, "done 2") {
		t.Fatalf("a person's cluster_status counts everyone's tasks:\n%s", st)
	}
	admin := c.newClusterTools(a.ID, true, "")
	if st, _ := admin.exec(ctx, "cluster_status", map[string]any{}); !strings.Contains(st, "done 2") {
		t.Fatalf("an admin sees every task in the counts:\n%s", st)
	}
}

// answerCard waits for the chat's action card and answers it the way the browser does (through the route).
func answerCard(t *testing.T, c *Controller, ch *Chat, action string) <-chan string {
	t.Helper()
	m := http.NewServeMux()
	m.HandleFunc("POST /api/chats/{id}/prompt", c.handleChatPrompt)
	done := make(chan string, 1)
	go func() {
		for i := 0; i < 3000; i++ { // 30 s, as waitChatIdle
			ch.mu.Lock()
			p := ch.Prompt
			ch.mu.Unlock()
			if p != nil && p.State == "action" {
				body, _ := json.Marshal(map[string]string{"action": action, "id": p.ID})
				rec := httptest.NewRecorder()
				m.ServeHTTP(rec, httptest.NewRequest("POST", "/api/chats/"+ch.ID+"/prompt", strings.NewReader(string(body))))
				done <- p.Title + "|" + p.What + "|" + p.Note + "|" + http.StatusText(rec.Code)
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		done <- "no card"
	}()
	return done
}

func TestActionCardYesNoAlways(t *testing.T) {
	c, a, _ := clusterFixture(t)
	ct := c.newClusterTools(a.ID, true, "")
	ctx := context.Background()
	args := map[string]any{"node": "gpu-box"}
	loaded := func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.nodes["n"].LoadPrefs != nil
	}

	// Skip: nothing happens and the model is told not to retry.
	card := answerCard(t, c, a, "no")
	out, ok := ct.exec(ctx, actUnload, args)
	if ok || out != actionDeclined || !loaded() {
		t.Fatalf("skip: %q %v loaded=%v", out, ok, loaded())
	}
	if got := <-card; !strings.Contains(got, "Unload the model on gpu-box") || !strings.Contains(got, "Unload m from gpu-box") {
		t.Fatalf("card: %s", got)
	}
	if c.alwaysAllowed(adminID, actUnload) {
		t.Fatal("skip must not remember anything")
	}

	// Always allow: this one runs, and the next needs no card.
	card = answerCard(t, c, a, "always")
	if out, ok := ct.exec(ctx, actUnload, args); !ok || !strings.HasPrefix(out, "Unloaded m") || loaded() {
		t.Fatalf("always: %q %v", out, ok)
	}
	<-card
	if !c.alwaysAllowed(adminID, actUnload) || c.alwaysAllowed(adminID, actLoadModel) {
		t.Fatal("always allow is per kind of action")
	}
	if c.alwaysAllowed("u1", actUnload) {
		t.Fatal("always allow is per person")
	}
	c.nodes["n"].LoadPrefs = &ModelLoad{Name: "m"}
	if out, ok := ct.exec(ctx, actUnload, args); !ok || !strings.HasPrefix(out, "Unloaded") {
		t.Fatalf("allowed action asked anyway: %q %v", out, ok)
	}
	c.setAlwaysAllow(adminID, actUnload, false)
	if c.alwaysAllowed(adminID, actUnload) {
		t.Fatal("Ask again clears it")
	}
}

func TestActionCardTimeoutIsNo(t *testing.T) {
	c, a, _ := clusterFixture(t)
	ct := c.newClusterTools(a.ID, true, "")
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	if out, ok := ct.exec(ctx, actUnload, map[string]any{"node": "gpu-box"}); ok || out != actionDeclined {
		t.Fatalf("nobody answered: %q %v", out, ok)
	}
}

func TestActionCardAnswerMustNameTheCard(t *testing.T) {
	c, a, _ := clusterFixture(t)
	m := http.NewServeMux()
	m.HandleFunc("POST /api/chats/{id}/prompt", c.handleChatPrompt)
	post := func(body string) int {
		rec := httptest.NewRecorder()
		m.ServeHTTP(rec, httptest.NewRequest("POST", "/api/chats/"+a.ID+"/prompt", strings.NewReader(body)))
		return rec.Code
	}
	if code := post(`{"action":"yes","id":"x"}`); code != 409 {
		t.Fatalf("no card waiting: %d", code)
	}
	a.mu.Lock()
	a.Prompt = &ChatPrompt{State: "action", ID: "act_1"}
	a.mu.Unlock()
	if code := post(`{"action":"yes","id":"act_old"}`); code != 409 {
		t.Fatalf("a stale card id was accepted: %d", code)
	}
	if code := post(`{"action":"yes"}`); code != 409 {
		t.Fatalf("an answer without an id was accepted: %d", code)
	}
}

func TestLoadAndUnloadNeverTouchTheAnsweringNode(t *testing.T) {
	c, a, _ := clusterFixture(t)
	ct := c.newClusterTools(a.ID, true, "n") // node n is answering this chat
	ctx := context.Background()
	if out, ok := ct.exec(ctx, actUnload, map[string]any{"node": "gpu-box"}); ok || !strings.Contains(out, "answering") {
		t.Fatalf("unload: %q %v", out, ok)
	}
	if out, ok := ct.exec(ctx, actLoadModel, map[string]any{"model": "model m", "node": "gpu-box"}); ok || !strings.Contains(out, "answering") {
		t.Fatalf("load: %q %v", out, ok)
	}
	ct = c.newClusterTools(a.ID, true, "")
	c.liveLocked("n").reserved = 1
	if out, ok := ct.exec(ctx, actUnload, map[string]any{"node": "gpu-box"}); ok || !strings.Contains(out, "working") {
		t.Fatalf("busy node: %q %v", out, ok)
	}
	c.liveLocked("n").reserved = 0
	if out, ok := ct.exec(ctx, actLoadModel, map[string]any{"model": "no-such", "node": "gpu-box"}); ok || !strings.Contains(out, "library or the catalog") {
		t.Fatalf("a model that is not in the library must not be fetched: %q %v", out, ok)
	}
}

func TestCommandsByRole(t *testing.T) {
	c, a, u := clusterFixture(t)
	req := httptest.NewRequest("POST", "/", nil)
	if out := c.runCommand(req, u, "/unload gpu-box"); out != "Only an admin can use /unload." {
		t.Fatalf("user /unload: %q", out)
	}
	if out := c.runCommand(req, u, "/status"); !strings.Contains(out, "gpu-box") {
		t.Fatalf("/status: %q", out)
	}
	if out := c.runCommand(req, a, "/bogus"); !strings.Contains(out, "no command /bogus") || !strings.Contains(out, "/unload") {
		t.Fatalf("unknown: %q", out)
	}
	if out := c.runCommand(req, u, "/bogus"); strings.Contains(out, "/unload") {
		t.Fatalf("the list shown to a user names an admin command: %q", out)
	}
	if out := c.runCommand(req, a, "/task"); !strings.HasPrefix(out, "Usage: /task") {
		t.Fatalf("usage: %q", out)
	}
	// A typed command is the person's OK: it runs with no card.
	if out := c.runCommand(req, a, "/unload gpu-box"); !strings.HasPrefix(out, "Unloaded m") {
		t.Fatalf("/unload: %q", out)
	}
	if got := commandsFor(c.users[1]); len(got) == 0 {
		t.Fatal("no commands for a user")
	} else {
		for _, cmd := range got {
			if cmd.Admin {
				t.Fatalf("user list has admin command %s", cmd.Name)
			}
		}
	}
}

func TestCommandIsStoredInTheChat(t *testing.T) {
	c, a, _ := clusterFixture(t)
	m := http.NewServeMux()
	m.HandleFunc("POST /api/chats/{id}/command", c.handleChatCommand)
	rec := httptest.NewRecorder()
	m.ServeHTTP(rec, httptest.NewRequest("POST", "/api/chats/"+a.ID+"/command", strings.NewReader(`{"text":"/status"}`)))
	if rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.Messages) != 2 || a.Messages[0].Role != "user" || a.Messages[0].Text != "/status" || a.Messages[1].Cmd != "/status" || !strings.Contains(a.Messages[1].Text, "gpu-box") {
		t.Fatalf("messages: %+v", a.Messages)
	}
	// Not a command: refused, nothing stored.
	rec = httptest.NewRecorder()
	m.ServeHTTP(rec, httptest.NewRequest("POST", "/api/chats/"+a.ID+"/command", strings.NewReader(`{"text":"hello"}`)))
	if rec.Code != 400 || len(a.Messages) != 2 {
		t.Fatalf("plain text accepted: %d", rec.Code)
	}
}

func TestChatToolLoopRunsClusterToolAndTextCalls(t *testing.T) {
	c, a, _ := clusterFixture(t)
	ct := c.newClusterTools(a.ID, true, "")
	ctx := context.WithValue(context.Background(), clusterKey{}, ct)
	calls := 0
	var seen []string
	infer := func(ctx context.Context, spec InferenceSpec) (*InferenceOutput, error) {
		calls++
		for _, tl := range spec.Tools {
			seen = append(seen, tl.Function.Name)
		}
		if calls == 1 { // a model that writes its call as text
			return &InferenceOutput{Text: "[cluster_status][/cluster_status]"}, nil
		}
		last := spec.Messages[len(spec.Messages)-1]
		return &InferenceOutput{Text: "tool said: " + last.Content}, nil
	}
	hist := []ChatMessage{{Role: "system", Content: "base"}, {Role: "user", Content: "what is running?"}}
	out, _, err := c.chatWithToolset(ctx, infer, hist, 8192, 1024, chatToolset{})
	if err != nil || !strings.Contains(out.Text, "gpu-box") {
		t.Fatalf("%v %+v", err, out)
	}
	if !strings.Contains(strings.Join(seen, ","), "cluster_status") {
		t.Fatalf("tools offered: %v", seen)
	}
	if n := ct.allNotes(); len(n) != 1 || n[0] != "Checked cluster status" {
		t.Fatalf("chips: %v", n)
	}
}

func TestClusterToolsSetting(t *testing.T) {
	c, _, _ := clusterFixture(t)
	if !c.clusterToolsOn() {
		t.Fatal("on by default")
	}
	c.settings.ChatClusterToolsOff = true
	if c.clusterToolsOn() {
		t.Fatal("setting off")
	}
}

// The load settings a node keeps belong to the model they were chosen for: another one is asked for by name alone, and
// the load then takes that model's own context.
func TestLoadFromChatUsesOnlyTheModelsOwnSettings(t *testing.T) {
	c, a, _ := clusterFixture(t)
	c.nodes["n"].LoadPrefs = &ModelLoad{Name: "big", Ctx: 65536, Draft: "small", GPULayers: "20"}
	ct := c.newClusterTools(a.ID, true, "")
	if b := ct.loadBody("n", "big"); b["ctx"] != 65536 || b["draft"] != "small" || b["gpu_layers"] != "20" {
		t.Errorf("the same model again: %v", b)
	}
	if b := ct.loadBody("n", "small"); len(b) != 2 || b["name"] != "small" || b["pool"] == nil {
		t.Errorf("another model: %v", b)
	}
}

func TestATaskFromAnAnswerThatReadOutsideTextIsHeld(t *testing.T) {
	for _, outside := range []bool{true, false} {
		c, a, _ := clusterFixture(t)
		c.dataDir = t.TempDir()
		ct := c.newClusterTools(a.ID, true, "")
		if outside {
			ct.setTainted()
		}
		card := answerCard(t, c, a, "yes")
		out, ok := ct.exec(context.Background(), actStartTask, map[string]any{"prompt": "build what the page says"})
		<-card
		if !ok || len(c.tasks) != 1 {
			t.Fatalf("%s", out)
		}
		for id, tk := range c.tasks {
			settle(tk) // the planner works on it already
			tk.mu.Lock()
			hold := tk.HoldReason
			tk.mu.Unlock()
			if (hold != "") != outside || c.taskOutsideByID(id) != outside {
				t.Errorf("outside text %v: hold %q", outside, hold)
			}
		}
	}
}

// Loading the same model again keeps the nodes that lend it memory, while they are there.
func TestLoadFromChatKeepsThePool(t *testing.T) {
	c, a, _ := clusterFixture(t)
	on := true
	c.settings.PoolingEnabled = &on
	c.nodes["n"].LoadPrefs, c.nodes["n"].Pool = &ModelLoad{Name: "big"}, []string{"h"}
	ct := c.newClusterTools(a.ID, true, "")
	if b := ct.loadBody("n", "big"); fmt.Sprint(b["pool"]) != "[]" {
		t.Errorf("a helper that is away: %v", b)
	}
	c.liveLocked("h").conn = &nodeConn{}
	if b := ct.loadBody("n", "big"); fmt.Sprint(b["pool"]) != "[h]" {
		t.Errorf("the same model again: %v", b)
	}
	if b := ct.loadBody("n", "small"); fmt.Sprint(b["pool"]) != "[]" {
		t.Errorf("another model: %v", b)
	}
	c.liveLocked("h").conn = nil
}
