package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// roomPlan is a plan on the played node that removes "old" for model.
func roomPlan(c *Controller, model string) *chatLoadPlan {
	c.nodes["a"].Hello.Models = []ModelInfo{{Name: "old", Bytes: 5}}
	c.models["old"] = &ModelRec{Name: "old", Status: "ready", Storage: "controller", Files: []ModelFile{{Path: "o", Bytes: 5}}}
	return &chatLoadPlan{Node: "a", NodeName: "a", Model: model, Label: model, Download: true, class: 2,
		Removals: []evictCand{{Name: "old", Bytes: 5}}}
}

// Nothing is removed for a model that cannot be had.
func TestNothingIsRemovedForAModelThatCannotBeHad(t *testing.T) {
	for name, tc := range map[string]struct {
		model   string
		answers int
		removed bool
	}{
		"not in the library or the catalog": {"nowhere", 200, false},
		"its source no longer has it":       {"d", 404, false},
		"its source refuses":                {"d", 401, false},
		"its source has it":                 {"d", 200, true},
	} {
		t.Run(name, func(t *testing.T) {
			var asked atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				asked.Add(1)
				w.WriteHeader(tc.answers)
			}))
			defer srv.Close()
			setHFBase(srv.URL)
			defer setHFBase("")
			c, g := loadFixture(t)
			removesModels(g)
			err := c.runChatLoad(context.Background(), roomPlan(c, tc.model))
			told := strings.Join(g.told(), ", ")
			if got := strings.Contains(told, "model.remove old"); got != tc.removed || (err == nil) != tc.removed {
				t.Errorf("removed=%v err=%v, told: %s", got, err, told)
			}
		})
	}
}

// What a person did to the node since the load was planned stops its removals too.
func TestRemovalsStopForAPersonsChange(t *testing.T) {
	for name, change := range map[string]func(c *Controller){
		"a Load or Unload":      func(c *Controller) { c.handLocked("a") },
		"the model was pinned":  func(c *Controller) { c.models["old"].Pinned = true },
		"the model is loaded":   func(c *Controller) { c.liveLocked("a").hb = &Heartbeat{LoadedModel: "old"} },
		"a later one is pinned": func(c *Controller) { c.models["later"].Pinned = true },
	} {
		t.Run(name, func(t *testing.T) {
			c, g := loadFixture(t)
			removesModels(g)
			plan := roomPlan(c, "m")
			c.models["later"] = &ModelRec{Name: "later", Status: "ready"}
			plan.Removals = append(plan.Removals, evictCand{Name: "later", Bytes: 5})
			c.mu.Lock()
			plan.since = c.peekLiveLocked("a").hand + 1
			change(c)
			c.mu.Unlock()
			if err := c.runChatLoad(context.Background(), plan); err == nil || !noTurn(err) {
				t.Errorf("the load: %v (it says nothing about the model on the node)", err)
			}
			wantTold(t, name, g)
		})
	}
}

// A node that cannot be told does not show as removing.
func TestRemovalThatCannotBeSentIsNotShownAsRunning(t *testing.T) {
	for name, conn := range map[string]*nodeConn{"offline": nil, "the send fails": {}} {
		t.Run(name, func(t *testing.T) {
			c := switchCtl(bigCPU(), "")
			c.liveLocked("n").conn = conn
			err := c.removeForRoom(context.Background(), &chatLoadPlan{Node: "n", Removals: []evictCand{{Name: "old"}}})
			if err == nil {
				t.Fatal("no error")
			}
			if op := c.peekLiveLocked("n").op; op != nil && op.State == "removing" {
				t.Errorf("shown as %s", op.State)
			}
		})
	}
}

// Every answer that approves must name the card it is for; a refusal that names one must name the open one.
func TestLateAnswerDoesNotApproveANewerCard(t *testing.T) {
	c := switchCtl(bigCPU(), "")
	c.chats = map[string]*Chat{"c1": {ID: "c1"}}
	post := func(action, id string) int {
		r := httptest.NewRequest("POST", "/api/chats/c1/prompt", strings.NewReader(`{"action":"`+action+`","id":"`+id+`"}`))
		r.SetPathValue("id", "c1")
		w := httptest.NewRecorder()
		c.handleChatPrompt(w, r)
		return w.Code
	}
	ask := func(state string) (id string, answer chan string) {
		answer = make(chan string, 1)
		p := &ChatPrompt{State: state}
		go func() { answer <- c.askChat(context.Background(), "c1", p, testPatience) }()
		waitChatQuestion(t, c, "c1")
		ch := c.getChat("c1")
		for id == "" && !t.Failed() {
			ch.mu.Lock()
			if ch.Prompt == p {
				id = p.ID
				if id == "" {
					t.Error("the card has no id")
				}
			}
			ch.mu.Unlock()
		}
		return id, answer
	}
	first, answer := ask("ask")
	if post("cancel", first) != 200 {
		t.Fatal("cancel refused")
	}
	<-answer
	_, answer = ask("ask")
	for _, action := range []string{"go", "allow_node", "allow_all"} {
		for _, id := range []string{first, ""} {
			if got := post(action, id); got != http.StatusConflict {
				t.Errorf("%s for card %q: %d", action, id, got)
			}
		}
	}
	for _, action := range []string{"cancel", "loaded"} {
		if got := post(action, first); got != http.StatusConflict {
			t.Errorf("%s for the old card: %d", action, got)
		}
	}
	if post("loaded", "") != 200 || <-answer != "loaded" {
		t.Error("a refusal without an id was not taken")
	}
	id, answer := ask("ask")
	if post("go", id) != 200 || <-answer != "go" {
		t.Error("go for the open card was not taken")
	}
}

// Models that cannot be had although their record says "ready".
func TestSourceAskedForWhatCannotBeHad(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	setHFBase(srv.URL)
	defer setHFBase("")
	c, _ := loadFixture(t)
	plan := &chatLoadPlan{Node: "a", Model: "d"}
	// Another node lists the model but serves no peers: the download would come from its source.
	c.nodes["b"] = &NodeRec{ID: "b", Hello: &Hello{Models: []ModelInfo{{Name: "d", Bytes: 100}}}}
	c.liveLocked("b").conn = &nodeConn{}
	if err := c.sourceStillHas(context.Background(), plan); err == nil || noTurn(err) {
		t.Errorf("gone from its source: %v", err)
	}
	c.models["m"].Offline = true
	if err := c.sourceStillHas(context.Background(), &chatLoadPlan{Node: "a", Model: "m"}); err == nil {
		t.Error("its network folder does not answer")
	}
	c.models["d"].Repo = ""
	if err := c.sourceStillHas(context.Background(), plan); err == nil {
		t.Error("nowhere to get it from")
	}
}
