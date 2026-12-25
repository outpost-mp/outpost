package main

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// slowChat is a controller with the cluster tools and skills on whose node reads prompts at tps tokens a second (0:
// not measured), and a function that sends a message (chat "" starts one) and returns the first request it made.
func slowChat(t *testing.T, tps float64) (*Controller, func(chat, text string) (string, InferenceSpec)) {
	c := chatController(t)
	c.settings.ChatClusterToolsOff, c.settings.ChatSkillsOff = false, false
	c.nodes["n"].LoadPrefs.Ctx = 16384
	if tps > 0 {
		c.nodes["n"].ReadTPS = map[string]float64{"m": tps}
	}
	var specs []InferenceSpec
	var mu sync.Mutex
	fakeInferNode(t, c, "n", &specs, &mu)
	m := mux2(c)
	return c, func(chat, text string) (string, InferenceSpec) {
		t.Helper()
		mu.Lock()
		specs = nil
		mu.Unlock()
		path, n := "/api/chats", 2
		if chat != "" {
			path = "/api/chats/" + chat + "/messages"
			ch := c.getChat(chat)
			ch.mu.Lock()
			n = len(ch.Messages) + 2
			ch.mu.Unlock()
		}
		body, _ := json.Marshal(map[string]string{"text": text})
		rec := httptest.NewRecorder()
		m.ServeHTTP(rec, httptest.NewRequest("POST", path, strings.NewReader(string(body))))
		if rec.Code != 200 {
			t.Fatalf("send: %d %s", rec.Code, rec.Body)
		}
		if chat == "" {
			var made struct{ ID string }
			json.Unmarshal(rec.Body.Bytes(), &made)
			chat = made.ID
		}
		waitChatIdle(t, c.getChat(chat), n)
		mu.Lock()
		defer mu.Unlock()
		if len(specs) == 0 {
			t.Fatal("no request reached the node")
		}
		return chat, specs[0]
	}
}

func specToolNames(t *testing.T, s InferenceSpec) []string {
	t.Helper()
	b, _ := json.Marshal(s.Tools)
	var defs []struct {
		Function struct{ Name string }
	}
	if err := json.Unmarshal(b, &defs); err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, d := range defs {
		out = append(out, d.Function.Name)
	}
	return out
}

func specChars(s InferenceSpec) int {
	b, _ := json.Marshal(s.Tools)
	return len(b) + chatChars(s.Messages)
}

func TestSlowNodeGetsAShortPrompt(t *testing.T) {
	_, fast := slowChat(t, 0) // not measured: everything, as before
	_, full := fast("", "What is two plus two?")
	_, slow := slowChat(t, 18)
	id, short := slow("", "What is two plus two?")
	if names := specToolNames(t, full); !slices.Contains(names, "cluster_status") || !slices.Contains(names, toolUseSkill) || slices.Contains(names, toolMoreTools) {
		t.Fatalf("a node that was not measured is offered %v", names)
	}
	if names := specToolNames(t, short); !slices.Equal(names, []string{toolMoreTools}) {
		t.Fatalf("a slow node is offered %v", names)
	}
	if a, b := specChars(short), specChars(full); a*4 > b {
		t.Errorf("the short prompt is %d characters against %d", a, b)
	}
	if last := short.Messages[len(short.Messages)-1].Content; last != "What is two plus two?" {
		t.Errorf("the message went out as %q", last)
	}
	// The next message continues the same prompt, or the node would read it all again.
	_, next := slow(id, "And three plus three?")
	if next.Messages[0].Content != short.Messages[0].Content || !slices.Equal(specToolNames(t, next), specToolNames(t, short)) {
		t.Error("the start of the prompt changed on the second message")
	}
	// A message about the cluster gets its tools, and they stay for the rest of the chat.
	_, about := slow(id, "Which models are loaded on my nodes?")
	_, after := slow(id, "Thanks, and four plus four?")
	for _, s := range []InferenceSpec{about, after} {
		if names := specToolNames(t, s); !slices.Contains(names, actLoadModel) || !strings.Contains(s.Messages[0].Content, "You can look at the cluster") {
			t.Errorf("offered %v", names)
		}
	}
}

