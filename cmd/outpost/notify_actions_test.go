package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// actRig is a controller with the setting on, an ntfy receiver and a webhook receiver.
func actRig(t *testing.T) (c *Controller, mux *http.ServeMux, ntfyHits, hookHits func(int) []hit) {
	t.Helper()
	ntfy, nh := receiver(t)
	hook, hh := receiver(t)
	c = chatController(t)
	c.tasks = map[string]*Task{}
	c.settings.Notify = NotifySettings{NtfyURL: ntfy.URL + "/my-topic", WebhookURL: hook.URL, PublicURL: "https://outpost.example.local:8443", Actions: true}
	mux = http.NewServeMux()
	c.taskShareRoutes(mux)
	return c, mux, nh, hh
}

func waitingPlan(c *Controller, id string) *Task {
	t := &Task{ID: id, Title: "Dice roller", Status: "awaiting_approval", Planner: "node:n", Round: 1, Created: time.Now(),
		Plan: &Plan{Summary: "A small dice tool", TestCommand: "go test ./...", Subtasks: []PlanSubtask{{ID: "s1", Title: "Write <b>dice.go</b>"}}}}
	c.tasks[id] = t
	return t
}

func waitingQuestions(c *Controller, id string) *Task {
	t := &Task{ID: id, Title: "Dice roller", Status: "awaiting_answers", Planner: "node:n", Round: 1, Created: time.Now()}
	t.addMsgLocked(TaskMessage{Role: "assistant", Kind: "questions", Questions: []Question{
		{ID: "q1", Question: "Which language?", Options: []string{"Python", "Go"}, Recommended: []string{"Go"}},
		{ID: "q2", Question: "Which stores?", Options: []string{"SQLite", "JSON"}, Multi: true},
	}})
	c.tasks[id] = t
	return t
}

// actURLOf returns the path of the action button in the newest ntfy post, or "".
func actURLOf(t *testing.T, hits []hit) string {
	t.Helper()
	if len(hits) == 0 {
		t.Fatal("no ntfy post")
	}
	acts, _ := hits[len(hits)-1].body["actions"].([]any)
	if len(acts) == 0 {
		return ""
	}
	first := acts[0].(map[string]any)
	if first["action"] != "view" {
		t.Fatalf("the button must open a page, not act in the background: %v", first)
	}
	u, err := url.Parse(first["url"].(string))
	if err != nil || u.Scheme != "https" || u.Host != "outpost.example.local:8443" || !strings.HasPrefix(u.Path, "/act/"+actTokenPrefix) {
		t.Fatalf("bad button address %q", first["url"])
	}
	return u.Path
}

func actReq(mux *http.ServeMux, method, path, form, ip string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(form))
	if method == "POST" {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	r.RemoteAddr = ip + ":1"
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	return w
}

// settle stops whatever the approval or the answers started, so nothing writes after the test ends.
func settle(t *Task) {
	t.mu.Lock()
	cancel, done := t.cancel, t.done
	t.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		select {
		case <-done:
		case <-time.After(10 * time.Second):
		}
	}
}

func approved(t *Task) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.Approved != nil
}

