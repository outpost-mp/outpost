package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

// Tests for notifications that mutation testing (testing/mutate) showed were missing: whose tasks they tell about,
// what each channel gets, and what a failed send says.

func TestReportsAreTheAdmins(t *testing.T) {
	now := time.Now()
	at := func(h int) *time.Time { x := now.Add(-time.Duration(h) * time.Hour); return &x }
	c := &Controller{dataDir: t.TempDir(), tasks: map[string]*Task{}, lives: withConns(nil, map[string]*nodeConn{"n3": {}}),
		nodes: map[string]*NodeRec{"n1": {ID: "n1", Name: "zeta"}, "n2": {ID: "n2", Name: "alpha"}, "n3": {ID: "n3", Name: "here"}}}
	add := func(id, title, status string, ended *time.Time) *Task {
		x := &Task{ID: id, Title: title, Status: status, Ended: ended, Created: now.Add(-time.Duration(len(c.tasks)) * time.Minute)}
		c.tasks[id] = x
		return x
	}
	add("t1", "Private diary", "done", at(1)).Owner = "u1"
	add("t2", "Private plan", "awaiting_approval", nil).Owner = "u1"
	if got := c.digestText(now.Add(-24 * time.Hour)); got != "" {
		t.Fatalf("another person's tasks in the admin's summary: %q", got)
	}
	if got := c.weeklyText(now); !strings.HasPrefix(got, "This week: 1 task(s) finished, 0 failed, 0 waiting for you. Offline nodes: alpha, zeta. Controller disk: ") || strings.Contains(got, "cost") || strings.Contains(got, "Busiest") {
		t.Fatalf("weekly report: %q", got)
	}
	for i := 7; i >= 1; i-- {
		add(fmt.Sprintf("d%d", i), fmt.Sprintf("Done %d", i), "done", at(i))
	}
	add("dold", "Old", "failed", at(30))
	add("f1", "  ", "failed", at(2))
	for _, s := range []string{"awaiting_answers", "awaiting_approval", "paused_cap", "interrupted", "running"} {
		add("w"+s, "W-"+s, s, nil)
	}
	want := "Finished (7): Done 7; Done 6; Done 5; Done 4; Done 3; and 2 more. Failed (1): f1. " +
		"Waiting for you (4): W-interrupted; W-paused_cap; W-awaiting_approval; W-awaiting_answers. Offline nodes: alpha, zeta."
	if got := c.digestText(now.Add(-24 * time.Hour)); got != want {
		t.Errorf("summary:\n%s\nwant\n%s", got, want)
	}
	// One kind of news is enough, and says nothing about the kinds there are none of.
	c.tasks = map[string]*Task{}
	c.nodes = nil
	add("w1", "Waits", "interrupted", nil)
	if got := c.digestText(now); got != "Waiting for you (1): Waits." {
		t.Errorf("only waiting: %q", got)
	}
	c.tasks = map[string]*Task{}
	add("f1", "Broke", "failed", at(1))
	if got := c.digestText(now.Add(-2 * time.Hour)); got != "Failed (1): Broke." {
		t.Errorf("only failed: %q", got)
	}
}

func TestWeeklyBusiestNodes(t *testing.T) {
	now := time.Now()
	day := now.Add(-24 * time.Hour)
	c := &Controller{dataDir: t.TempDir(), tasks: map[string]*Task{}, lives: withConns(nil, map[string]*nodeConn{"n1": {}, "n2": {}}),
		nodes: map[string]*NodeRec{"n1": {ID: "n1", Name: "one"}, "n2": {ID: "n2", Name: "two"}}}
	x := &Task{ID: "t", Status: "failed", Ended: &day, CostUSD: 1.239}
	for node, n := range map[string]int{"n1": 1, "n2": 3, "gone-b": 2, "gone-a": 2} {
		for range n {
			x.Subtasks = append(x.Subtasks, &SubtaskState{Status: "done", Node: node})
		}
	}
	x.Subtasks = append(x.Subtasks, &SubtaskState{Status: "failed", Node: "n1"}, &SubtaskState{Status: "done"}, &SubtaskState{Status: "done", Node: "n1", ByPlanner: true})
	c.tasks["t"] = x
	for _, s := range []string{"awaiting_answers", "awaiting_approval", "paused_cap", "interrupted", "running"} {
		c.tasks[s] = &Task{ID: s, Status: s}
	}
	want := "This week: 0 task(s) finished, 1 failed, 4 waiting for you. Cloud planner cost: $1.24. Busiest nodes by subtasks written: two (3), gone-a (2), gone-b (2). Controller disk: "
	if got := c.weeklyText(now); !strings.HasPrefix(got, want) {
		t.Errorf("report:\n%s\nwant\n%s", got, want)
	}
}