func TestHoldBackByWhatWasTyped(t *testing.T) {
	c, _ := slowChat(t, 18)
	c.nodes["n"].Name = "attic-box"
	for _, tc := range []struct {
		text            string
		cluster, skills bool // offered
	}{
		{"What is two plus two?", false, false},
		{"Say hi", false, false},
		{"Can you help me name my cat?", false, false},
		{"Name three rivers in France", false, false},
		{"Was ist die Hauptstadt von Peru?", false, false},
		{"is node02 busy?", true, false},
		{"what is attic-box doing", true, false},
		{"unload it please", true, false},
		{"how is my task going", true, false},
		{"What are my machines doing right now?", true, false},
		{"which computer is free", true, false},
		{"How does a washing machine work?", false, false},
		{"I passed my machine learning exam", false, false},
		{"translate good morning into French", false, true},
		{"make a skill from this", false, true},
	} {
		ct := c.newClusterTools("", true, "n")
		ct.skills = c.newSkillTools(ct.uid, tc.text)
		ct.holdBack(tc.text)
		if ct.held == tc.cluster || ct.skills.held == tc.skills {
			t.Errorf("%q: cluster tools offered %v, skills offered %v", tc.text, !ct.held, !ct.skills.held)
		}
		if n := strings.Count(ct.skills.front(), "\n- "); tc.skills && n != slowSkillList {
			t.Errorf("%q: %d skills listed", tc.text, n)
		}
	}
}

// more_tools brings everything back that a chat on a faster node has, with the rules for it.
func TestMoreToolsBringsBackWhatWasHeld(t *testing.T) {
	c, send := slowChat(t, 18)
	id, _ := send("", "Say hi")
	all := c.newClusterTools(id, true, "n")
	all.skills = c.newSkillTools(all.uid, "Say hi")
	ct := c.newClusterTools(id, true, "n")
	ct.skills = c.newSkillTools(ct.uid, "Say hi")
	ct.holdBack("Say hi")
	if !ct.has("cluster_status") || !ct.has(toolUseSkill) {
		t.Error("a held-back tool the model calls by name is refused")
	}
	var call toolCall
	call.Name, call.Args = toolMoreTools, "{}"
	text := ct.run(t.Context(), call, 300)
	if !strings.Contains(text, "load_model") || !strings.Contains(text, "[Skills that match") {
		t.Errorf("more_tools said %q", text)
	}
	var got, want []string
	if !ct.takeOpened() || ct.takeOpened() {
		t.Error("the tools must join one request, once")
	}
	for _, d := range ct.tools() {
		got = append(got, d.Name)
	}
	for _, d := range all.tools() {
		want = append(want, d.Name)
	}
	if !slices.Equal(got, want) || ct.system() != all.system() {
		t.Errorf("brought %v, want %v", got, want)
	}
	if ct.holding() || !strings.Contains(ct.openMore(), "already") {
		t.Error("still holding tools back")
	}
	if _, s := send(id, "Say hi again"); !slices.Contains(specToolNames(t, s), "cluster_status") {
		t.Error("the tools were held back again on the next message")
	}
}

func TestReadSpeedIsKeptPerModel(t *testing.T) {
	c := chatController(t)
	call := func(model string, tps float64, prompt, cached int) {
		c.recordCallSpeed("n", &InferenceOutput{Model: model, PromptTPS: tps, PromptTokens: prompt, CachedTokens: cached}, time.Time{})
	}
	call("m", 5, 4000, 3900) // too few new tokens to tell
	if c.slowReader("n", "m") || len(c.nodes["n"].ReadTPS) != 0 {
		t.Fatal("a short read was taken for the node's speed")
	}
	call("m", 20, 4000, 0)
	call("quick", 400, 4000, 0)
	if !c.slowReader("n", "m") || c.slowReader("n", "quick") || c.slowReader("n", "other") || c.slowReader("gone", "m") {
		t.Fatalf("speeds %v", c.nodes["n"].ReadTPS)
	}
	call("m", 30, 4000, 0)
	if v := c.nodes["n"].ReadTPS["m"]; v != 23 {
		t.Errorf("averaged to %v", v)
	}
	for i := range 40 {
		call("m"+strings.Repeat("x", i+1), 20, 4000, 0)
	}
	if n := len(c.nodes["n"].ReadTPS); n > maxReadSpeeds {
		t.Errorf("%d speeds kept", n)
	}

	// A chat keeps its first answer about a node, so its prompt start does not change when the speed moves.
	c.chats["c1"] = &Chat{ID: "c1"}
	c.nodes["n"].ReadTPS = map[string]float64{"m": 99}
	first := c.chatSlowOn("c1", "n", "m")
	c.nodes["n"].ReadTPS = map[string]float64{"m": 101}
	if !first || !c.chatSlowOn("c1", "n", "m") || c.chatSlowOn("c1", "n", "quick") {
		t.Error("the decision for a chat did not hold")
	}
}