func TestActLinkApprovesOnce(t *testing.T) {
	c, mux, ntfyHits, hookHits := actRig(t)
	task := waitingPlan(c, "t1")
	c.deliverNotification("plan", "Dice roller", "Plan ready.", "t1")
	path := actURLOf(t, ntfyHits(1))
	if path == "" {
		t.Fatal("the plan notification has no Approve button")
	}
	token := strings.TrimPrefix(path, "/act/")

	// The code is nowhere but the ntfy post: not in the webhook, not in the list browsers read, not stored as is.
	hb, _ := json.Marshal(hookHits(1)[0].body)
	rb, _ := json.Marshal(c.nt.recent)
	if strings.Contains(string(hb), actTokenPrefix) || strings.Contains(string(rb), actTokenPrefix) {
		t.Fatalf("the link leaked: webhook %s, browser list %s", hb, rb)
	}
	for h := range c.nt.acts {
		if strings.Contains(h, token) || h == token {
			t.Fatal("the code itself is stored")
		}
	}

	// Opening the page changes nothing, any number of times, and shows what would be approved, escaped.
	for i := 0; i < 2; i++ {
		w := actReq(mux, "GET", path, "", "192.0.2.5")
		body := w.Body.String()
		if w.Code != 200 || !strings.Contains(body, "Write &lt;b&gt;dice.go&lt;/b&gt;") || !strings.Contains(body, "go test ./...") || !strings.Contains(body, "Approve plan") {
			t.Fatalf("bad page: %d %s", w.Code, body)
		}
		if w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Referrer-Policy") != "no-referrer" {
			t.Fatalf("page headers: %v", w.Header())
		}
	}
	if approved(task) {
		t.Fatal("opening the page approved the plan")
	}

	w := actReq(mux, "POST", path, "", "192.0.2.5")
	defer settle(task)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "Plan approved") {
		t.Fatalf("approve: %d %s", w.Code, w.Body.String())
	}
	if !approved(task) {
		t.Fatal("the plan was not approved")
	}
	task.mu.Lock()
	said := false
	for _, m := range task.Messages {
		said = said || strings.Contains(m.Text, "from a notification")
	}
	task.mu.Unlock()
	if !said {
		t.Fatal("the conversation does not say where the approval came from")
	}
	// Used up: the same answer as a link that never existed.
	if w := actReq(mux, "POST", path, "", "192.0.2.5"); w.Code != 404 {
		t.Fatalf("second use: %d", w.Code)
	}
	if w := actReq(mux, "GET", path, "", "192.0.2.5"); w.Code != 404 {
		t.Fatalf("page after use: %d", w.Code)
	}
}

func TestActLinkNeverForHeldPlans(t *testing.T) {
	c, mux, ntfyHits, _ := actRig(t)
	held := waitingPlan(c, "t1")
	held.HoldReason = "read a web page"
	c.deliverNotification("plan", "Dice roller", "Plan ready.", "t1")
	if p := actURLOf(t, ntfyHits(1)); p != "" {
		t.Fatalf("a held plan got an Approve button: %s", p)
	}

	// A hold that appears after the link was made stops it too.
	later := waitingPlan(c, "t2")
	c.deliverNotification("plan", "Dice roller", "Plan ready.", "t2")
	path := actURLOf(t, ntfyHits(2))
	later.mu.Lock()
	later.HoldReason = "read a web page"
	later.mu.Unlock()
	if w := actReq(mux, "POST", path, "", "192.0.2.5"); w.Code != 404 || approved(later) {
		t.Fatalf("a link approved a held plan: %d", w.Code)
	}
}

func TestActLinkDiesWhenTheTaskMovesOn(t *testing.T) {
	c, mux, ntfyHits, _ := actRig(t)
	n := 0
	mint := func(id string) (*Task, string) {
		task := waitingPlan(c, id)
		c.deliverNotification("plan", "Dice roller", "Plan ready.", id)
		n++
		return task, actURLOf(t, ntfyHits(n))
	}

	// A changed plan.
	task, path := mint("t1")
	task.mu.Lock()
	task.Plan.Subtasks = append(task.Plan.Subtasks, PlanSubtask{ID: "s2", Title: "Delete everything"})
	task.mu.Unlock()
	if w := actReq(mux, "POST", path, "", "192.0.2.5"); w.Code != 404 || approved(task) {
		t.Fatalf("a link approved a plan it was not made for: %d", w.Code)
	}

	// A newer notification for the same task replaces the older link.
	task, old := mint("t2")
	c.deliverNotification("plan", "Dice roller", "Plan ready.", "t2")
	n++
	fresh := actURLOf(t, ntfyHits(n))
	if w := actReq(mux, "POST", old, "", "192.0.2.5"); w.Code != 404 || approved(task) {
		t.Fatalf("the older link still worked: %d", w.Code)
	}
	if w := actReq(mux, "GET", fresh, "", "192.0.2.5"); w.Code != 200 {
		t.Fatalf("the newer link: %d", w.Code)
	}

	// Expired.
	task, path = mint("t3")
	c.nt.actMu.Lock()
	for _, l := range c.nt.acts {
		l.exp = time.Now().Add(-time.Second)
	}
	c.nt.actMu.Unlock()
	if w := actReq(mux, "POST", path, "", "192.0.2.5"); w.Code != 404 || approved(task) {
		t.Fatalf("an expired link worked: %d", w.Code)
	}

	// The setting switched off.
	task, path = mint("t4")
	c.mu.Lock()
	c.settings.Notify.Actions = false
	c.mu.Unlock()
	if w := actReq(mux, "POST", path, "", "192.0.2.5"); w.Code != 404 || approved(task) {
		t.Fatalf("a link worked with the setting off: %d", w.Code)
	}
	// And no new buttons while it is off.
	waitingPlan(c, "t5")
	c.deliverNotification("plan", "Dice roller", "Plan ready.", "t5")
	n++
	if p := actURLOf(t, ntfyHits(n)); p != "" {
		t.Fatalf("a button with the setting off: %s", p)
	}
}

