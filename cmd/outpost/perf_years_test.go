//go:build perf

package main

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// yearsSize is how much a data folder holds that has been in use for years.
type yearsSize struct {
	Chats     int // short ones, in the mix yearsChat makes: most archived, a quarter in projects
	LongChats int // of LongMsgs messages each
	LongMsgs  int
	Tasks     int
	Projects  int
	Files     int // in each project's folder
	Stashes   int
	Passages  int // in each stash
	Nodes     int
}

var yearsFull = yearsSize{Chats: 8000, LongChats: 4, LongMsgs: 4000, Tasks: 5000, Projects: 60, Files: 150, Stashes: 12, Passages: 2000, Nodes: 10}

// yearsGen writes a data folder. The same seed gives the same folder, so two runs compare.
type yearsGen struct {
	t     *testing.T
	dir   string
	r     *rand.Rand
	zipf  *rand.Zipf
	words []string
	now   time.Time
	n     int
}

func newYearsGen(t *testing.T, dir string) *yearsGen {
	g := &yearsGen{t: t, dir: dir, r: rand.New(rand.NewSource(1)), now: time.Now()}
	for i := 0; i < 6000; i++ {
		b := make([]byte, 2+g.r.Intn(9))
		for j := range b {
			b[j] = "etaoinshrdlucmfwypvbgkqjxz"[min(g.r.Intn(26), g.r.Intn(26))]
		}
		g.words = append(g.words, string(b))
	}
	g.zipf = rand.NewZipf(g.r, 1.1, 8, uint64(len(g.words)-1)) // a few words often, most of them rarely, as in real text
	return g
}

func (g *yearsGen) text(n int) string {
	var b strings.Builder
	for b.Len() < n {
		switch g.r.Intn(40) {
		case 0:
			b.WriteString(".\n\n")
		case 1, 2, 3:
			b.WriteString(". ")
		default:
			b.WriteByte(' ')
		}
		b.WriteString(g.words[g.zipf.Uint64()])
	}
	return strings.TrimLeft(b.String(), ". \n")
}

func (g *yearsGen) id(prefix string, at time.Time) string {
	g.n++
	return fmt.Sprintf("%s_%013x%012x", prefix, at.UnixMilli(), g.n)
}

func (g *yearsGen) put(b []byte, parts ...string) {
	p := filepath.Join(append([]string{g.dir}, parts...)...)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		g.t.Fatal(err)
	}
	if err := os.WriteFile(p, b, 0o600); err != nil {
		g.t.Fatal(err)
	}
}

func (g *yearsGen) putJSON(v any, parts ...string) {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		g.t.Fatal(err)
	}
	g.put(b, parts...)
}

// ago is a moment in the last five years, spread evenly over i of n.
func (g *yearsGen) ago(i, n int) time.Time {
	return g.now.Add(-time.Duration(float64(5*365*24*time.Hour) * float64(n-i) / float64(n+1)))
}

func (g *yearsGen) chat(at time.Time, msgs int) *Chat {
	ch := &Chat{ID: g.id("chat", at), Title: g.text(35), Node: "auto", Created: at, Updated: at.Add(time.Hour)}
	for i := 0; i < msgs; i++ {
		m := ChatMsg{ID: g.id("m", at), Role: "user", Text: g.text(40 + g.r.Intn(300)), At: at.Add(time.Duration(i) * time.Minute)}
		if i%2 == 1 {
			m.Role, m.Text, m.Node, m.Model = "assistant", g.text(200+g.r.Intn(2400)), "node3", "qwen3-coder-30b-a3b-q4km"
			m.TPS, m.Prompt, m.Cached = 31.4, 2200, 1800
			if g.r.Intn(3) == 0 {
				m.Think, m.ThinkS = g.text(1500), 12
			}
		}
		ch.Messages = append(ch.Messages, m)
	}
	return ch
}

