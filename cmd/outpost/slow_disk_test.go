package main

import (
	"cmp"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"outpost/internal/store"
)

// A disk that stalls: a flush that takes seconds on a busy disk, half a minute on one that spins up or retries a bad sector.

// stallDisk makes every flush of a file whose name begins with name wait. reached gets a value when one begins to wait;
// release lets them all go on.
func stallDisk(t *testing.T, name string) (reached chan struct{}, release func()) {
	t.Helper()
	reached, gate := make(chan struct{}, 100), make(chan struct{})
	undo := store.OnFlushInTests(func(path string) {
		if strings.HasPrefix(strings.TrimPrefix(filepath.Base(path), "."), name) {
			select {
			case reached <- struct{}{}:
			default:
			}
			<-gate
		}
	})
	release = sync.OnceFunc(func() { close(gate) })
	t.Cleanup(func() { release(); undo() })
	return reached, release
}

type slowRig struct {
	*accountsRig
	srv *httptest.Server
}

func newSlowRig(t *testing.T) *slowRig {
	t.Helper()
	swap(t, asyncStateWrites, true)
	g := &slowRig{accountsRig: newAccountsRig(t)}
	c := g.c
	c.settings = defaultSettings()
	c.models = map[string]*ModelRec{}
	for _, n := range []string{"tiny", "partial"} {
		c.models[n] = &ModelRec{Name: n, Status: "ready", Files: []ModelFile{{Path: "m.gguf", Bytes: 1}}}
		if err := os.MkdirAll(filepath.Join(c.modelsStoreDir(), n), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	c.models["partial"].Status = "downloading"
	c.templates = []*Template{{ID: "tpl_old", Name: "old one", Owner: adminID}}
	c.loadMessaging()
	c.loadGens()
	g.srv = httptest.NewServer(g.h)
	t.Cleanup(func() { g.srv.Close(); c.flushState() }) // nothing may still write into the folder that is removed next
	return g
}

type slowAnswer struct {
	code int
	body string
}

// send makes the request over a real connection: what matters is when the answer leaves the machine.
func (g *slowRig) send(method, path, body string) chan slowAnswer {
	out := make(chan slowAnswer, 1)
	go func() {
		r, _ := http.NewRequest(method, g.srv.URL+path, strings.NewReader(body))
		r.AddCookie(&http.Cookie{Name: "outpost_session", Value: "sA"})
		resp, err := g.srv.Client().Do(r)
		if err != nil {
			out <- slowAnswer{0, err.Error()}
			return
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		out <- slowAnswer{resp.StatusCode, string(b)}
	}()
	return out
}

// lockFree fails the test when c.mu cannot be had.
func lockFree(t *testing.T, c *Controller) {
	t.Helper()
	got := make(chan struct{})
	go func() { c.mu.Lock(); close(got); c.mu.Unlock() }()
	select {
	case <-got:
	case <-time.After(3 * time.Second): // this long is a broken test for a person looking at a page, too
		t.Fatal("every page waits while the disk stalls")
	}
}

// While one record is being saved on a disk that stalls, everybody else's pages go on, and the person who made the change
// is told that it is done only once it is on disk.
func TestSlowDiskFreezesNoPage(t *testing.T) {
	for _, x := range []struct {
		name, method, path, body string
		file                     string // what stalls
		has, gone                string // what the file holds, or no longer holds, once the answer is there
		page                     string // another page that must go on; "" is /api/me
	}{
		{"settings", "POST", "/api/settings", `{"instance_name":"stalled"}`, "settings.json", "stalled", "", ""},
		{"price of power", "POST", "/api/spending/power-price", `{"price_per_kwh":0.375}`, "settings.json", "0.375", "", ""},
		{"pause all saved tasks", "POST", "/api/schedules/pause", `{"paused":true}`, "settings.json", "paused\": true", "", ""},
		{"new account", "POST", "/api/users", `{"name":"Dee","role":"user"}`, "users.json", "Dee", "", ""},
		{"account changed", "POST", "/api/users/uB", `{"name":"Beatrix"}`, "users.json", "Beatrix", "", ""},
		{"account deleted", "DELETE", "/api/users/uC", ``, "users.json", "", `"uC"`, ""},
		{"sign-in", "POST", "/api/login", `{"name":"Bea","password":"beas password"}`, "sessions.json", `"uB"`, "", ""},
		{"own setting", "POST", "/api/me/prefs", `{"chat_instructions":"be brief"}`, "users.json", "be brief", "", ""},
		{"model pinned", "POST", "/api/models/tiny/pin", `{"pinned":true}`, "model.json", `pinned": true`, "", ""},
		{"model paused", "POST", "/api/models/partial/pause", ``, "model.json", `"paused"`, "", ""},
		{"saved task", "POST", "/api/templates", `{"name":"weekly","request":{"prompt":"sweep"}}`, "templates.json", "sweep", "", ""},
		{"saved task deleted", "DELETE", "/api/templates/tpl_old", ``, "templates.json", "", "tpl_old", ""},
		{"image settings", "POST", "/api/images/settings", `{"retention_days":77}`, "settings.json", "77", "", "/api/images/settings"},
	} {
		t.Run(x.name, func(t *testing.T) {
			g := newSlowRig(t)
			reached, release := stallDisk(t, x.file)
			answer := g.send(x.method, x.path, x.body)
			select {
			case <-reached:
			case a := <-answer:
				t.Fatalf("answered before anything was saved: %d %s", a.code, a.body)
			case <-time.After(testPatience):
				t.Fatal("nothing was saved")
			}
			lockFree(t, g.c)
			if a := waitChan(t, g.send("GET", cmp.Or(x.page, "/api/me"), ""), "another page"); a.code != 200 {
				t.Fatalf("another page: %d %s", a.code, a.body)
			}
			select {
			case a := <-answer:
				t.Fatalf("called done before it was on disk: %d %s", a.code, a.body)
			case <-time.After(50 * time.Millisecond):
			}
			release()
			if a := waitChan(t, answer, "the answer"); a.code != 200 {
				t.Fatalf("%d %s", a.code, a.body)
			}
			var all string
			_ = filepath.Walk(g.c.dataDir, func(p string, fi os.FileInfo, err error) error {
				if err == nil && filepath.Base(p) == x.file {
					b, _ := os.ReadFile(p)
					all += string(b)
				}
				return nil
			})
			if !strings.Contains(all, x.has) || (x.gone != "" && strings.Contains(all, x.gone)) || all == "" {
				t.Fatalf("not on disk when it was called done: %s", all)
			}
		})
	}
}

// The time of a sign-in is kept with the account. Nobody waits for that, whoever signs in included.
func TestSignInWithTheAccountsOnASlowDisk(t *testing.T) {
	g := newSlowRig(t)
	reached, _ := stallDisk(t, "users.json")
	answer := g.send("POST", "/api/login", `{"name":"Bea","password":"beas password"}`)
	waitChan(t, reached, "the save")
	lockFree(t, g.c)
	if a := waitChan(t, answer, "the sign-in"); a.code != 200 {
		t.Fatalf("%d %s", a.code, a.body)
	}
}

// Nothing of a settings change is in effect before it is on disk, also when it waits long for that, and what changed the
// settings meanwhile is kept together with it.
func TestSettingsChangedWhileOneIsBeingSaved(t *testing.T) {
	g := newSlowRig(t)
	c := g.c
	onDisk := func() (s Settings) {
		b, _ := os.ReadFile(c.settingsPath())
		_ = json.Unmarshal(b, &s)
		return s
	}
	reached, release := stallDisk(t, "settings.json")
	answer := g.send("POST", "/api/spending/power-price", `{"price_per_kwh":0.5}`)
	waitChan(t, reached, "the save")
	c.mu.Lock()
	if c.settings.PowerPriceKWh == 0.5 {
		t.Error("a change was in effect before it was on disk")
	}
	c.settings.ModelSharesGone = append(c.settings.ModelSharesGone, ModelShare{})
	c.saveSettingsKeptLocked()
	c.mu.Unlock()
	second := g.send("POST", "/api/schedules/pause", `{"paused":true}`)
	release()
	for _, a := range []slowAnswer{waitChan(t, answer, "the first answer"), waitChan(t, second, "the second answer")} {
		if a.code != 200 {
			t.Fatalf("%d %s", a.code, a.body)
		}
	}
	c.mu.Lock()
	mem := c.settings.clone()
	c.mu.Unlock()
	for where, s := range map[string]Settings{"in memory": mem, "on disk": onDisk()} {
		if s.PowerPriceKWh != 0.5 || len(s.ModelSharesGone) != 1 || !s.SchedulesPaused {
			t.Errorf("%s: a change was lost: price %v, shares %v, paused %v", where, s.PowerPriceKWh, s.ModelSharesGone, s.SchedulesPaused)
		}
	}
}

// A model deleted while its record is being saved stays deleted, and one added under the same name afterwards is saved.
func TestModelDeletedWhileItsRecordIsBeingSaved(t *testing.T) {
	g := newSlowRig(t)
	c := g.c
	reached, release := stallDisk(t, "model.json")
	pin := g.send("POST", "/api/models/tiny/pin", `{"pinned":true}`)
	waitChan(t, reached, "the save")
	del := g.send("DELETE", "/api/models/tiny", "")
	for end := time.Now().Add(testPatience); ; time.Sleep(time.Millisecond) {
		c.mu.Lock()
		gone := c.models["tiny"] == nil
		c.mu.Unlock()
		if gone {
			break
		}
		if time.Now().After(end) {
			t.Fatal("the model could not be deleted while its record was being saved")
		}
	}
	release()
	waitChan(t, pin, "the first answer")
	if a := waitChan(t, del, "the delete"); a.code != 200 {
		t.Fatalf("%d %s", a.code, a.body)
	}
	c.flushState()
	if _, err := os.Stat(filepath.Join(c.modelsStoreDir(), "tiny")); err == nil {
		t.Error("the deleted model's folder came back")
	}
	c.mu.Lock()
	again := &ModelRec{Name: "tiny", Status: "ready", Pinned: true}
	c.models["tiny"] = again
	c.saveModelLocked(again)
	c.mu.Unlock()
	c.modelSavedNow("tiny")
	if _, err := os.Stat(c.modelRecordPath("tiny")); err != nil {
		t.Errorf("a model added again was not saved: %v", err)
	}
}

// Deleting a model of a network folder that adds its models by itself is done once it is on disk that this one is not
// wanted: after a crash it would be added again.
func TestSharedModelDeletedOnASlowDisk(t *testing.T) {
	c, _, _ := shareController(t)
	m := adoptShareModel(t, c)
	c.settings.ModelShares[0].AutoAdd = true
	swap(t, asyncStateWrites, true)
	t.Cleanup(c.flushState)
	reached, release := stallDisk(t, "settings.json")
	w := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		r := httptest.NewRequest("DELETE", "/api/models/"+m.Name, nil)
		r.SetPathValue("name", m.Name)
		c.handleDeleteModel(w, r)
		close(done)
	}()
	waitChan(t, reached, "the save")
	lockFree(t, c)
	select {
	case <-done:
		t.Error("called deleted before it was on disk that the folder must not add it again")
	case <-time.After(50 * time.Millisecond):
	}
	release()
	waitChan(t, done, "the answer")
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if b, _ := os.ReadFile(c.settingsPath()); !strings.Contains(string(b), m.Files[0].Path) {
		t.Errorf("not on disk: %s", b)
	}
}