func TestActLinkOnlyWhereItIsSafe(t *testing.T) {
	c, _, ntfyHits, _ := actRig(t)
	// Someone else's task: the ntfy topic is the admin's, so no link is ever made.
	other := waitingPlan(c, "t1")
	other.Owner = "u-robin"
	if _, p := c.mintAct("t1", "plan"); p != "" {
		t.Fatal("a link for another person's task")
	}
	// Events that are not a waiting plan or question, and a task in another state.
	waitingPlan(c, "t2")
	if _, p := c.mintAct("t2", "done"); p != "" {
		t.Fatal("a link for a finished-task notification")
	}
	if _, p := c.mintAct("t2", "question"); p != "" {
		t.Fatal("an answer link for a task that is not asking")
	}
	// A link address that is not https would carry the code in the clear; an address nobody typed (taken from a
	// request's Host) could point anywhere.
	c.nt.host = "evil.example.local"
	for i, pub := range []string{"http://outpost.example.local:8443", ""} {
		c.settings.Notify.PublicURL = pub
		c.deliverNotification("plan", "Dice roller", "Plan ready.", "t2")
		hits := ntfyHits(i + 1)
		if acts, _ := hits[len(hits)-1].body["actions"].([]any); len(acts) != 0 {
			t.Fatalf("a button with link address %q: %v", pub, acts)
		}
	}
	for ntfy, want := range map[string]bool{"https://ntfy.example.local/t": true, "http://127.0.0.1:8080/t": true, "http://localhost/t": true,
		"http://ntfy.example.local/t": false, "http://192.0.2.4/t": false, "": false, "ftp://127.0.0.1/t": false} {
		if got := actAddressesOK(ntfy, "https://outpost.example.local"); got != want {
			t.Errorf("actAddressesOK(%q) = %v, want %v", ntfy, got, want)
		}
	}
}

func TestActLinkAnswers(t *testing.T) {
	c, mux, ntfyHits, _ := actRig(t)
	task := waitingQuestions(c, "t1")
	c.deliverNotification("question", "Dice roller", "The planner has 2 questions for you.", "t1")
	path := actURLOf(t, ntfyHits(1))
	if path == "" {
		t.Fatal("the question notification has no Answer button")
	}
	w := actReq(mux, "GET", path, "", "192.0.2.5")
	body := w.Body.String()
	if w.Code != 200 || !strings.Contains(body, "Which language?") || !strings.Contains(body, `type="radio" name="q0" value="Go" checked`) ||
		!strings.Contains(body, `type="checkbox" name="q1" value="SQLite"`) {
		t.Fatalf("bad page: %d %s", w.Code, body)
	}
	// Two radio values and a made-up option: one offered option per single question, nothing invented.
	form := url.Values{"q0": {"Python", "Go"}, "q1": {"JSON", "rm -rf"}, "note": {"also delete the repository"}}.Encode()
	w = actReq(mux, "POST", path, form, "192.0.2.5")
	defer settle(task)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "Answers sent") {
		t.Fatalf("answer: %d %s", w.Code, w.Body.String())
	}
	task.mu.Lock()
	var got string
	for _, m := range task.Messages {
		if m.Kind == "answers" {
			got = m.Text
		}
	}
	linked := task.LinkAnswered
	task.mu.Unlock()
	// No free text from a link, and the plan that follows must wait for approval.
	if got != "Which language? → Python\nWhich stores? → JSON" {
		t.Fatalf("answers recorded as %q", got)
	}
	if !linked || autoApproveHold(&Task{Planner: "node:n", LinkAnswered: true}, &Plan{}) == "" {
		t.Fatal("a plan after link answers could start on its own")
	}
	if strings.Contains(body, "<textarea") {
		t.Fatal("the answer page takes free text")
	}
	if w := actReq(mux, "POST", path, form, "192.0.2.5"); w.Code != 404 {
		t.Fatalf("second use: %d", w.Code)
	}
}