func (g *yearsGen) task(at time.Time) *Task {
	end := at.Add(20 * time.Minute)
	t := &Task{ID: g.id("task", at), Prompt: g.text(400), Title: g.text(40), Status: "done", Planner: "node:n1", Review: true, TestStatus: "passed",
		TestOutput: g.text(3000), Created: at, Approved: &at, Ended: &end, Round: 1 + g.r.Intn(3), ResultBytes: 40000, Subtasks: []*SubtaskState{}}
	if g.r.Intn(10) == 0 {
		t.Status, t.Error, t.TestStatus = "failed", g.text(200), "failing"
	}
	if g.r.Intn(4) == 0 {
		t.CostUSD, t.ClaudeCalls = 0.12, 4
	}
	p := &Plan{Title: t.Title, Summary: g.text(300), Language: "go", TestCommand: "go test ./..."}
	for i := 0; i < 5; i++ {
		id := fmt.Sprintf("s%d", i+1)
		p.Subtasks = append(p.Subtasks, PlanSubtask{ID: id, Title: g.text(40), Files: []string{fmt.Sprintf("pkg/file%d.go", i)}, DependsOn: []string{}, Instructions: g.text(500), Difficulty: "normal"})
		t.Subtasks = append(t.Subtasks, &SubtaskState{ID: id, Status: "done", Node: "n1", NodeName: "node01", Attempts: 1, TokPerSec: 30, Started: &at, Ended: &end})
	}
	t.Plan = p
	for i := 0; i < 80+g.r.Intn(120); i++ {
		t.Events = append(t.Events, TaskEvent{Time: at, Level: "info", Text: g.text(90)})
	}
	for r := 1; r <= t.Round; r++ {
		t.Messages = append(t.Messages,
			TaskMessage{ID: g.id("m", at), Time: at, Role: "user", Kind: "text", Text: g.text(300), Round: r},
			TaskMessage{ID: g.id("m", at), Time: at, Role: "assistant", Kind: "plan", Plan: p, Round: r},
			TaskMessage{ID: g.id("m", at), Time: end, Role: "assistant", Kind: "result", Text: g.text(500), Files: []string{"pkg/file0.go"}, Round: r})
	}
	return t
}

