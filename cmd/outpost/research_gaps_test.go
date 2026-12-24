package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// Tests that mutation testing (testing/mutate) showed were missing for research answers, comparing two nodes, the
// electricity estimate and the hardware advice.

// answerNode connects a node that answers every job with answer, each on its own; its context ends when the controller
// takes the job back.
func answerNode(t *testing.T, c *Controller, id string, answer func(context.Context, JobDispatch) JobResult) {
	t.Helper()
	conns := make(chan *websocket.Conn, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if conn, err := websocket.Accept(w, r, nil); err == nil {
			conns <- conn
			holdConn(conn)
		}
	}))
	t.Cleanup(srv.Close)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	ws.SetReadLimit(64 << 20)
	c.mu.Lock()
	c.conns[id] = &nodeConn{conn: <-conns}
	c.mu.Unlock()
	go func() {
		stops := map[string]context.CancelFunc{}
		for {
			_, b, err := ws.Read(ctx)
			if err != nil {
				return
			}
			var env Envelope
			json.Unmarshal(b, &env)
			switch env.Type {
			case "job.cancel":
				var jc JobCancel
				json.Unmarshal(env.Body, &jc)
				if stop := stops[jc.JobID]; stop != nil {
					stop()
				}
			case "job.dispatch":
				var jd JobDispatch
				json.Unmarshal(env.Body, &jd)
				jctx, stop := context.WithCancel(ctx)
				stops[jd.JobID] = stop
				go func() {
					res := answer(jctx, jd)
					res.JobID = jd.JobID
					rb, _ := json.Marshal(res)
					c.handleNodeMessage(id, &Envelope{Type: "job.result", Body: rb})
				}()
			}
		}
	}()
}

// jobDone is the result of a job that went well.
func jobDone(out any) JobResult {
	b, _ := json.Marshal(out)
	return JobResult{Status: "succeeded", Output: b}
}

func jobFailed(msg string) JobResult {
	return JobResult{Status: "failed", Error: &ErrInfo{Code: "internal", Message: msg}}
}

// modelNode is answerNode for a node that only answers prompts.
func modelNode(t *testing.T, c *Controller, id string, answer func(context.Context, InferenceSpec) (*InferenceOutput, error)) {
	t.Helper()
	answerNode(t, c, id, func(ctx context.Context, jd JobDispatch) JobResult {
		var spec InferenceSpec
		json.Unmarshal(jd.Spec, &spec)
		out, err := answer(ctx, spec)
		if err != nil {
			return jobFailed(err.Error())
		}
		return jobDone(out)
	})
}

// researchRig is a controller with one free node; answer gives the reply to each kind of request: "plan", "report", or
// "lane <sub-question>".
type researchRig struct {
	c      *Controller
	mu     sync.Mutex
	specs  map[string]InferenceSpec
	stages []string
}

func newResearchRig(t *testing.T, answer func(kind string) (*InferenceOutput, error)) *researchRig {
	t.Helper()
	c := chatController(t)
	c.settings.ChatClusterToolsOff, c.settings.ChatSkillsOff = true, true
	r := &researchRig{c: c, specs: map[string]InferenceSpec{}}
	modelNode(t, c, "n", func(ctx context.Context, spec InferenceSpec) (*InferenceOutput, error) {
		kind := "lane " + spec.Messages[len(spec.Messages)-1].Content
		switch sys := spec.Messages[0].Content; {
		case strings.HasPrefix(sys, "You plan web research"):
			kind = "plan"
		case strings.HasPrefix(sys, "You write a research report"):
			kind = "report"
		}
		r.mu.Lock()
		r.specs[kind] = spec
		r.mu.Unlock()
		return answer(kind)
	})
	return r
}

func (r *researchRig) spec(kind string) InferenceSpec {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.specs[kind]
}