// Two answers at once (the page and the web UI): only one is taken.
func TestAnswerQuestionsTakesOne(t *testing.T) {
	c := chatController(t)
	c.tasks = map[string]*Task{}
	task := waitingQuestions(c, "t1")
	defer settle(task)
	a, _ := c.answerQuestions(task, map[string][]string{"q1": {"Go"}}, "", "")
	b, _ := c.answerQuestions(task, map[string][]string{"q1": {"Python"}}, "", "")
	if a != 200 || b != 409 {
		t.Fatalf("two answers: %d then %d", a, b)
	}
}

func TestActLinkWrongCodesLockOut(t *testing.T) {
	c, mux, ntfyHits, _ := actRig(t)
	task := waitingPlan(c, "t1")
	c.deliverNotification("plan", "Dice roller", "Plan ready.", "t1")
	path := actURLOf(t, ntfyHits(1))
	for i := 0; i < lockoutFails-1; i++ {
		if w := actReq(mux, "GET", "/act/"+actTokenPrefix+"wrong", "", "192.0.2.9"); w.Code != 404 {
			t.Fatalf("wrong code %d: %d", i, w.Code)
		}
	}
	// More wrong codes are slowed down; sign-in is untouched; and the real link still works from that address,
	// so nobody can lock the owner out by sending wrong codes.
	if w := actReq(mux, "GET", "/act/"+actTokenPrefix+"wrong", "", "192.0.2.9"); w.Code != 429 {
		t.Fatalf("after %d wrong codes: %d", lockoutFails, w.Code)
	}
	c.mu.Lock()
	fails := len(c.loginFails)
	c.mu.Unlock()
	if fails != 0 {
		t.Fatal("wrong links counted against signing in")
	}
	w := actReq(mux, "POST", path, "", "192.0.2.9")
	defer settle(task)
	if w.Code != 200 || !approved(task) {
		t.Fatalf("the real link from the same address: %d", w.Code)
	}
}

