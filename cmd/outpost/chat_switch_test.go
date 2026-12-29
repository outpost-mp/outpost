package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestClassifyNeed(t *testing.T) {
	user := func(s string) []ChatMessage {
		return []ChatMessage{{Role: "system", Content: "x"}, {Role: "user", Content: s}}
	}
	for text, want := range map[string]string{
		"why does this Go function leak a goroutine?": needCoding,
		"fix the bug in main.go":                      needCoding,
		"```py\nprint(1)\n```":                        needCoding,
		"write a haiku about autumn":                  needGeneral,
		"what is the capital of France":               needGeneral,
		"summarise this email for me":                 needGeneral,
		"Let me know what to pack for the class trip, my package returns Friday":  needGeneral,
		"Which import duties apply when I return a gift? There is one exception.": needGeneral,
		"write a class in Python for a queue":                                     needCoding,
		"what does this do?\nlet x = 5":                                           needCoding,
		"and this?\nclass Dog(Animal):\n  pass":                                   needCoding,
		"what is wrong here:\nimport os\n":                                        needCoding,
		"how do I free memory in C++ here":                                        needCoding,
	} {
		if got := classifyNeed(user(text)); got != want {
			t.Errorf("%q: %s, want %s", text, got, want)
		}
	}
	img := user("what is this?")
	img[1].Images = []string{"data:image/png;base64,AA=="}
	if classifyNeed(img) != needVision {
		t.Errorf("an image did not mean vision")
	}
	// Only the last user message counts for coding.
	hist := []ChatMessage{{Role: "user", Content: "fix main.go"}, {Role: "assistant", Content: "ok"}, {Role: "user", Content: "thanks, now a poem"}}
	if classifyNeed(hist) != needGeneral {
		t.Errorf("an old coding message still decided the need")
	}
}

// Only what was typed says what is needed: an attached letter with "function" in it made a cluster load a coding model. A
// program among the files still counts.
func TestClassifyNeedWithDocuments(t *testing.T) {
	ask := func(name string) string {
		hist := chatHistoryDocs([]ChatMsg{{ID: "a", Role: "user", Text: "Summarise this", Docs: []DocInfo{{Name: name, Kind: "text"}}}}, nil,
			func(DocInfo) string { return "The function of the board is to debug the script of the play." })
		return classifyNeed(hist)
	}
	if got := ask("minutes.docx"); got != needGeneral {
		t.Errorf("a letter: %s", got)
	}
	if got := ask("queue.py"); got != needCoding {
		t.Errorf("a program: %s", got)
	}
}

func ec(name, kind string, gbs int64, restorable bool) evictCand {
	return evictCand{Name: name, Kind: kind, Bytes: gbs * gb, Restorable: restorable}
}

func names(rm []evictCand) string {
	var s []string
	for _, r := range rm {
		s = append(s, r.Name)
	}
	return strings.Join(s, ",")
}