// run does the research and keeps every stage it showed, each once.
func (r *researchRig) run(ctx context.Context, hist ...ChatMessage) (ChatMsg, bool) {
	started := false
	st := &researchState{run: ResearchRun{Stage: "planning"}, liveKey: "x", publish: func(v *ResearchRun) {
		if n := len(r.stages); n == 0 || r.stages[n-1] != v.Stage {
			r.stages = append(r.stages, v.Stage)
		}
	}}
	msg := r.c.runResearch(ctx, st, hist, func() { started = true })
	return msg, started
}

func said(text string) (*InferenceOutput, error) {
	return &InferenceOutput{Text: text, Model: "m", TokensPerSec: 7, FinishReason: "stop"}, nil
}

func TestResearchFromPlanToReport(t *testing.T) {
	r := newResearchRig(t, func(kind string) (*InferenceOutput, error) {
		switch kind {
		case "plan":
			return said(`["What is it?", "Who made it?", "What does it cost?"]`)
		case "report":
			return &InferenceOutput{Text: "It is a boat [1].", Model: "m", TokensPerSec: 7, FinishReason: "length"}, nil
		case "lane Who made it?":
			return nil, errors.New("the node broke")
		}
		return said("- fact for " + kind + " (https://example.org/" + kind[len(kind)-3:len(kind)-1] + ")  ")
	})
	hist := []ChatMessage{{Role: "system", Content: "be nice"}, {Role: "user", Content: "first"}, {Role: "assistant", Content: "too old"},
		{Role: "user", Content: "second"}, {Role: "assistant", Content: "a boat"}, {Role: "user", Content: "third"}, {Role: "user", Content: "What about the Argo?"}}
	msg, started := r.run(context.Background(), hist...)
	if !started || msg.Role != "assistant" || msg.Error != "" || msg.Text != "It is a boat.\n\n…(cut off at the length limit)\n\n*No source was found for what this report says.*" || msg.Node != "gpu-box" || msg.Model != "m" || msg.TPS != 7 {
		t.Errorf("started %v, %+v", started, msg)
	}
	if !slices.Equal(r.stages, []string{"planning", "lanes", "writing", "done"}) {
		t.Errorf("stages %v", r.stages)
	}
	if want := "Research draft: 2 of 3 sub-questions answered on 1 node, 0 searches, 0 pages read."; !strings.HasPrefix(msg.Note, want) {
		t.Errorf("note %q", msg.Note)
	}
	var lanes []string
	for _, l := range msg.Research.Lanes {
		lanes = append(lanes, fmt.Sprint(l.Q, "|", l.Status, "|", l.Node, "|", l.Findings, "|", l.Note))
	}
	if want := []string{"What is it?|done|gpu-box|- fact for lane What is it? (https://example.org/it)|", "Who made it?|failed|gpu-box||internal: the node broke",
		"What does it cost?|done|gpu-box|- fact for lane What does it cost? (https://example.org/st)|"}; !slices.Equal(lanes, want) {
		t.Errorf("%q", lanes)
	}
	// The plan is made from the question and the answers just before it.
	if p := r.spec("plan"); p.Messages[1].Content != "Earlier answer (for context): a boat\n\nQuestion: What about the Argo?" || p.Params.MaxTokens != 600 {
		t.Errorf("%+v", p)
	}
	if l := r.spec("lane What is it?"); !strings.Contains(l.Messages[0].Content, `answers: "What about the Argo?"`) {
		t.Errorf("%+v", l.Messages[0])
	}
	// The lanes here search nothing, so the addresses they name count for nothing (research_test.go has the numbering).
	want := "Question: What about the Argo?\n\nFindings:\n## What is it?\n- fact for lane What is it? (no source)\n\n## What does it cost?\n" +
		"- fact for lane What does it cost? (no source)\n\nNothing was found for:\n- Who made it?\n"
	if p := r.spec("report"); p.Messages[1].Content != want || p.Params.MaxTokens != 2048 {
		t.Errorf("%d %q", p.Params.MaxTokens, p.Messages[1].Content)
	}
	if n := r.c.peekLiveLocked("n").reserved; n != 0 {
		t.Errorf("%d places on the node are still taken", n)
	}
}