func TestDigestHours(t *testing.T) {
	for h, want := range map[int]int{-1: 8, 0: 8, 1: 1, 23: 23, 24: 0, 25: 8} {
		if got := (NotifySettings{DigestHour: h}).digestHour(); got != want {
			t.Errorf("hour %d is taken as %d", h, got)
		}
	}
}

func TestNotifyMessagePerChannel(t *testing.T) {
	c := &Controller{dataDir: t.TempDir()}
	var got hit
	var head http.Header
	status := 200
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = hit{path: r.URL.RequestURI(), auth: r.Header.Get("Authorization")}
		json.NewDecoder(r.Body).Decode(&got.body)
		head = r.Header
		w.WriteHeader(status)
	}))
	defer srv.Close()
	n := Notification{Event: "done", Title: "Dice", Message: "Finished.", URL: "https://o.example.local/#/tasks/t1"}
	for ev, prio := range map[string]any{"done": nil, "failed": 4.0, "node_offline": 4.0} {
		n.Event = ev
		if err := c.sendNtfy(srv.URL+"/topic?x=1", "", n); err != nil || got.path != "/" || got.auth != "" || got.body["topic"] != "topic" || !reflect.DeepEqual(got.body["priority"], prio) || got.body["click"] != n.URL {
			t.Errorf("%s: %v %+v", ev, err, got)
		}
	}
	if head.Get("Content-Type") != "application/json" {
		t.Errorf("headers: %v", head)
	}
	n.URL = ""
	c.sendNtfy(srv.URL+"/topic", "", n)
	if _, has := got.body["click"]; has {
		t.Error("a link to nowhere")
	}
	c.sendWebhook(srv.URL+"/hook", n)
	if got.body["text"] != "Dice: Finished." || got.body["content"] != "Dice: Finished." {
		t.Errorf("webhook without a link: %v", got.body)
	}
	n.URL = "https://o.example.local/"
	c.sendWebhook(srv.URL+"/hook", n)
	if got.body["text"] != "Dice: Finished. https://o.example.local/" || got.path != "/hook" {
		t.Errorf("webhook: %+v", got)
	}
	for _, bad := range []string{"", "my-topic", "https://ntfy.example.local/", "http://[::1"} {
		if err := c.sendNtfy(bad, "", n); err == nil || !strings.Contains(err.Error(), "topic") {
			t.Errorf("topic address %q: %v", bad, err)
		}
	}
	// What failed is named; both are tried.
	status = 500
	ns := NotifySettings{NtfyURL: srv.URL + "/t", WebhookURL: srv.URL + "/hook"}
	if err := c.sendChannels(ns, "", n); err == nil || !strings.HasPrefix(err.Error(), "ntfy: ") || got.path != "/hook" {
		t.Errorf("both fail: %v, last asked %s", err, got.path)
	}
	ns.NtfyURL = " "
	if err := c.sendChannels(ns, "", n); err == nil || !strings.HasPrefix(err.Error(), "webhook: ") {
		t.Errorf("the webhook fails: %v", err)
	}
	srv.Close()
	if err := c.sendChannels(ns, "", n); err == nil {
		t.Error("a webhook that is off")
	}
	if err := c.sendChannels(NotifySettings{}, "", n); err != nil {
		t.Errorf("nothing set up: %v", err)
	}
}

func TestNotifyTestButton(t *testing.T) {
	hook, hits := receiver(t)
	c, _, _ := clusterFixture(t)
	c.settings.Notify = NotifySettings{WebhookURL: hook.URL}
	press := func(host string) *httptest.ResponseRecorder {
		w, r := httptest.NewRecorder(), httptest.NewRequest("POST", "/api/notifications/test", nil)
		r.Host = host
		c.handleNotifyTest(w, r)
		return w
	}
	if w := press("ctl.example.local:8443"); w.Code != 200 || !strings.Contains(w.Body.String(), `"ok":true`) {
		t.Fatalf("test: %d %s", w.Code, w.Body)
	}
	c.settings.Notify.PublicURL = " https://o.example.local/ "
	press("ctl.example.local:8443")
	h := hits(2)
	if h[0].body["url"] != "https://ctl.example.local:8443/" || h[1].body["url"] != "https://o.example.local/" {
		t.Errorf("links: %v, %v", h[0].body["url"], h[1].body["url"])
	}
	if c.nt.host != "ctl.example.local:8443" {
		t.Errorf("the address for later links: %q", c.nt.host)
	}
	hook.Close()
	if w := press("x"); w.Code != 502 || !strings.Contains(w.Body.String(), "webhook") {
		t.Errorf("a test that could not be sent: %d %s", w.Code, w.Body)
	}
}