// write fills the folder.
func (g *yearsGen) write(sz yearsSize) {
	users := []string{"", "", "", "u_ann", "u_ben", "u_cat"} // half of everything is the admin's
	var projects []*Project
	someProject := func() *Project { // a third of all project work is in the oldest project
		return projects[g.r.Intn(len(projects))*min(1, g.r.Intn(3))]
	}
	for i := 0; i < sz.Projects; i++ {
		at := g.ago(i, sz.Projects)
		p := &Project{Schema: projectSchema, ID: g.id("proj", at), Name: g.text(20), Created: at, Instructions: g.text(300)}
		projects = append(projects, p)
		for f := 0; f < sz.Files; f++ {
			g.put([]byte(g.text(3000)), "projects", p.ID, "repo", fmt.Sprintf("pkg%d", f%12), fmt.Sprintf("file%d.go", f))
		}
	}
	png := make([]byte, 150000)
	for i := 0; i < sz.Chats; i++ {
		ch := g.chat(g.ago(i, sz.Chats), 2+2*g.r.Intn(10))
		ch.Owner = users[g.r.Intn(len(users))]
		if len(projects) > 0 && i%4 == 0 {
			p := someProject()
			if ch.Owner, ch.ProjectID = "", p.ID; p.ConvChatID == "" {
				p.ConvChatID = ch.ID
			} else {
				ch.ParentID = p.ConvChatID
			}
		}
		ch.Archived = i < sz.Chats*9/10 && (len(projects) == 0 || i%4 != 0)
		if i%16 == 1 {
			g.r.Read(png)
			g.put(png, "chats", ch.ID+"-images", "a.png")
			ch.Messages[0].Images = []string{"a.png"}
		}
		g.putJSON(ch, "chats", ch.ID+".json")
	}
	for i := 0; i < sz.LongChats; i++ {
		ch := g.chat(g.now.Add(-time.Duration(i+2)*24*time.Hour), sz.LongMsgs)
		ch.Title = fmt.Sprintf("Long chat %d", i+1)
		g.putJSON(ch, "chats", ch.ID+".json")
	}
	for i := range projects {
		g.putJSON(projects[i], "projects", projects[i].ID, "project.json")
	}
	for i := 0; i < sz.Tasks; i++ {
		t := g.task(g.ago(i, sz.Tasks))
		if len(projects) > 0 && i%2 == 0 {
			t.ProjectID = someProject().ID
		} else {
			t.Owner = users[g.r.Intn(len(users))]
			for f := 0; f < 8; f++ {
				g.put([]byte(g.text(2500)), "tasks", t.ID, "repo", "pkg", fmt.Sprintf("file%d.go", f))
			}
		}
		for r := 1; r <= t.Round; r++ {
			g.put([]byte(g.text(2500)), "tasks", t.ID, "rounds", fmt.Sprint(r), "orig", "pkg", "file0.go")
			g.put([]byte(`{"files":{"pkg/file0.go":"modified"}}`), "tasks", t.ID, "rounds", fmt.Sprint(r), "manifest.json")
		}
		g.putJSON(t, "tasks", t.ID, "task.json")
		g.putJSON(t, "tasks", t.ID, "task.json.bak")
	}
	for i := 0; i < sz.Stashes; i++ {
		at := g.ago(i, sz.Stashes)
		s := &Stash{ID: g.id("stash", at), Name: g.text(15), Model: "nomic-embed-text-v1.5-q8", Dim: 768, Created: at, Updated: at}
		res := &Resource{ID: g.id("res", at), Name: "notes.txt", Kind: "text", Bytes: int64(sz.Passages) * 1000, Passages: sz.Passages, Status: resReady, Added: at, File: "notes.txt"}
		s.Resources = []*Resource{res}
		var ps []Passage
		var all strings.Builder
		for n := 0; n < sz.Passages; n++ {
			ps = append(ps, Passage{Res: res.ID, N: n + 1, Text: g.text(1000)})
			all.WriteString(ps[n].Text)
		}
		vecs := make([]byte, 4*768*sz.Passages)
		g.r.Read(vecs)
		for n := 3; n < len(vecs); n += 4 {
			vecs[n] = 0x3c // small numbers, never NaN
		}
		b, _ := json.Marshal(ps)
		g.put(b, "stash", s.ID, "passages.json")
		g.put(vecs, "stash", s.ID, "vectors.bin")
		g.put([]byte(all.String()), "stash", s.ID, "files", "notes.txt")
		g.putJSON(s, "stash", s.ID, "stash.json")
	}
	var nodes []*NodeRec
	hist, daily := map[string][]savedPoint{}, map[string][]savedPoint{}
	for i := 0; i < sz.Nodes; i++ {
		h := perfHello(i)
		id := fmt.Sprintf("n%d", i)
		nodes = append(nodes, &NodeRec{ID: id, Name: h.Hostname, KeyHash: id, Added: g.ago(i, sz.Nodes), Hello: &h})
		nh := &nodeHist{}
		for k := histCoarsePoints; k > 0; k-- {
			nh.add(g.now.Add(-time.Duration(k)*histCoarseStep), histPoint{CPU: 12.5, RAM: 40, GPU: 3, VRAM: 60, Temp: 51, TPS: 30, FT: 1, PP: 400})
		}
		hist[id], daily[id] = toSaved(nh.coarse), toSaved(nh.daily)
	}
	g.putJSON(nodes, "nodes.json")
	b, _ := json.Marshal(map[string]any{"nodes": hist, "daily": daily})
	g.put(b, "nodehist.json")
	var audit strings.Builder
	for audit.Len() < auditMax {
		b, _ := json.Marshal(auditEntry{T: g.now, User: "admin", UserID: adminID, IP: "192.0.2.7", Action: "login", Detail: g.text(60)})
		audit.Write(append(b, '\n'))
	}
	g.put([]byte(audit.String()), "audit.log")
	g.put([]byte(audit.String()), "audit.log.1")
}