func TestPickEvictions(t *testing.T) {
	// Two coding and one general, room needed for a vision model: a coding one goes, not the general.
	cands := []evictCand{ec("code-big", needCoding, 18, false), ec("code-small", needCoding, 5, false), ec("general", needGeneral, 9, false)}
	rm, ok := pickEvictions(cands, 7*gb, 2*gb, 2)
	if !ok || len(rm) != 1 || rm[0].Name != "code-big" && rm[0].Name != "code-small" {
		t.Fatalf("got %v ok=%v", names(rm), ok)
	}
	// Nothing to do when it already fits.
	if rm, ok := pickEvictions(cands, 1*gb, 2*gb, 2); !ok || len(rm) != 0 {
		t.Errorf("fits already: %v %v", names(rm), ok)
	}
	// One of each type: nothing may be removed.
	one := []evictCand{ec("c", needCoding, 18, false), ec("g", needGeneral, 9, false), ec("v", needVision, 7, false)}
	if rm, ok := pickEvictions(one, 5*gb, 0, 2); ok || rm != nil {
		t.Errorf("removed the last of a type: %v", names(rm))
	}
	// Protected and unknown models are never removed, even as duplicates.
	prot := []evictCand{ec("a", needCoding, 10, false), ec("b", needCoding, 10, false), ec("u", "", 10, false)}
	prot[0].Protected, prot[1].Protected = true, true
	if _, ok := pickEvictions(prot, 5*gb, 0, 2); ok {
		t.Errorf("removed a protected model")
	}
	// Two removals are the most; three would be needed here.
	three := []evictCand{ec("a", needCoding, 4, false), ec("b", needCoding, 4, false), ec("c", needCoding, 4, false), ec("d", needCoding, 4, false)}
	if rm, ok := pickEvictions(three, 12*gb, 0, 2); ok {
		t.Errorf("took more than the limit: %v", names(rm))
	}
	if rm, ok := pickEvictions(three, 8*gb, 0, 2); !ok || len(rm) != 2 {
		t.Errorf("two removals should do: %v %v", names(rm), ok)
	}
	// Most models first, then copies the controller can restore, then the least recently used.
	mix := []evictCand{ec("code-a", needCoding, 5, false), ec("code-b", needCoding, 5, true), ec("gen-a", needGeneral, 5, true), ec("gen-b", needGeneral, 5, true), ec("gen-c", needGeneral, 5, true)}
	rm, _ = pickEvictions(mix, 5*gb, 0, 1)
	if names(rm) != "gen-a" {
		t.Errorf("most models first: %v", names(rm))
	}
	lru := []evictCand{ec("old", needCoding, 5, false), ec("new", needCoding, 5, false)}
	lru[0].Last, lru[1].Last = time.Now().Add(-48*time.Hour), time.Now().Add(-time.Hour)
	if rm, _ = pickEvictions(lru, 5*gb, 0, 1); names(rm) != "old" {
		t.Errorf("least recently used first: %v", names(rm))
	}
}

func switchCtl(h *Hello, loaded string) *Controller {
	c := loadOptsCtl(map[string]*Hello{"n": h})
	setHB(c, map[string]*Heartbeat{"n": {LoadedModel: loaded, InferenceRdy: true}})
	c.catShapes = fakeCatalogShapes()
	c.nodes["n"].ChatSwitch = bp(true)
	c.settings.Placement = placeAsk // these tests cover the prompts; placement_test.go covers automatic mode
	return c
}

func libModel(c *Controller, id string, direct bool) {
	ce := catalogEntry(id)
	m := modelFromCatalog(ce, "direct")
	if !direct {
		m.Storage = "controller"
	}
	m.Status, m.BytesTotal = "ready", ce.Bytes
	c.models[id] = m
}

func bigCPU() *Hello {
	return &Hello{OS: "linux", Arch: "amd64", MemBWGBs: 60, RAMBytes: 128 * tgb, ModelsFreeBytes: 500 * tgb}
}

func TestPlanChatLoad(t *testing.T) {
	// A coding model is wanted, the node has none: download the best fit.
	c := switchCtl(bigCPU(), "")
	p, why := c.planChatLoadWith(needCoding, false)
	if p == nil || !p.Download || len(p.Removals) != 0 || p.Node != "n" {
		t.Fatalf("download plan: %+v (%s)", p, why)
	}
	// Not allowed on the node: no plan, with a reason.
	c.nodes["n"].ChatSwitch = bp(false)
	if p, why := c.planChatLoadWith(needCoding, false); p != nil || why == "" {
		t.Errorf("planned on a node that did not opt in: %+v", p)
	}
	c.nodes["n"].ChatSwitch = bp(true)
	// A coding model already on the disk is used, with no download.
	id := "qwen2.5-coder-7b-q4km"
	libModel(c, id, true)
	c.nodes["n"].Hello.Models = []ModelInfo{{Name: id, Bytes: catalogEntry(id).Bytes}}
	if p, _ := c.planChatLoadWith(needCoding, false); p == nil || p.Download || p.Model != id {
		t.Errorf("on-disk plan: %+v", p)
	}
	// Busy nodes and nodes chat switched a moment ago are left alone.
	setReserved(c, map[string]int{"n": 1})
	if p, _ := c.planChatLoadWith(needCoding, false); p != nil {
		t.Errorf("planned on a busy node")
	}
	clearReserved(c)
	c.peekLiveLocked("n").hb.LoadedModel = "something"
	c.chatSw.noteSwitch("n")
	if p, _ := c.planChatLoadWith(needCoding, false); p != nil {
		t.Errorf("planned inside the cooldown")
	}
}