func TestNotificationLinksAndReaders(t *testing.T) {
	c, _, _ := clusterFixture(t)
	hook, hits := receiver(t)
	c.settings.Notify = NotifySettings{WebhookURL: hook.URL}
	c.tasks["ta"], c.tasks["tu"] = &Task{ID: "ta", Owner: adminID}, &Task{ID: "tu", Owner: "u1", Title: " "}
	last := func() Notification { return c.nt.recent[len(c.nt.recent)-1] }
	c.deliverNotification("node_offline", "a", "b", "")
	if last().URL != "" {
		t.Errorf("a link before any address is known: %q", last().URL)
	}
	feed := func(i int, host, q string) (ids []int) {
		w, r := httptest.NewRecorder(), httptest.NewRequest("GET", "/api/notifications"+q, nil)
		r.Host = host
		c.withUser(r, c.users[i])
		c.handleNotifications(w, r)
		var v struct{ Notifications []Notification }
		json.Unmarshal(w.Body.Bytes(), &v)
		for _, n := range v.Notifications {
			ids = append(ids, n.ID)
		}
		return ids
	}
	feed(1, "evil.example.local", "")
	c.deliverNotification("node_offline", "a", "b", "")
	if last().URL != "" {
		t.Error("another person's request chose where the admin's links lead")
	}
	feed(0, "ctl.example.local", "")
	for event, page := range map[string]string{"node_offline": "nodes", "disk_low": "settings", "update_failed": "updates", "model_failed": "models"} {
		c.deliverNotification(event, "a", "b", "")
		if last().URL != "https://ctl.example.local/#/"+page {
			t.Errorf("%s links to %s", event, last().URL)
		}
	}
	c.settings.Notify.PublicURL = "https://o.example.local/"
	c.deliverNotification("done", "a", "b", "ta")
	if last().URL != "https://o.example.local/#/tasks/ta" {
		t.Errorf("a task links to %s", last().URL)
	}
	before := len(hits(7))
	c.notifyTask(c.tasks["tu"], "done", "Finished.")
	for i := 0; i < 200 && feed(1, "", "?since=0") == nil; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if got := feed(1, "", "?since=0"); len(got) != 1 || last().Title != "Task" {
		t.Fatalf("sam's own: %v %+v", got, last())
	}
	if got := feed(0, "ctl.example.local", "?since=0"); len(got) != before {
		t.Errorf("the admin sees %d of %d", len(got), before)
	}
	time.Sleep(50 * time.Millisecond)
	if n := len(hits(before)); n != before {
		t.Error("another person's task was sent to the admin's webhook")
	}
	// Only the newest are kept.
	c.settings.Notify.WebhookURL = ""
	for range 60 {
		c.deliverNotification("done", "a", "b", "ta")
	}
	if len(c.nt.recent) != 50 || last().ID != c.nt.seq {
		t.Errorf("%d kept, newest %d of %d", len(c.nt.recent), last().ID, c.nt.seq)
	}
}