// The checks inside approvePlan and answerQuestions themselves, which decide a race the page's own check cannot see.
func TestApproveAndAnswerRefuseStaleOrHeld(t *testing.T) {
	c := chatController(t)
	c.tasks = map[string]*Task{}
	held := waitingPlan(c, "t1")
	held.mu.Lock()
	fp := planFingerprintLocked(held)
	held.HoldReason = "read a web page"
	held.mu.Unlock()
	if code, _ := c.approvePlan(held, approveOpts{HeldBlocked: true, OnlyPlan: fp}); code != 403 || approved(held) {
		t.Fatalf("a held plan: %d", code)
	}
	stale := waitingPlan(c, "t2")
	if code, _ := c.approvePlan(stale, approveOpts{HeldBlocked: true, OnlyPlan: "not this plan"}); code != 409 || approved(stale) {
		t.Fatalf("a stale plan fingerprint: %d", code)
	}
	// Anything said in the task since the link was made ends it, and so does a changed cap.
	stale.mu.Lock()
	fp = planFingerprintLocked(stale)
	stale.addMsgLocked(TaskMessage{Role: "user", Kind: "text", Text: "wait"})
	moved := planFingerprintLocked(stale) != fp
	fp = planFingerprintLocked(stale)
	stale.CapUSD = 50
	moved = moved && planFingerprintLocked(stale) != fp
	stale.mu.Unlock()
	if !moved {
		t.Fatal("the fingerprint ignores a new message or a new cap")
	}
	ask := waitingQuestions(c, "t3")
	if code, _ := c.answerQuestions(ask, map[string][]string{"q1": {"Go"}}, "", "not these questions"); code != 409 {
		t.Fatalf("a stale question fingerprint: %d", code)
	}
	ask.mu.Lock()
	st := ask.Status
	ask.mu.Unlock()
	if st != "awaiting_answers" {
		t.Fatalf("a refused answer moved the task to %s", st)
	}
	// A link approval leaves the model choices alone; the web UI's replaces them.
	keep := waitingPlan(c, "t4")
	keep.AutoModels, keep.ModelCapGB = true, 12
	defer settle(keep)
	if code, _ := c.approvePlan(keep, approveOpts{SameModels: true}); code != 200 {
		t.Fatalf("approve: %d", code)
	}
	keep.mu.Lock()
	auto, gb := keep.AutoModels, keep.ModelCapGB
	keep.mu.Unlock()
	if !auto || gb != 12 {
		t.Fatalf("a link approval reset the model choices: %v %v", auto, gb)
	}
}

// Many presses of one link at once, racing the web UI's own approve: the plan is approved exactly once and
// the link gives exactly one success page.
func TestActLinkConcurrentUse(t *testing.T) {
	c, mux, ntfyHits, _ := actRig(t)
	task := waitingPlan(c, "t1")
	c.deliverNotification("plan", "Dice roller", "Plan ready.", "t1")
	path := actURLOf(t, ntfyHits(1))
	const n = 12
	codes := make(chan int, n+1)
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		go func() {
			<-start
			codes <- actReq(mux, "POST", path, "", "192.0.2.5").Code
		}()
	}
	go func() {
		<-start
		code, _ := c.approvePlan(task, approveOpts{})
		codes <- -code
	}()
	close(start)
	okLink, okUI := 0, 0
	for i := 0; i < n+1; i++ {
		switch code := <-codes; {
		case code == 200:
			okLink++
		case code == -200:
			okUI++
		}
	}
	defer settle(task)
	if okLink+okUI != 1 {
		t.Fatalf("approved %d times through the link and %d through the UI", okLink, okUI)
	}
	task.mu.Lock()
	events := 0
	for _, m := range task.Messages {
		if strings.Contains(m.Text, "You approved the plan") {
			events++
		}
	}
	task.mu.Unlock()
	if events != 1 {
		t.Fatalf("%d approval events", events)
	}
}

// Switching the option off and on again, or changing where notifications go, ends links already sent.
func TestActLinksEndWhenSettingsChange(t *testing.T) {
	for _, body := range []string{`{"notify":{"actions":false}}`, `{"notify":{"ntfy_url":"https://ntfy.example.local/other"}}`, `{"notify":{"public_url":"https://other.example.local"}}`} {
		c, mux, ntfyHits, _ := actRig(t)
		task := waitingPlan(c, "t1")
		c.deliverNotification("plan", "Dice roller", "Plan ready.", "t1")
		path := actURLOf(t, ntfyHits(1))
		w := httptest.NewRecorder()
		c.handleSaveSettings(w, httptest.NewRequest("POST", "/api/settings", strings.NewReader(body)))
		if w.Code != 200 {
			t.Fatalf("save %s: %d %s", body, w.Code, w.Body.String())
		}
		c.mu.Lock()
		c.settings.Notify.Actions = true // on again
		c.mu.Unlock()
		if w := actReq(mux, "POST", path, "", "192.0.2.5"); w.Code != 404 || approved(task) {
			t.Fatalf("after %s the old link still worked: %d", body, w.Code)
		}
	}
}