func TestPlanChatLoadMakesRoomByType(t *testing.T) {
	var vis *CatalogEntry
	cat := catalogNow()
	for i := range cat {
		if cat[i].MMProj != "" && (vis == nil || cat[i].Bytes < vis.Bytes) {
			vis = &cat[i]
		}
	}
	if vis == nil {
		t.Skip("no vision model in the catalog")
	}
	h := bigCPU()
	h.ModelsFreeBytes = uint64(vis.Bytes - 1<<20) // just too little
	c := switchCtl(h, "")
	var on []ModelInfo
	for _, id := range []string{"qwen2.5-coder-3b-q4km", "qwen2.5-coder-7b-q4km"} {
		libModel(c, id, false)
		on = append(on, ModelInfo{Name: id, Bytes: catalogEntry(id).Bytes})
	}
	general := ""
	for _, e := range cat {
		if !e.Coding && e.MMProj == "" {
			general = e.ID
			break
		}
	}
	if general != "" {
		libModel(c, general, false)
		on = append(on, ModelInfo{Name: general, Bytes: catalogEntry(general).Bytes})
	}
	c.nodes["n"].Hello.Models = on
	p, why := c.planChatLoadWith(needVision, false)
	if p == nil || p.Model == "" || !p.Download {
		t.Fatalf("no plan: %s", why)
	}
	if len(p.Removals) == 0 {
		t.Errorf("expected a removal to make room: %+v", p)
	}
	for _, r := range p.Removals {
		if r.Name == general {
			t.Errorf("removed the only general model: %v", names(p.Removals))
		}
		if r.Kind != needCoding {
			t.Errorf("removed a %s model", r.Kind)
		}
	}
	// A recently used model is protected.
	for _, m := range on {
		c.chatSw.touch("n", m.Name)
	}
	p, _ = c.planChatLoadWith(needVision, false)
	if p != nil && len(p.Removals) > 0 {
		t.Errorf("removed a model used a moment ago: %v", names(p.Removals))
	}
}

func TestAskChatTimersAndAnswers(t *testing.T) {
	c := &Controller{chats: map[string]*Chat{}}
	c.chats["c1"] = &Chat{ID: "c1"}
	ctx := context.Background()
	// Nobody answers: a plain download goes ahead, anything else falls back.
	if got := c.askChat(ctx, "c1", &ChatPrompt{AutoGo: true}, 20*time.Millisecond); got != "go" {
		t.Errorf("download-only timeout: %s", got)
	}
	if got := c.askChat(ctx, "c1", &ChatPrompt{AutoGo: false}, 20*time.Millisecond); got != "loaded" {
		t.Errorf("removal timeout: %s", got)
	}
	if c.chats["c1"].Prompt == nil {
		t.Errorf("the prompt was not shown")
	}
	// An answer from the page ends the wait.
	m := http.NewServeMux()
	m.HandleFunc("POST /api/chats/{id}/prompt", c.handleChatPrompt)
	done := make(chan string)
	go func() { done <- c.askChat(ctx, "c1", &ChatPrompt{}, time.Minute) }() // long: only the page's answer may end it
	waitChatQuestion(t, c, "c1")
	post := func(body string) int {
		rec := httptest.NewRecorder()
		m.ServeHTTP(rec, httptest.NewRequest("POST", "/api/chats/c1/prompt", strings.NewReader(body)))
		return rec.Code
	}
	if post(`{"action":"bogus"}`) != 400 {
		t.Errorf("a bad action was accepted")
	}
	if post(`{"action":"cancel"}`) != 200 {
		t.Errorf("cancel refused")
	}
	if got := <-done; got != "cancel" {
		t.Errorf("answer: %s", got)
	}
	if post(`{"action":"go"}`) != 409 {
		t.Errorf("an answer with no open prompt was accepted")
	}
	// Stopping the chat ends the wait.
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if got := c.askChat(cctx, "c1", &ChatPrompt{}, time.Minute); got != "ctx" {
		t.Errorf("stopped: %s", got)
	}
}