func TestOfflineSweepTellsWhatAndWhen(t *testing.T) {
	now := time.Now()
	slept := now.Add(-time.Hour)
	c := &Controller{dataDir: t.TempDir(),
		nodes: map[string]*NodeRec{"n1": {ID: "n1", Name: "node01"}, "n2": {ID: "n2", Name: "node02"}, "n3": {ID: "n3", Name: "asleep", AsleepSince: &slept}},
		lives: map[string]*nodeLive{"n1": {lastSeen: now.Add(-nodeOfflineAfter - time.Second)}, "n2": {lastSeen: now.Add(-nodeOfflineAfter)}, "n3": {lastSeen: now.Add(-time.Hour)}, "removed": {lastSeen: now.Add(-time.Hour)}}}
	c.liveLocked("n1").why = &nodeWhy{lastDrop: "It ran out of memory"}
	c.trig.init()
	events := func() (out []string) {
		for len(c.trig.ch) > 0 {
			e := <-c.trig.ch
			out = append(out, e.Kind+" "+e.Node+": "+e.Text)
		}
		return out
	}
	c.sweepOfflineNodes(now)
	if got := events(); !reflect.DeepEqual(got, []string{"node_offline n1: node01 went offline"}) {
		t.Errorf("events: %v", got)
	}
	if has := !c.peekLiveLocked("removed").lastSeen.IsZero(); has {
		t.Error("a removed node is still watched")
	}
	recent := func(n int) []Notification {
		for i := 0; i < 200; i++ {
			c.nt.mu.Lock()
			r := append([]Notification(nil), c.nt.recent...)
			c.nt.mu.Unlock()
			if len(r) >= n {
				return r
			}
			time.Sleep(10 * time.Millisecond)
		}
		return nil
	}
	if r := recent(1); len(r) != 1 || r[0].Message != "node01 has been offline for 5 minutes. It ran out of memory." {
		t.Fatalf("told: %+v", r)
	}
	// Back, and gone again: told again.
	c.liveLocked("n1").conn = &nodeConn{}
	c.sweepOfflineNodes(now)
	c.sweepOfflineNodes(now)
	if got := events(); !reflect.DeepEqual(got, []string{"node_online n1: node01 came back online"}) {
		t.Errorf("events when it is back: %v", got)
	}
	c.peekLiveLocked("n1").conn = nil
	for _, lv := range c.lives {
		lv.why = nil
	}
	c.sweepOfflineNodes(now)
	if r := recent(2); len(r) != 2 || r[1].Message != "node01 has been offline for 5 minutes." {
		t.Errorf("told the second time: %+v", r)
	}
}

func TestActPageShowsWhatItStandsFor(t *testing.T) {
	c, mux, ntfyHits, _ := actRig(t)
	n := 0
	mint := func(event, id string) string {
		c.deliverNotification(event, "x", "y", id)
		n++
		return actURLOf(t, ntfyHits(n))
	}
	page := func(path string) string {
		w := actReq(mux, "GET", path, "", "192.0.2.5")
		if w.Code != 200 || w.Header().Get("Content-Type") != "text/html; charset=utf-8" {
			t.Fatalf("page: %d %v", w.Code, w.Header())
		}
		return w.Body.String()
	}
	x := waitingPlan(c, "t1")
	x.Title, x.Planner, x.CapUSD = " ", "openrouter", 2.5
	x.Plan.Summary, x.Plan.Note = " Sum up. ", " Mind the gap. "
	x.Plan.Subtasks[0].Files = []string{"a.go", "b.go"}
	x.Plan.Delete, x.Plan.Rename = []string{"old.go"}, []PlanRename{{From: "was.go", To: "is.go"}}
	x.Plan.SetupCommand, x.Plan.BuildCommand, x.Plan.PreviewCommand = " make deps ", " ", "make run"
	path := mint("plan", "t1")
	b := page(path)
	for _, want := range []string{"<h1>Task</h1>", ">Sum up.<", ">Mind the gap.<", "a.go, b.go", "old.go, was.go", "<li class=\"mono\">make deps</li><li class=\"mono\">go test ./...</li><li class=\"mono\">make run</li>", "Spending cap for this task: $2.50", `href="/#/tasks/t1"`} {
		if !strings.Contains(b, want) {
			t.Errorf("the plan page lacks %q:\n%s", want, b)
		}
	}
	y := waitingPlan(c, "t2")
	y.CapUSD = 2.5
	y.Plan.TestCommand = ""
	theirs := mint("plan", "t2")
	if b := page(theirs); strings.Contains(b, "Spending cap") || strings.Contains(b, "Deletes") || strings.Contains(b, "<h2>Setup") {
		t.Errorf("a local planner's plan:\n%s", b)
	}
	// The task is another person's now: the link does nothing, and is not kept.
	y.Owner = "u-robin"
	if w := actReq(mux, "GET", theirs, "", "192.0.2.5"); w.Code != 404 || len(c.nt.acts) != 1 {
		t.Errorf("another person's task: %d, %d links kept", w.Code, len(c.nt.acts))
	}
	q := waitingQuestions(c, "t3")
	q.Messages[0].Text = " Two things. "
	q.Messages[0].Questions[0].Recommended = []string{"Python", "Go"} // one radio button at most
	q.Messages[0].Questions[1].Recommended = []string{"JSON", "SQLite"}
	q.addMsgLocked(TaskMessage{Role: "assistant", Kind: "text", Text: "later words"})
	asked := mint("question", "t3")
	b = page(asked)
	for _, want := range []string{">Two things.<", `value="Python" checked`, `value="Go">`, `value="JSON" checked`, `value="SQLite" checked`} {
		if !strings.Contains(b, want) {
			t.Errorf("the question page lacks %q:\n%s", want, b)
		}
	}
	// A deleted task: the link is dead, and gone.
	delete(c.tasks, "t3")
	if w := actReq(mux, "GET", asked, "", "192.0.2.5"); w.Code != 404 || len(c.nt.acts) != 1 {
		t.Errorf("a deleted task: %d, %d links kept", w.Code, len(c.nt.acts))
	}
	// The approval is in the audit log and the task's log, by the admin's name.
	c.users = []*User{{ID: adminID, Name: "robin", Role: roleAdmin}}
	x.Title, x.Planner = "Dice", "node:n"
	w := actReq(mux, "POST", path, "", "192.0.2.5")
	defer settle(x)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "<h1>Dice</h1>") {
		t.Fatalf("approve: %d %s", w.Code, w.Body)
	}
	a := auditText(c)
	if !strings.Contains(a, "from a notification link: Dice") || !strings.Contains(a, "robin") || !strings.Contains(a, "task.approve") {
		t.Errorf("audit log: %s", a)
	}
	if w := actReq(mux, "POST", path, strings.Repeat("a=b&", maxActBody), "192.0.2.5"); w.Code != 400 {
		t.Errorf("an endless form: %d", w.Code)
	}
}