// When the plan is no use, the person's own words are searched for, never the text of a document they attached.
func TestResearchKeepsDocumentsFromTheSearch(t *testing.T) {
	r := newResearchRig(t, func(kind string) (*InferenceOutput, error) {
		if kind == "plan" {
			return said("nothing")
		}
		return said("- a fact")
	})
	msg, _ := r.run(context.Background(), ChatMessage{Role: "user", Content: "Document pay.txt: SECRET SALARY\n\nIs this fair?", typed: "Is this fair?"})
	if len(msg.Research.Lanes) != 1 || msg.Research.Lanes[0].Q != "Is this fair?" {
		t.Errorf("%+v", msg.Research.Lanes)
	}
	if l := r.spec("lane Is this fair?"); len(l.Messages) == 0 || strings.Contains(fmt.Sprint(l.Messages), "SECRET") {
		t.Errorf("%+v", l.Messages)
	}
	if !strings.Contains(r.spec("plan").Messages[1].Content, "SECRET") {
		t.Error("the plan does not see the document")
	}
}

func TestResearchThatFails(t *testing.T) {
	for _, x := range []struct {
		name            string
		plan, lane, rep error
		text            string
		want, stage     string
	}{
		{name: "plan", plan: errors.New("no plan today"), want: "no plan today", stage: "failed"},
		{name: "lanes", lane: errors.New("nothing"), want: "no lane found anything to report", stage: "failed"},
		{name: "empty", text: " \n", want: "no lane found anything to report", stage: "failed"},
		{name: "report", text: "- x", rep: errors.New("ran out"), want: "ran out", stage: "failed"},
	} {
		r := newResearchRig(t, func(kind string) (*InferenceOutput, error) {
			switch kind {
			case "plan":
				if x.plan != nil {
					return nil, x.plan
				}
				return said("Is it true?")
			case "report":
				return nil, x.rep
			}
			if x.lane != nil {
				return nil, x.lane
			}
			return said(x.text)
		})
		msg, _ := r.run(context.Background(), ChatMessage{Role: "user", Content: "q"})
		if !strings.Contains(msg.Error, x.want) || msg.Text != "" || msg.Research.Stage != x.stage {
			t.Errorf("%s: %+v %+v", x.name, msg, msg.Research)
		}
		if n := r.c.peekLiveLocked("n").reserved; n != 0 {
			t.Errorf("%s: %d places on the node are still taken", x.name, n)
		}
	}
	// Nobody to ask at all.
	r := newResearchRig(t, func(string) (*InferenceOutput, error) { return said("x") })
	r.c.conns = map[string]*nodeConn{}
	if msg, started := r.run(context.Background(), ChatMessage{Role: "user", Content: "q"}); msg.Error == "" || started {
		t.Errorf("%+v", msg)
	}
}

func TestResearchStoppedHalfway(t *testing.T) {
	for _, late := range []bool{false, true} {
		ctx, cancel := context.WithCancel(context.Background())
		if late {
			ctx, cancel = context.WithTimeout(context.Background(), 400*time.Millisecond)
		}
		r := newResearchRig(t, func(kind string) (*InferenceOutput, error) {
			switch kind {
			case "plan":
				return said("[\"one\",\"two\",\"three\"]")
			case "lane one":
				return said("- found")
			}
			if !late {
				cancel()
			}
			<-ctx.Done()
			return nil, ctx.Err()
		})
		msg, _ := r.run(ctx, ChatMessage{Role: "user", Content: "q"})
		cancel()
		want := "stopped"
		if late {
			want = "the research took longer than " + fmt.Sprint(int(researchTimeout.Minutes())) + " minutes"
		}
		ls := msg.Research.Lanes
		if !strings.HasPrefix(msg.Error, want) || msg.Research.Stage != "stopped" || len(ls) != 3 || ls[0].Status != "done" || ls[0].Findings != "- found" || ls[1].Status == "working" || ls[2].Status == "waiting" {
			t.Errorf("late %v: %q %+v", late, msg.Error, msg.Research)
		}
		if !late && (ls[1].Status != "stopped" || ls[2].Status != "stopped") {
			t.Errorf("%+v", ls)
		}
	}
}