// With removals in the plan nobody answering means "use what is loaded": nothing is
// removed or downloaded, and the answer says why.
func TestChatSwitchFallsBackWhenNobodyAnswers(t *testing.T) {
	var vis *CatalogEntry
	cat := catalogNow()
	for i := range cat {
		if cat[i].MMProj != "" && (vis == nil || cat[i].Bytes < vis.Bytes) {
			vis = &cat[i]
		}
	}
	h := bigCPU()
	h.ModelsFreeBytes = uint64(vis.Bytes - 1<<20)
	c := switchCtl(h, "")
	c.chats = map[string]*Chat{"c1": {ID: "c1"}}
	var on []ModelInfo
	for _, id := range []string{"qwen2.5-coder-3b-q4km", "qwen2.5-coder-7b-q4km"} {
		libModel(c, id, false)
		on = append(on, ModelInfo{Name: id, Bytes: catalogEntry(id).Bytes})
	}
	c.nodes["n"].Hello.Models = on
	old := chatAskOther
	chatAskOther = 30 * time.Millisecond
	defer func() { chatAskOther = old }()
	hist := []ChatMessage{{Role: "system"}, {Role: "user", Content: "what is in this picture?", Images: []string{"data:image/png;base64,AA=="}}}
	need, note, abort := c.chatSwitch(context.Background(), "c1", "auto", hist)
	if need != needVision || abort != nil || !strings.Contains(note, "needs your OK") {
		t.Fatalf("need %s abort %v note %q", need, abort, note)
	}
	if c.chats["c1"].Prompt != nil {
		t.Errorf("the prompt stayed up")
	}
	// A pinned node never switches.
	if need, note, _ := c.chatSwitch(context.Background(), "c1", "n", hist); need != "" || note != "" {
		t.Errorf("pinned node switched: %q %q", need, note)
	}
	// The override from the "chosen for" menu wins over the rules.
	c.chats["c1"].needOverride = needGeneral
	if need, _, _ := c.chatSwitch(context.Background(), "c1", "auto", hist); need != needGeneral {
		t.Errorf("override ignored: %s", need)
	}
}

// A node that has not opted in is offered "Allow": answering allow_node turns chat switching on for that node
// only; nobody answering keeps the loaded model and changes nothing.
func TestChatSwitchAllowPrompt(t *testing.T) {
	c := switchCtl(bigCPU(), "")
	c.dataDir = t.TempDir() // setChatSwitch saves the node list
	c.nodes["n"].ChatSwitch = bp(false)
	c.chats = map[string]*Chat{"c1": {ID: "c1"}}
	old := chatAskOther
	chatAskOther = 40 * time.Millisecond
	defer func() { chatAskOther = old }()
	hist := []ChatMessage{{Role: "system"}, {Role: "user", Content: "what is in this picture?", Images: []string{"data:image/png;base64,AA=="}}}
	need, note, abort := c.chatSwitch(context.Background(), "c1", "auto", hist)
	if need != needVision || abort != nil || !strings.Contains(note, "may not load one yet") {
		t.Fatalf("need %s abort %v note %q", need, abort, note)
	}
	if c.nodes["n"].chatSwitchOn() {
		t.Fatal("switching turned on without an answer")
	}
	// Answering allow_node applies to the node in the offer.
	offer, _ := c.planChatLoadWith(needVision, true)
	if offer == nil {
		t.Fatal("no offer")
	}
	chatAskOther = time.Minute // long: only the answer below may end the wait
	done := make(chan string)
	go func() { done <- c.askAllow(context.Background(), "c1", needVision, offer) }()
	waitChatQuestion(t, c, "c1")
	ch := c.chats["c1"]
	ch.mu.Lock()
	p := ch.Prompt
	ch.mu.Unlock()
	if p == nil || p.State != "allow" || p.NodeName == "" {
		t.Fatalf("prompt: %+v", p)
	}
	c.chatSw.mu.Lock()
	reply := c.chatSw.prompts["c1"].ans
	c.chatSw.mu.Unlock()
	reply <- "allow_node"
	got := <-done
	c.mu.Lock()
	on := c.nodes["n"].chatSwitchOn()
	c.mu.Unlock()
	if got != "allow_node" || !on {
		t.Fatalf("answer %s, switch %v", got, on)
	}
}

func bp(b bool) *bool { return &b }

// Node settings that were never saved are on; explicit values are kept.
func TestNodeSettingDefaultsOn(t *testing.T) {
	var n NodeRec
	if !n.chatSwitchOn() || !n.taskModelsOn() || !n.yieldOn() {
		t.Fatal("unset settings should default to on")
	}
	var old NodeRec
	if err := json.Unmarshal([]byte(`{"id":"x","name":"x"}`), &old); err != nil {
		t.Fatal(err)
	}
	if !old.chatSwitchOn() || !old.taskModelsOn() || !old.yieldOn() {
		t.Fatal("a node saved without the settings should default to on")
	}
	n = NodeRec{ChatSwitch: bp(false), TaskModels: bp(false), YieldGPU: bp(false)}
	b, _ := json.Marshal(n)
	var back NodeRec
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if back.chatSwitchOn() || back.taskModelsOn() || back.yieldOn() {
		t.Fatalf("explicit off lost in a save/load round trip: %s", b)
	}
}