func TestActLinkLimits(t *testing.T) {
	c, _, _, _ := actRig(t)
	waitingPlan(c, "t1")
	if _, p := c.mintAct("none", "plan"); p != "" {
		t.Error("a link for a task that is gone")
	}
	c.nt.acts = map[string]*actLink{}
	for i := range maxActLinks {
		c.nt.acts[fmt.Sprint(i)] = &actLink{taskID: fmt.Sprint(i), exp: time.Now().Add(time.Hour)}
	}
	if _, p := c.mintAct("t1", "plan"); p != "" {
		t.Error("more links than the limit")
	}
	c.nt.acts["0"].exp = time.Now().Add(-time.Second) // ran out: makes room
	if l, p := c.mintAct("t1", "plan"); p == "" || l != "Approve" || c.nt.acts["0"] != nil || len(c.nt.acts) != maxActLinks {
		t.Errorf("after one ran out: %q, %d links", p, len(c.nt.acts))
	}
	// Wrong codes are forgotten after the window, and a flood of addresses does not grow the list without end.
	const ip = "192.0.2.7"
	for range lockoutFails {
		c.actBlocked(ip, true)
	}
	if !c.actBlocked(ip, false) {
		t.Error("not slowed down")
	}
	for i := range c.nt.actFails[ip] {
		c.nt.actFails[ip][i] = time.Now().Add(-lockoutWindow - time.Second)
	}
	if c.actBlocked(ip, false) || len(c.nt.actFails) != 0 {
		t.Error("still slowed down after the window")
	}
	for i := range 10001 {
		c.nt.actFails[fmt.Sprint(i)] = []time.Time{time.Now()}
	}
	if c.actBlocked(ip, true) || len(c.nt.actFails) != 1 {
		t.Errorf("%d addresses kept", len(c.nt.actFails))
	}
	for u, ok := range map[string]bool{"https:///t": false, "http://[::1]:80/t": true, "%zz": false} {
		if actAddressesOK(u, "https://o.example.local") != ok {
			t.Errorf("actAddressesOK(%q) = %v", u, !ok)
		}
	}
}

func TestNotifyViewListsEveryEvent(t *testing.T) {
	c := &Controller{dataDir: t.TempDir()}
	c.settings.Notify = NotifySettings{Events: map[string]bool{"plan": false, "weekly": true}, NtfyTokenEnc: "secret-enc"}
	v := c.notifyView()
	ev := v["notify_events"].(map[string]bool)
	if len(ev) != len(notifyEvents) || ev["plan"] || !ev["weekly"] || ev["digest"] || !ev["done"] || v["notify_has_ntfy_token"] != true {
		t.Errorf("%v", v)
	}
	if b, _ := json.Marshal(v); strings.Contains(string(b), "secret-enc") {
		t.Error("the ntfy token is sent to the browser")
	}
}
