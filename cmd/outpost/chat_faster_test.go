package main

import (
	"context"
	"testing"
	"time"
)

// gpu-box "n" has a general model at 51 tokens a second, coder-box "n2" the coding model without a graphics card at 7:
// the lab's project chat that got every answer from the slow one.
func TestSlowNodeGivesWay(t *testing.T) {
	old := chatAffinityWait
	defer func() { chatAffinityWait = old }()
	chatAffinityWait = 300 * time.Millisecond
	c, _ := needRig(t, coderModel)
	c.models[generalModel].Tier, c.models[coderModel].Tier = "large", "large"
	speeds := func(fast, slow float64) {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.nodes["n"].Bench = &NodeBench{Model: generalModel, TokPerSec: fast, PromptTPS: 200}
		c.nodes["n2"].Bench = &NodeBench{Model: coderModel, TokPerSec: slow}
	}
	c.chats["c1"] = &Chat{ID: "c1"}
	check := func(what, need, pref, last string, prompt int, want string) {
		t.Helper()
		model := coderModel
		if last == "n" {
			model = generalModel
		}
		c.noteChatNode("c1", last, model, prompt)
		id, err := c.acquireChatNode(context.WithValue(t.Context(), chatNeedKey{}, need), "c1", pref, nil, nil, time.Second)
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		c.releaseNode(id)
		if id != want {
			t.Errorf("%s: answered on %s, want %s", what, id, want)
		}
	}

	speeds(51, 7)
	check("a new coding chat", needCoding, "auto", "", 0, "n")
	check("a coding follow-up of a chat on the slow node", needCoding, "auto", "n2", 5000, "n")
	check("a general follow-up", needGeneral, "auto", "n2", 5000, "n")
	check("a chat too long to read again", needCoding, "auto", "n2", 200_000, "n2")
	check("a pinned node", needCoding, "n2", "", 0, "n2")
	check("a picked model", needGeneral, chatModelPref+coderModel, "", 0, "n2")

	speeds(12, 7)
	check("nodes of like speed", needCoding, "auto", "", 0, "n2")
	speeds(120, 30)
	check("a node that is not slow", needCoding, "auto", "", 0, "n2")
	speeds(51, 0)
	check("a speed not measured", needCoding, "auto", "", 0, "n2")

	speeds(51, 7)
	c.models[generalModel].Tier = "small"
	check("a weaker model", needCoding, "auto", "", 0, "n2")
	c.models[generalModel].Tier = "large"

	c.mu.Lock()
	c.settings.Roles = []RoleCfg{{Role: needRole(needCoding), Model: coderModel}}
	c.mu.Unlock()
	check("the model chosen for coding", needCoding, "auto", "", 0, "n2")
	c.mu.Lock()
	c.settings.Roles = nil
	c.mu.Unlock()

	// The fast node is busy: the slow one answers, after no more than the usual short wait.
	if !c.tryReserve("n") {
		t.Fatal("reserve")
	}
	check("the fast node busy", needCoding, "auto", "", 0, "n2")
	check("the fast node busy, general", needGeneral, "auto", "n2", 5000, "n2")
	c.releaseNode("n")

	// The slow node has the bigger file, so it stands first among the nodes: speed still decides.
	c.models[coderModel].BytesTotal, c.models[generalModel].BytesTotal = 40<<30, 20<<30
	check("a first pick beside a bigger slow model", needGeneral, "auto", "", 0, "n")

	// A third node with a tiny model: it must not get the message while the fast node is busy and the slow one free.
	const tiny = "tiny-0.5b"
	c.models[tiny] = &ModelRec{Name: tiny, BytesTotal: 1 << 29}
	c.models[tiny].Tier = "small"
	c.mu.Lock()
	c.liveLocked("n3").hb = &Heartbeat{LoadedModel: tiny, InferenceRdy: true}
	c.liveLocked("n3").conn = c.liveLocked("n").conn
	c.nodes["n3"] = &NodeRec{ID: "n3", Name: "tiny-box"}
	c.mu.Unlock()
	if !c.tryReserve("n") {
		t.Fatal("reserve")
	}
	check("three nodes, the fast one busy", needGeneral, "auto", "", 0, "n2")
	c.releaseNode("n")

	// Another coding model that is busy: no waiting for it while the fast general model is free.
	c.mu.Lock()
	c.liveLocked("n3").hb = &Heartbeat{LoadedModel: coderModel, InferenceRdy: true}
	c.mu.Unlock()
	if !c.tryReserve("n3") {
		t.Fatal("reserve")
	}
	chatAffinityWait = time.Hour
	check("the other coding node busy", needCoding, "auto", "", 0, "n")
	c.releaseNode("n3")
	chatAffinityWait = 300 * time.Millisecond

	// A node that lost its graphics card does not give way to one that is slow itself.
	c.mu.Lock()
	delete(c.lives, "n3")
	c.nodes["n2"].Hello = &Hello{GPUTrouble: "the driver is not working"}
	c.liveLocked("n2").hb.RunsWithoutGPU = true
	c.mu.Unlock()
	speeds(2, 0)
	check("a lost card beside a very slow node", needCoding, "auto", "", 0, "n2")
	speeds(51, 0)
	check("a lost card beside a fast node", needCoding, "auto", "", 0, "n")
}