// A plain account's chat never turns switching on for a node and never removes models to make room:
// both change the cluster for everyone, so they are an admin's to decide.
func TestChatSwitchPlainUserCannotAllowOrRemove(t *testing.T) {
	hist := []ChatMessage{{Role: "system"}, {Role: "user", Content: "what is in this picture?", Images: []string{"data:image/png;base64,AA=="}}}
	plain := []*User{{ID: adminID, Role: roleAdmin}, {ID: "u1", Name: "kim", Role: roleUser}}

	// No node has opted in: no "Allow" card, and the node stays as it was.
	c := switchCtl(bigCPU(), "")
	c.dataDir = t.TempDir()
	c.users = plain
	c.nodes["n"].ChatSwitch = bp(false)
	c.chats = map[string]*Chat{"c1": {ID: "c1", Owner: "u1"}}
	need, note, abort := c.chatSwitch(context.Background(), "c1", "auto", hist)
	if need != needVision || abort != nil || !strings.Contains(note, "an admin can turn that on") {
		t.Fatalf("need %s abort %v note %q", need, abort, note)
	}
	if c.chats["c1"].Prompt != nil || c.nodes["n"].chatSwitchOn() {
		t.Fatal("a plain account was offered, or got, a node setting")
	}

	// The node has opted in, but the only plan removes models: refused without a card.
	var vis *CatalogEntry
	cat := catalogNow()
	for i := range cat {
		if cat[i].MMProj != "" && (vis == nil || cat[i].Bytes < vis.Bytes) {
			vis = &cat[i]
		}
	}
	h := bigCPU()
	h.ModelsFreeBytes = uint64(vis.Bytes - 1<<20)
	c = switchCtl(h, "")
	c.users = plain
	c.chats = map[string]*Chat{"c1": {ID: "c1", Owner: "u1"}}
	var on []ModelInfo
	for _, id := range []string{"qwen2.5-coder-3b-q4km", "qwen2.5-coder-7b-q4km"} {
		libModel(c, id, false)
		on = append(on, ModelInfo{Name: id, Bytes: catalogEntry(id).Bytes})
	}
	c.nodes["n"].Hello.Models = on
	removed := false
	c.loadStub = func(ctx context.Context, p *chatLoadPlan) error { removed = true; return nil }
	need, note, abort = c.chatSwitch(context.Background(), "c1", "auto", hist)
	if need != needVision || abort != nil || !strings.Contains(note, "only an admin's chat may do") {
		t.Fatalf("need %s abort %v note %q", need, abort, note)
	}
	if removed || c.chats["c1"].Prompt != nil {
		t.Fatal("a plain account's chat went on to remove models")
	}
}

func TestChatPromptAllowIsAdminOnly(t *testing.T) {
	c := switchCtl(bigCPU(), "")
	c.chats = map[string]*Chat{"c1": {ID: "c1", Owner: "u1"}}
	ans := make(chan string, 1)
	c.chatSw.prompts = map[string]openCard{"c1": {"card1", ans}}
	for _, tc := range []struct {
		role string
		want int
	}{{roleUser, 403}, {roleAdmin, 200}} {
		r := httptest.NewRequest("POST", "/api/chats/c1/prompt", strings.NewReader(`{"action":"allow_all","id":"card1"}`))
		r.SetPathValue("id", "c1")
		c.withUser(r, &User{ID: "u1", Role: tc.role})
		w := httptest.NewRecorder()
		c.handleChatPrompt(w, r)
		if w.Code != tc.want {
			t.Fatalf("%s: got %d, want %d", tc.role, w.Code, tc.want)
		}
	}
	if len(ans) != 1 {
		t.Fatal("only the admin's answer should have been delivered")
	}
}