// TestWriteYearsFolder writes the folder to OUTPOST_YEARS_DIR, to start a real controller on it by hand.
// OUTPOST_YEARS_PART=5 writes a fifth of it (about one year).
func TestWriteYearsFolder(t *testing.T) {
	dir := os.Getenv("OUTPOST_YEARS_DIR")
	if dir == "" {
		t.Skip("OUTPOST_YEARS_DIR is not set")
	}
	sz := yearsFull
	if part, _ := strconv.Atoi(os.Getenv("OUTPOST_YEARS_PART")); part > 1 {
		sz.Chats, sz.Tasks, sz.Projects, sz.Stashes = sz.Chats/part, sz.Tasks/part, max(1, sz.Projects/part), max(1, sz.Stashes/part)
		sz.LongChats, sz.LongMsgs = 1, sz.LongMsgs/part
	}
	newYearsGen(t, dir).write(sz)
}

// TestControllerWithYearsOfData loads such a folder and times what a person waits for. The limits are about five times
// what a 4-core cloud machine needs, so they catch work that grows with the square of the data, not a slow runner.
// The browser's half is testing/e2e/yearsdata.py.
func TestControllerWithYearsOfData(t *testing.T) {
	c := perfController(t)
	c.dataDir = t.TempDir()
	newYearsGen(t, c.dataDir).write(yearsFull)
	timed := func(what string, limit time.Duration, f func()) {
		t.Helper()
		t0 := time.Now()
		f()
		d := time.Since(t0)
		t.Logf("%-34s %8v (limit %v)", what, d.Round(100*time.Microsecond), limit)
		if d > limit {
			t.Errorf("%s took %v, limit %v", what, d, limit)
		}
	}
	timed("load projects, chats and tasks", 12*time.Second, func() { c.loadProjects(); c.loadChats(); c.loadTasks() })
	if len(c.chats) != yearsFull.Chats+yearsFull.LongChats || len(c.tasks) != yearsFull.Tasks || len(c.projects) != yearsFull.Projects {
		t.Fatalf("loaded %d chats, %d tasks, %d projects", len(c.chats), len(c.tasks), len(c.projects))
	}
	timed("load the stashes", 3*time.Second, func() {
		if n := len(c.stashAll()); n != yearsFull.Stashes {
			t.Fatalf("loaded %d stashes", n)
		}
	})
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	t.Logf("live heap %d MB", m.HeapAlloc>>20)
	if m.HeapAlloc > 1200<<20 {
		t.Errorf("live heap is %d MB, limit 1200", m.HeapAlloc>>20)
	}
	admin := c.users[0]
	timed("one pushed state", 250*time.Millisecond, func() { c.stateParts(admin) })
	timed("search every chat and task", 2*time.Second, func() { c.search(admin.ID, "th") })
	var long *Chat
	for _, ch := range c.chats {
		if len(ch.Messages) == yearsFull.LongMsgs {
			long = ch
		}
	}
	timed("open a long chat", 500*time.Millisecond, func() {
		r := httptest.NewRequest("GET", "/", nil)
		r.SetPathValue("id", long.ID)
		w := httptest.NewRecorder()
		if c.handleGetChat(w, r); w.Code != 200 || w.Body.Len() < 1<<20 {
			t.Fatalf("status %d, %d bytes", w.Code, w.Body.Len())
		}
	})
	timed("save a long chat", time.Second, func() { long.mu.Lock(); long.saveLocked(); long.mu.Unlock() })
}