// Writing speed: a word or two after a long think was recorded at 173 tokens a second on a node that writes 4.4.
func TestWritingSpeedCountsThinkingAndSkipsShortAnswers(t *testing.T) {
	think := `{"choices":[{"delta":{"reasoning_content":"hm "}}]}`
	word := `{"choices":[{"delta":{"content":"Four"},"finish_reason":"stop"}]}`
	run := func(chunks ...string) float64 {
		out, e, _, _, _ := readStream(t, chatStreamOpts{}, chunks...)
		if e != nil {
			t.Fatal(e)
		}
		return out.TokensPerSec
	}
	if v := run(think, word, `{"choices":[],"usage":{"prompt_tokens":900,"completion_tokens":45},"timings":{"cache_n":0,"prompt_n":900,"prompt_per_second":18,"predicted_n":45,"predicted_ms":10000}}`); v != 4.4 {
		t.Errorf("44 steps in 10 s is %v tok/s", v)
	}
	if v := run(word, `{"choices":[],"usage":{"prompt_tokens":900,"completion_tokens":2},"timings":{"predicted_n":2,"predicted_ms":0.01}}`); v != 0 {
		t.Errorf("one word gave a speed of %v", v)
	}
	if v := run(word, `{"choices":[],"usage":{"prompt_tokens":900,"completion_tokens":2}}`); v != 0 {
		t.Errorf("one word without timings gave a speed of %v", v)
	}
	if v := genSpeed(41, 10); v != 4 {
		t.Errorf("genSpeed %v", v)
	}
}