// waitChatQuestion waits until a chat's question is waiting for its answer, and fails the test
// when it never appears (30 s, as waitChatIdle: the race job on a busy runner stalls for seconds).
func waitChatQuestion(t *testing.T, c *Controller, id string) {
	t.Helper()
	for i := 0; i < 3000; i++ {
		c.chatSw.mu.Lock()
		_, ok := c.chatSw.prompts[id]
		c.chatSw.mu.Unlock()
		if ok {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("chat %s never asked its question", id)
}

const (
	generalModel = "gemma-4-26b-a4b-q4km"
	coderModel   = "qwen2.5-coder-7b-q4km"
)

// needRig is a cluster of two: gpu-box with the bigger general model, and coder-box with loaded ("" for none).
func needRig(t *testing.T, loaded string) (c *Controller, say func(id, text string) (string, ChatMsg)) {
	c = chatController(t)
	c.nodes["n2"] = &NodeRec{ID: "n2", Name: "coder-box"}
	c.lives = hbLives(map[string]*Heartbeat{"n": {LoadedModel: generalModel, InferenceRdy: true}, "n2": {LoadedModel: loaded, InferenceRdy: loaded != ""}})
	libModel(c, generalModel, false)
	libModel(c, coderModel, false)
	specs, mu := &[]InferenceSpec{}, &sync.Mutex{}
	fakeInferNode(t, c, "n", specs, mu)
	fakeInferNode(t, c, "n2", specs, mu)
	m := chatMux(c)
	return c, func(id, text string) (string, ChatMsg) {
		t.Helper()
		body, n := `{"text":"`+text+`"}`, 2
		if id == "" {
			var made struct{ ID string }
			json.Unmarshal(chatDo(m, "POST", "/api/chats", body).Body.Bytes(), &made)
			id = made.ID
		} else {
			n += len(c.getChat(id).Messages)
			if r := chatDo(m, "POST", "/api/chats/"+id+"/messages", body); r.Code != 200 {
				t.Fatalf("%d %s", r.Code, r.Body)
			}
		}
		ch := c.getChat(id)
		waitChatIdle(t, ch, n)
		return id, ch.msgCopy(n - 1)
	}
}

// A message that needs a coding model goes to the node that has one, not to the biggest model or the chat's last node.
func TestCodingMessageGoesToTheCodingModel(t *testing.T) {
	c, say := needRig(t, coderModel)
	if _, m := say("", "fix this bug in main.go"); m.Node != "coder-box" || m.Need != needCoding {
		t.Errorf("a new chat: need %q answered on %q (%s)", m.Need, m.Node, m.Error)
	}
	id, m := say("", "hello")
	if m.Node != "gpu-box" {
		t.Fatalf("a general message: %q (%s)", m.Node, m.Error)
	}
	if _, m = say(id, "fix this bug in main.go"); m.Node != "coder-box" {
		t.Errorf("a follow-up: need %q answered on %q", m.Need, m.Node)
	}
	// Without a coding model anywhere, the other one answers.
	c.settings.Placement = placeLoaded
	c.mu.Lock()
	c.liveLocked("n2").hb = &Heartbeat{LoadedModel: generalModel, InferenceRdy: true}
	c.liveLocked("n").hb = &Heartbeat{LoadedModel: generalModel, InferenceRdy: true}
	c.mu.Unlock()
	if _, m = say(id, "fix this bug in main.go"); m.Error != "" || m.Text == "" {
		t.Errorf("no coding model: %+v", m)
	}
}

// A model that Auto loads for a message is the one that answers it.
func TestModelLoadedForAMessageAnswersIt(t *testing.T) {
	c, say := needRig(t, "")
	c.nodes["n"].ChatSwitch = bp(false)
	c.nodes["n2"].ChatSwitch, c.nodes["n2"].Hello = bp(true), bigCPU()
	c.nodes["n2"].Hello.Models = []ModelInfo{{Name: coderModel, Bytes: catalogEntry(coderModel).Bytes}}
	c.loadStub = func(_ context.Context, p *chatLoadPlan) error {
		c.mu.Lock()
		c.liveLocked(p.Node).hb = &Heartbeat{LoadedModel: p.Model, InferenceRdy: true}
		c.mu.Unlock()
		return nil
	}
	id, _ := say("", "hello")
	if _, m := say(id, "fix this bug in main.go"); m.Node != "coder-box" || !strings.HasPrefix(m.Note, "Loaded ") {
		t.Errorf("answered on %q, note %q", m.Node, m.Note)
	}
}

func TestNodeForANeed(t *testing.T) {
	old := chatAffinityWait
	defer func() { chatAffinityWait = old }()
	c, _ := needRig(t, coderModel)
	ch := &Chat{ID: "c1"}
	c.chats["c1"] = ch
	ctx := context.WithValue(t.Context(), chatNeedKey{}, needCoding)
	get := func(pref string, want func(string) bool) string {
		t.Helper()
		id, err := c.acquireChatNode(ctx, "c1", pref, want, nil, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}

	// The coding model is busy for good: after one short wait the other node answers, also when the chat was last there.
	chatAffinityWait = 1500 * time.Millisecond
	c.noteChatNode("c1", "n2", coderModel, 5000)
	first := get("auto", nil)
	start := time.Now()
	second := get("auto", nil)
	if took := time.Since(start); first != "n2" || second != "n" || took < time.Second || took > testPatience {
		t.Errorf("%s, then %s after %s", first, second, took)
	}
	c.releaseNode(second)

	// It is given up: the message that waits gets it, though the other node was free all along.
	chatAffinityWait = time.Hour
	c.noteChatNode("c1", "n", generalModel, 5000) // the chat was there last
	got := make(chan string)
	go func() { id, _ := c.acquireChatNode(ctx, "c1", "auto", nil, nil, time.Second); got <- id }()
	time.Sleep(50 * time.Millisecond)
	c.releaseNode(first)
	if id := <-got; id != "n2" {
		t.Errorf("waited, and got %s", id)
	}

	// Another idle node with a coding model: no wait at all when this chat has nothing to gain from its last node.
	c.mu.Lock()
	c.liveLocked("n").hb = &Heartbeat{LoadedModel: coderModel, InferenceRdy: true}
	c.mu.Unlock()
	c.noteChatNode("c1", "n2", coderModel, 100)
	if id := get("auto", nil); id != "n" {
		t.Errorf("got %s", id)
	}
	c.releaseNode("n")
	c.releaseNode("n2")

	// The node that has dropped out is not asked again, and a pinned node or a role's fallback is respected.
	if id := get("auto", func(id string) bool { return id != "n2" }); id != "n" {
		t.Errorf("a node that was ruled out: %s", id)
	}
	c.releaseNode("n")
	c.mu.Lock()
	c.liveLocked("n").hb = &Heartbeat{LoadedModel: generalModel, InferenceRdy: true}
	c.liveLocked("n2").hb = &Heartbeat{LoadedModel: generalModel, InferenceRdy: true}
	c.settings.Roles = []RoleCfg{{Role: roleCoding, Model: coderModel, Fallbacks: []string{generalModel}}}
	c.mu.Unlock()
	c.noteChatNode("c1", "n2", generalModel, 100)
	if id := get("auto", nil); id != "n2" {
		t.Errorf("the role's fallback on the chat's own node: %s", id)
	}
	c.releaseNode("n2")
	if id := get("n", nil); id != "n" {
		t.Errorf("pinned: %s", id)
	}
	c.releaseNode("n")
}

// A model the catalog does not know counts as a coding model only until a better choice is there: it does not draw coding
// messages away from a bigger general model, unless a person chose it for coding.
func TestUnknownModelDoesNotDrawCodingMessages(t *testing.T) {
	c, say := needRig(t, "my-tiny")
	c.models["my-tiny"] = &ModelRec{Name: "my-tiny", Status: "ready", BytesTotal: 1 << 20}
	if _, m := say("", "write a script for a short film"); m.Need != needCoding || m.Node != "gpu-box" {
		t.Errorf("need %q answered on %q (%s)", m.Need, m.Node, m.Error)
	}
	for _, r := range []RoleCfg{{Role: roleCoding, Model: "my-tiny"}, {Role: roleCoding, Model: "gone", Fallbacks: []string{"my-tiny"}}} {
		c.mu.Lock()
		c.settings.Roles = []RoleCfg{r}
		c.mu.Unlock()
		if _, m := say("", "fix this bug in main.go"); m.Node != "coder-box" {
			t.Errorf("chosen for coding (%+v), and answered on %q", r, m.Node)
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.pickedForNeedLocked(RoleCfg{Role: roleCoding, Model: "nomic-embed-text"}, needCoding, "nomic-embed-text") {
		t.Error("an embedding model was picked")
	}
}