func TestResearchOfAChatIsShownAndCleared(t *testing.T) {
	ch := &Chat{ID: "chat_r"}
	seen := ""
	r := newResearchRig(t, func(kind string) (*InferenceOutput, error) {
		if kind == "report" {
			ch.mu.Lock()
			seen = ch.Research.Stage + " " + ch.Research.Lanes[0].Status
			ch.mu.Unlock()
		}
		return said("Is the sky blue at night?")
	})
	msg := r.c.answerResearch(context.Background(), ch, []ChatMessage{{Role: "user", Content: "q"}}, func() {})
	if seen != "writing done" || ch.Research != nil || msg.Research == nil || msg.Research.Stage != "done" {
		t.Errorf("shown %q, left %+v, kept %+v", seen, ch.Research, msg.Research)
	}
}

// A small model cannot call tools, so one search is made for it and its results are put in the question.
func TestResearchOnASmallModel(t *testing.T) {
	useSearchStubs(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, ddgPage) }))
	r := newResearchRig(t, func(kind string) (*InferenceOutput, error) { return said("- fine") })
	r.c.peekLiveLocked("n").hb.LoadedModel = "tiny-1b"
	text, ws, err := r.c.researchLane(context.Background(), "n", 8192, "the whole question", "go release dates")
	if err != nil || text != "- fine" || ws == nil || ws.searches != 1 {
		t.Fatalf("%q %+v %v", text, ws, err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, spec := range r.specs {
		all := ""
		for _, m := range spec.Messages {
			all += m.Content + "\n"
		}
		if !strings.Contains(all, "Go Release History") || !strings.Contains(all, "go release dates") || spec.Params.MaxTokens != laneMaxOut || len(spec.Tools) != 0 {
			t.Errorf("%+v", spec)
		}
	}
}

func TestSubQuestionsFromAnyAnswer(t *testing.T) {
	long := strings.Repeat("é", 200)
	for in, want := range map[string][]string{
		`Here: [{"question":"A one?"},{"q":"B two?","text":"no"},{"text":"C three?"},{"x":"no"},4]`: {"A one?", "B two?", "C three?"},
		`["a  b","A B","","c"]`:                    {"a b", "c"},
		`["1","2","3","4","5","6","7"]`:            {"1", "2", "3", "4", "5", "6"},
		"1. What is new?\n- Who did it?\nNo.\nso?": {"What is new?", "Who did it?"},
		"] nothing [":                              {"the question"},
		`["` + long + `"]`:                         {strings.Repeat("é", 150) + "…"},
	} {
		if got := parseSubQuestions(in, " the \n question "); !slices.Equal(got, want) {
			t.Errorf("%.80q: %q, want %q", in, got, want)
		}
	}
	n := researchNote(&ResearchRun{Lanes: []ResearchLane{{Status: "done", Node: "a", Searches: 2, Pages: 3}, {Status: "done", Node: "b", Searches: 1, Pages: 1}, {Status: "failed", Node: "a"}, {Status: "stopped"}}})
	if !strings.HasPrefix(n, "Research draft: 2 of 4 sub-questions answered on 2 nodes, 3 searches, 4 pages read.") {
		t.Error(n)
	}
}

func TestComparisonsHaveLimitsAndOwners(t *testing.T) {
	g := newChatRig(t)
	c := g.c
	c.mu.Lock()
	c.liveLocked("m").hb = &Heartbeat{LoadedModel: "other", InferenceRdy: true}
	c.nodes["m"] = &NodeRec{ID: "m", Name: "big-ram"}
	c.mu.Unlock()
	hold := make(chan struct{})
	for _, node := range []string{"n", "m"} {
		modelNode(t, c, node, func(ctx context.Context, spec InferenceSpec) (*InferenceOutput, error) {
			switch spec.Messages[len(spec.Messages)-1].Content {
			case "hold":
				select {
				case <-hold:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			case "break":
				if node == "m" {
					return nil, errors.New("out of memory")
				}
				return &InferenceOutput{Text: "part", FinishReason: "length", Reasoning: "hm"}, nil
			}
			return &InferenceOutput{Text: "ok"}, nil
		})
	}
	start := func(prompt, who string, code int) string {
		var v struct{ ID string }
		json.Unmarshal([]byte(g.want(t, code, "POST", "/api/compare", `{"prompt":"`+prompt+`","nodes":["n","m"]}`, who)), &v)
		return v.ID
	}
	done := func(id string) Compare {
		var v Compare
		waitFor(t, func() bool {
			s := c.compares()
			s.mu.Lock()
			defer s.mu.Unlock()
			v = *s.m[id]
			return v.Done
		})
		return v
	}
	if v := done(start(strings.Repeat("é", maxComparePrompt), "sB", 200)); v.Sides[0].Text != "ok" || v.Sides[0].Model == "" || v.Sides[1].Model != "other" {
		t.Errorf("%+v", v.Sides)
	}
	start(strings.Repeat("é", maxComparePrompt+1), "sB", 400)
	g.want(t, 400, "POST", "/api/compare", `{`, "sB")
	g.want(t, 400, "POST", "/api/compare", `{"prompt":"x","nodes":["n",""]}`, "sB")
	v := done(start("break", "sB", 200))
	if a, b := v.Sides[0], v.Sides[1]; a.Text != "part\n\n…(cut off at the length limit)" || a.Think != "hm" || a.Status != "done" || b.Status != "failed" || !strings.Contains(b.Error, "out of memory") {
		t.Errorf("%+v", v.Sides)
	}
	id := start("hold", "sB", 200)
	g.want(t, 404, "GET", "/api/compare/"+id, "", "sC")
	g.want(t, 404, "DELETE", "/api/compare/"+id, "", "sC")
	g.want(t, 200, "GET", "/api/compare/"+id, "", "sB")
	g.want(t, 200, "DELETE", "/api/compare/"+id, "", "sB")
	for _, s := range done(id).Sides {
		if s.Status != "stopped" || s.Error != "stopped" {
			t.Errorf("%+v", s)
		}
	}
	// Old ones are forgotten, and only so many run at once.
	s := c.compares()
	s.mu.Lock()
	s.m["old"] = &Compare{ID: "old", Created: time.Now().Add(-compareKeep - time.Minute)}
	s.m["kept"] = &Compare{ID: "kept", Done: true, Created: time.Now().Add(-compareKeep + time.Minute)}
	for i := range maxCompares - 1 {
		s.m[fmt.Sprint("busy", i)] = &Compare{Owner: "uB", Created: time.Now()}
	}
	s.mu.Unlock()
	last := start("hold", "sB", 200)
	start("one more", "sB", 400)
	start("someone else's", "sC", 200)
	s.mu.Lock()
	if s.m["old"] != nil || s.m["kept"] == nil {
		t.Error("the wrong comparisons were forgotten")
	}
	s.mu.Unlock()
	close(hold)
	done(last)
}

func TestElectricityRecord(t *testing.T) {
	c := testController(t)
	c.dataDir = t.TempDir()
	c.nodes = map[string]*NodeRec{"a": {ID: "a", Name: "Zed"}, "b": {ID: "b", Name: "Bo"}, "q": {ID: "q", Name: "Quiet"}, "p": {ID: "p", Name: "Alf"}, "off": {ID: "off", Name: "Off"}}
	c.conns = map[string]*nodeConn{"a": {}, "q": {}, "p": {}}
	setHB(c, map[string]*Heartbeat{"a": {PowerW: 100}, "q": {}})
	c.settings.PowerPriceKWh = 2
	now := time.Now()
	day := func(back int) string { return now.AddDate(0, 0, -back).Format("2006-01-02") }
	c.mu.Lock()
	t0 := time.Date(2026, 12, 6, 23, 59, 50, 0, time.Local)
	c.recordEnergyLocked("a", &Heartbeat{PowerW: 3600}, t0)
	c.recordEnergyLocked("a", &Heartbeat{PowerW: 3600}, t0.Add(energyMaxGap)) // 30 Wh, on the next day
	c.recordEnergyLocked("a", &Heartbeat{PowerW: 3600}, t0.Add(2*energyMaxGap+time.Nanosecond))
	c.recordEnergyLocked("a", &Heartbeat{PowerW: 3600}, t0) // the clock was set back
	e := c.energyLocked()
	if fmt.Sprint(e.Days) != "map[2026-12-07:map[a:30]]" {
		t.Errorf("%v", e.Days)
	}
	e.Days["2026-12-05"] = map[string]float64{"b": 500, "gone": 1000}
	e.Days["2026-12-06"] = map[string]float64{"b": 500}
	c.mu.Unlock()
	v := c.energyViewFor("2026-12")
	if fmt.Sprint(v.Nodes) != "[{Bo 1} {removed node 1} {Zed 0.03}]" && fmt.Sprint(v.Nodes) != "[{removed node 1} {Bo 1} {Zed 0.03}]" {
		t.Errorf("%v", v.Nodes)
	}
	if fmt.Sprint(v.Days) != "[{2026-12-05 1.5} {2026-12-06 0.5} {2026-12-07 0.03}]" || math.Abs(v.KWh-2.03) > 1e-9 || math.Abs(v.Cost-4.06) > 1e-9 || !slices.Equal(v.NoSensor, []string{"Alf", "Quiet"}) {
		t.Errorf("%+v", v)
	}
	// Days older than the limit go, but only once the clock can be trusted.
	c.mu.Lock()
	e.Days = map[string]map[string]float64{day(energyKeepDays): {"a": 1}, day(energyKeepDays + 1): {"a": 1}}
	c.mu.Unlock()
	c.saveEnergy()
	if len(e.Days) != 1 && c.clk.settled(time.Now()) || len(e.Days) != 2 && !c.clk.settled(time.Now()) {
		t.Errorf("%v", e.Days)
	}
	// Nothing new, so nothing is written; a damaged file starts again.
	os.Remove(c.energyPath())
	c.saveEnergy()
	if there(c.energyPath()) {
		t.Error("written with nothing new")
	}
	writeAt(t, c.energyPath(), "{")
	c2 := testController(t)
	c2.dataDir = c.dataDir
	c2.loadEnergy()
	c2.mu.Lock()
	c2.recordEnergyLocked("a", &Heartbeat{PowerW: 3600}, t0)
	c2.recordEnergyLocked("a", &Heartbeat{PowerW: 3600}, t0.Add(time.Second))
	c2.mu.Unlock()
	if v := c2.energyViewFor("2026-12"); math.Abs(v.KWh-0.001) > 1e-9 {
		t.Errorf("%+v", v)
	}
}

func TestPowerPrice(t *testing.T) {
	g := newAccountsRig(t)
	price := func(v string, code int) {
		if w := g.call("POST", "/api/spending/power-price", `{"price_per_kwh":`+v+`}`, "sA"); w.Code != code {
			t.Errorf("%s: %d %s", v, w.Code, w.Body)
		}
	}
	for _, v := range []string{"-0.1", "1000.5", "null", `"x"`} {
		price(v, 400)
	}
	price("1000", 200)
	price("0", 200)
	price("0.25", 200)
	if g.c.settings.PowerPriceKWh != 0.25 || !strings.Contains(textAt(filepath.Join(g.c.dataDir, "settings.json")), "0.25") {
		t.Error("the price was not kept")
	}
	repair := breakDisk(t, g.c)
	price("0.5", 500)
	repair()
}

func TestAdviceAmounts(t *testing.T) {
	const gb = int64(1) << 30
	cat := func(gbs ...int64) (out []CatalogEntry) {
		for _, n := range gbs {
			out = append(out, CatalogEntry{ID: fmt.Sprint("m", n), Label: fmt.Sprint("M", n), Bytes: n * gb, Ctx: 4096})
		}
		return out
	}
	show := func(as []Advice) string {
		var b strings.Builder
		for _, a := range as {
			fmt.Fprintln(&b, a.ID, a.Fit, a.AddRAM, a.Node, a.AddVRAM, a.VNode, "|", a.Text)
		}
		return b.String()
	}
	need := func(n int64) int64 { return estimateModelBytes(n*gb, 4096) }
	up := func(b int64) int64 { return (b + gb - 1) / gb }
	two := []advisorNode{{Name: "gpu", VRAM: 8 * gb, RAM: 32 * gb, CanGPU: true, HasCard: true}, {Name: "cpu", RAM: 24 * gb, CanGPU: true}, {Name: "mac", RAM: 16 * gb}}
	// The order is by size, whatever the catalog's; a model that already runs well hides the smaller ones.
	got := show(adviceFor(cat(90, 14, 5), nil, two, 0))
	ram := up((need(90)-8*gb*92/100)*100/75 - 32*gb)
	want := fmt.Sprintf("m14 split 0 gpu %d gpu | Runs on gpu only by spilling from the GPU into RAM, which is slow. About %d GB of GPU memory in gpu would run it fully on a GPU.\n"+
		"m90 no %d gpu %d gpu | Fits no node today. About %d GB more RAM in gpu would let it run, slowly, from memory. About %d GB of GPU memory in gpu would run it fully on a GPU.\n",
		up(need(14)*100/92-8*gb), up(need(14)*100/92-8*gb), ram, up(need(90)*100/92-8*gb), ram, up(need(90)*100/92-8*gb))
	if got != want {
		t.Errorf("got\n%swant\n%s", got, want)
	}
	// Without any GPU a model that runs from RAM needs no advice, and the graphics memory would be a new card.
	cpu := show(adviceFor(cat(5, 90), nil, two[1:], 0))
	ram, card := up(need(90)*100/75-24*gb), up(need(90)*100/92)
	if want := fmt.Sprintf("m90 no %d cpu %d cpu (a new card) | Fits no node today. About %d GB more RAM in cpu would let it run, slowly, from memory. About %d GB of GPU memory in cpu (a new card) would run it fully on a GPU.\n", ram, card, ram, card); cpu != want {
		t.Errorf("got\n%swant\n%s", cpu, want)
	}
	if one := adviceFor(cat(90, 100, 110), nil, two, 2); len(one) != 2 || one[1].ID != "m100" {
		t.Errorf("%+v", one)
	}
	if none := adviceFor(cat(5), nil, two, 0); none == nil || len(none) != 0 {
		t.Errorf("%v", none)
	}
	if ceilGB(1) != 1 || ceilGB(0) != 1 || ceilGB(gb) != 1 || ceilGB(gb+1) != 2 {
		t.Error("whole gigabytes")
	}
	if a := adviceText(Advice{Fit: fitRAM, Node: "cpu"}); a != "Runs on cpu from RAM on the CPU, which is slow." {
		t.Error(a)
	}
	c := &Controller{nodes: map[string]*NodeRec{
		"1": {ID: "1", Name: "beta", KeepFreeVRAMGB: 2, KeepFreeRAMGB: 3, Hello: &Hello{OS: "linux", Arch: "amd64", VulkanAvailable: true, RAMBytes: 32 * uint64(gb), GPUs: []GPUInfo{{Vendor: "nvidia", VRAMBytes: 8 * uint64(gb)}}}},
		"2": {ID: "2", Name: "Alpha", Hello: &Hello{OS: "darwin", Arch: "arm64", RAMBytes: 16 * uint64(gb), GPUs: []GPUInfo{{Vendor: "apple", VRAMBytes: 16 * uint64(gb)}}}},
		"3": {ID: "3", Name: "never seen"}}}
	ns := c.advisorNodesLocked()
	if len(ns) != 2 || ns[0].Name != "Alpha" || ns[0].CanGPU || ns[0].HasCard || ns[1].Name != "beta" || !ns[1].CanGPU || !ns[1].HasCard || ns[1].VRAM != 6*gb || ns[1].RAM != 29*gb {
		t.Errorf("%+v", ns)
	}
}