// TestDumpSlowPrompts writes both prompts for a try with a real model (OUTPOST_DUMP_PROMPTS=dir).
func TestDumpSlowPrompts(t *testing.T) {
	dir := os.Getenv("OUTPOST_DUMP_PROMPTS")
	if dir == "" {
		t.Skip("set OUTPOST_DUMP_PROMPTS to a folder")
	}
	for name, tps := range map[string]float64{"full": 0, "short": 18} {
		_, send := slowChat(t, tps)
		_, s := send("", "What is two plus two?")
		b, _ := json.MarshalIndent(s, "", " ")
		if err := os.WriteFile(dir+"/"+name+".json", b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// After more_tools the rest of the answer and the chat's next message have the same prompt start, so a slow node
// reads the longer one once.
func TestMoreToolsKeepsOnePromptStart(t *testing.T) {
	c, send := slowChat(t, 18)
	id, _ := send("", "Say hi")
	ct := c.newClusterTools(id, true, "n")
	ct.skills = c.newSkillTools(ct.uid, "Say hi")
	ct.holdBack("Say hi")
	var reqs []InferenceSpec
	infer := func(_ context.Context, s InferenceSpec) (*InferenceOutput, error) {
		s.Messages = slices.Clone(s.Messages)
		reqs = append(reqs, s)
		if len(reqs) > 1 {
			return &InferenceOutput{Text: "Done."}, nil
		}
		var call WireToolCall
		call.ID, call.Type, call.Function.Name, call.Function.Arguments = "c1", "function", toolMoreTools, "{}"
		return &InferenceOutput{ToolCalls: []WireToolCall{call}}, nil
	}
	hist := []ChatMessage{{Role: "system", Content: chatBase()}, {Role: "user", Content: "Say hi"}}
	for range 2 {
		if _, _, err := c.chatWithToolset(t.Context(), infer, hist, 16384, 4096, chatToolset{web: true, cluster: ct}); err != nil {
			t.Fatal(err)
		}
	}
	if len(reqs) != 3 || !slices.Equal(specToolNames(t, reqs[0]), []string{"web_search", "read_page", toolMoreTools}) {
		t.Fatalf("%d requests, first with %v", len(reqs), specToolNames(t, reqs[0]))
	}
	a, b := specToolNames(t, reqs[1]), specToolNames(t, reqs[2])
	if !slices.Contains(a, actLoadModel) || !slices.Equal(a, b) || reqs[1].Messages[0].Content != reqs[2].Messages[0].Content {
		t.Errorf("tools %v then %v", a, b)
	}
	if !strings.Contains(reqs[1].Messages[0].Content, "You can look at the cluster") {
		t.Error("the tools came without their rules")
	}
}

// On a slow node the answer is there, and the chat free, while the memory question still runs; the next message ends it.
func TestSlowNodeAsksForAMemoryAfterTheAnswer(t *testing.T) {
	c, send := slowChat(t, 18)
	c.settings.MemorySuggestOff = false
	old := autoTitleOff.Load()
	autoTitleOff.Store(false)
	t.Cleanup(func() { autoTitleOff.Store(old) })
	var order []string // what the node was asked, in order; the fake node takes one request at a time
	asked, release := make(chan struct{}, 9), make(chan struct{})
	hold := func(s InferenceSpec) string {
		if strings.Contains(s.Messages[len(s.Messages)-1].Content, "Known facts:") {
			asked <- struct{}{}
			<-release
			order = append(order, "memory")
			return "Keeps bees."
		}
		if last := s.Messages[len(s.Messages)-1].Content; strings.Contains(last, chatTitleAsk) {
			order = append(order, "title")
			return "Keeping bees"
		}
		if len(order) == 0 || order[len(order)-1] != "answer" { // an answer is several requests here: the fake calls a tool
			order = append(order, "answer")
		}
		return ""
	}
	fakeInferHold.Store(&hold)
	t.Cleanup(func() { fakeInferHold.Store(nil) })

	id, _ := send("", "I keep bees") // returns once the chat is idle with its answer
	<-asked
	ch := c.getChat(id)
	ch.mu.Lock()
	first := ch.Messages[1]
	ch.mu.Unlock()
	if first.Text == "" || first.Suggest != "" || first.askLater != nil {
		t.Fatalf("saved %+v", first)
	}
	c.mu.Lock()
	held := c.peekLiveLocked("n").reserved
	c.mu.Unlock()
	if held != 0 {
		t.Error("the node is still held for the finished answer")
	}

	go func() { // let the node go on once the second message has ended the question
		for n := 0; n < 3; time.Sleep(time.Millisecond) {
			ch.mu.Lock()
			n = len(ch.Messages)
			ch.mu.Unlock()
		}
		close(release)
	}()
	send(id, "And I have six hives")
	for i := 0; ; i++ {
		ch.mu.Lock()
		one, two, tries := ch.Messages[1].Suggest, ch.Messages[3].Suggest, ch.MemTries
		ch.mu.Unlock()
		if one != "" {
			t.Fatalf("the ended question left %q", one)
		}
		if two != "" {
			if tries != 1 {
				t.Errorf("%d tries counted, want 1", tries)
			}
			break
		}
		if i > 3000 {
			t.Fatal("no fact under the second answer")
		}
		time.Sleep(10 * time.Millisecond)
	}
	for i := 0; ; i++ {
		ch.mu.Lock()
		title := ch.Title
		ch.mu.Unlock()
		if title == "Keeping bees" {
			break
		}
		if i > 3000 {
			t.Fatalf("titled %q", title)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := strings.Join(order, " "); got != "answer memory answer memory title" {
		t.Errorf("the node was asked: %s", got)
	}
}

// A chat deleted, or a message replaced, while the question runs gets nothing.
func TestMemoryQuestionOutlivedByItsChat(t *testing.T) {
	c := chatController(t)
	c.settings.MemorySuggestOff = false
	start := func(id string) (*Chat, context.Context) {
		ch := &Chat{ID: id, dir: c.chatsDir(), Messages: []ChatMsg{{ID: "u", Role: "user", Text: "q"}, {ID: "a", Role: "assistant", Text: "ok"}}}
		c.chats[id] = ch
		ctx, cancel := context.WithCancel(t.Context())
		ch.cancelAsk = cancel
		return ch, ctx
	}
	ch, ctx := start("chat_gone")
	if c.askAfterAnswer(ctx, ch, "a", func(ctx context.Context) string {
		c.removeChat(ch.ID)
		if ctx.Err() == nil {
			t.Error("deleting the chat did not end the question")
		}
		return "Keeps bees."
	}) {
		t.Error("a title would still be asked for the deleted chat")
	}
	if _, err := os.Stat(filepath.Join(c.chatsDir(), "chat_gone.json")); err == nil {
		t.Error("the deleted chat came back")
	}
	ch, ctx = start("chat_edited")
	c.askAfterAnswer(ctx, ch, "a", func(context.Context) string {
		ch.mu.Lock()
		ch.Messages = ch.Messages[:1]
		ch.mu.Unlock()
		return "Keeps bees."
	})
	if len(ch.Messages) != 1 || ch.Messages[0].Suggest != "" || ch.cancelAsk != nil {
		t.Errorf("after: %+v", ch.Messages)
	}
}

// The short definitions a slow node gets describe the same tools: same names, and arguments the tools take.
func TestShortClusterToolsMatchTheLongOnes(t *testing.T) {
	for _, d := range clusterToolList() {
		s, ok := clusterShortDefs[d.Name]
		if !ok {
			continue // no short version: the long one is used
		}
		if s.Name != d.Name || !reflect.DeepEqual(s.Params["required"], d.Params["required"]) || len(s.Description) >= len(d.Description) {
			t.Errorf("%s: short definition %+v", d.Name, s)
		}
		long := d.Params["properties"].(map[string]any)
		for name, p := range s.Params["properties"].(map[string]any) {
			l, _ := long[name].(map[string]any)
			if l == nil || l["type"] != p.(map[string]any)["type"] {
				t.Errorf("%s: argument %s is not one of the tool's", d.Name, name)
			}
		}
	}
	for name := range clusterShortDefs {
		if _, ok := clusterToolDefs[name]; !ok {
			t.Errorf("%s is no cluster tool", name)
		}
	}
}

// A cluster question on a slow node gets the short definitions, also in later messages; elsewhere the long ones.
func TestSlowNodeGetsShortClusterTools(t *testing.T) {
	_, fast := slowChat(t, 0)
	_, long := fast("", "Is node02 busy?")
	_, slow := slowChat(t, 18)
	id, short := slow("", "Is node02 busy?")
	if a, b := specToolNames(t, long), specToolNames(t, short); !slices.Contains(b, actLoadModel) || !slices.Contains(a, actLoadModel) {
		t.Fatalf("tools %v and %v", a, b)
	}
	if !strings.Contains(long.Messages[0].Content, clusterSystem) || !strings.Contains(short.Messages[0].Content, clusterSystemShort) {
		t.Error("wrong rules")
	}
	if a, b := specChars(long), specChars(short); b*2 > a {
		t.Errorf("%d characters where a faster node gets %d", b, a)
	}
	_, next := slow(id, "Thanks!")
	if next.Messages[0].Content != short.Messages[0].Content || !slices.Equal(specToolNames(t, next), specToolNames(t, short)) {
		t.Error("the prompt start changed with the next message")
	}
}

// Saved SSH servers and web APIs have long texts of their own: a slow node gets them only when the message is about them.
func TestHoldBackSavedAPIs(t *testing.T) {
	c, srv, do := apiFixture(t)
	apiAddTrusted(t, srv, do, "forge")
	for _, tc := range []struct {
		text            string
		cluster, remote bool // offered
	}{
		{"What are my machines doing right now?", true, false},
		{"What is two plus two?", false, false},
		{"what did forge build last", false, true},
		{"list my repos through the API", false, true},
		{"is my server up?", true, true},
	} {
		ct := c.newClusterTools("", true, "n")
		ct.ssh, ct.short = true, true
		if !ct.apiOffered() {
			t.Fatal("the fixture's API is not offered")
		}
		ct.holdBack(tc.text)
		var names []string
		for _, d := range ct.tools() {
			names = append(names, d.Name)
		}
		if slices.Contains(names, "cluster_status") != tc.cluster || slices.Contains(names, toolAPIRequest) != tc.remote ||
			strings.Contains(ct.system(), clusterSystemShort) != tc.cluster || strings.Contains(ct.system(), "saved these web APIs") != tc.remote {
			t.Errorf("%q: offered %v with rules %q", tc.text, names, ct.system())
		}
		if more := ct.moreToolsDef().Description; slices.Contains(names, toolMoreTools) != (!tc.cluster || !tc.remote) || strings.Contains(more, "saved web API") == tc.remote {
			t.Errorf("%q: more_tools %q, in %v", tc.text, more, names)
		}
		ct.openMore()
		if ct.holding() || !strings.Contains(ct.system(), "saved these web APIs") || !strings.Contains(ct.system(), clusterSystemShort) {
			t.Errorf("%q: more_tools did not bring everything", tc.text)
		}
	}
}
