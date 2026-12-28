package main

// Sealed apps: other people's assistants that Outpost installs and runs, Hermes and OpenClaw, under Settings →
// Integrations. An admin installs one with one button; Outpost then keeps it up to date by itself, apart from its own
// releases, and gives every account a copy of its own, opened from the sidebar with the Outpost sign-in.
//
//   - sealed_hermes.go and sealed_openclaw.go say what is different about each app; everything else is the same for both.
//   - sealed_install.go downloads the makers' own image and unpacks it, without a container engine; updates and the way back.
//   - sealed_run.go runs one copy per account as a sealed-off systemd unit and is its only way out: the models and the
//     MCP server of this controller as that account, and public internet addresses.
//   - sealed_box.go is the small part of Outpost that runs inside the seal and passes connections on.
//   - sealed_web.go serves each person their own copy on a port of the app's own.
//
// Whoever opens such an app can run commands in it. So nobody but its account reaches it, and what it can do is what
// that account can do through the MCP server and the model API, nothing more.
//
// sealedApp.mu is a leaf: no other lock is taken while it is held.

import (
	"cmp"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"outpost/internal/netguard"
	"outpost/internal/ociimage"
)

// sealedKind is what is different about one app. Never changed.
type sealedKind struct {
	ID       string // names its folder, its units and its place in the API
	Name     string
	Registry string // where the makers' image is
	Image    string
	Tag      string
	Port     int    // of its web page. Its own: to a browser another port is another origin (sealed_web.go)
	UIDs     int    // its accounts' system accounts are numbered from here, apart from those of other apps
	Format   string // goes up when a box that an older Outpost started must be started again: other sockets, rules or settings
	Program  string // a file that is in the image when it is packed as this Outpost expects
	Host     string // what every copy takes for its address, whatever name the person used
	Ready    string // answers 200 once the app is up
	MinCtx   int    // the context it needs of a model
	SkillDir string // where it looks for skills, below its home

	RegistryEnv, PortEnv string // environment variables that change Registry and Port

	version func(root *os.Root, im *ociimage.Image) string // what the version calls itself, "" when it does not say
	managed func() (name string, body []byte)              // a settings file beside the sockets, nil for none
	launch  func(v *sealedVersion, token string) sealedLaunch
	sign    func(h http.Header, token string) // makes a request to its web page one from its owner
}

var sealedKinds = []*sealedKind{hermesKind, openclawKind}

type sealedVersion struct {
	ID    string    `json:"id"`   // the folder's name, from the image's digest
	Name  string    `json:"name"` // what the app calls itself: 1.1.1
	Built time.Time `json:"built"`
	Env   []string  `json:"env,omitempty"` // what the image sets for its programs
}

type sealedAccount struct {
	N      int       `json:"n"`     // names its folders and its system account; never given to somebody else
	Token  string    `json:"token"` // opens this copy's web page, where the app asks for one; only Outpost's proxy sends it
	Opened time.Time `json:"opened"`
	Zone   string    `json:"zone,omitempty"` // the person's time zone, from their browser (sealed_zone.go)
}

// sealedState is saved as <the app>/state.json.
type sealedState struct {
	On       bool                      `json:"on"`
	NoAuto   bool                      `json:"no_auto,omitempty"`
	Version  *sealedVersion            `json:"version,omitempty"`
	Prev     *sealedVersion            `json:"prev,omitempty"`
	Bad      string                    `json:"bad,omitempty"` // a version that did not start here: not tried again by itself
	Checked  time.Time                 `json:"checked"`
	CheckErr string                    `json:"check_err,omitempty"`
	Newer    bool                      `json:"newer,omitempty"`
	Accounts map[string]*sealedAccount `json:"accounts,omitempty"`
	LastN    int                       `json:"last_n"`
}

// sealedJob is an installation or update under way, or how the last one failed.
type sealedJob struct {
	Step  string `json:"step"` // what it is doing, for the page
	Done  int64  `json:"done"`
	Total int64  `json:"total"`
	Err   string `json:"error,omitempty"`
}

type sealedApp struct {
	kind    *sealedKind
	c       *Controller
	mu      sync.Mutex
	dir     string // "" until load
	st      sealedState
	job     *sealedJob
	working bool                   // an installation, update or removal is under way
	doing   atomic.Pointer[string] // the two above in words (underWay), for those who must not wait for mu
	on      atomic.Bool            // onNow as last saved, likewise
	boxes   map[string]*sealedBox
	sizes   map[string]int64 // what each account's home holds, as last measured (measure)
	webErr  string           // why the web page's port could not be opened
	web     *http.Server     // only the loop uses it
	wake    wakeup
	turn    sync.Mutex // one start or stop of units at a time; taken before mu
	host    sealedHost // the machine's part, replaced in tests
}

func (c *Controller) loadSealed() {
	if c.sealed == nil {
		for _, k := range sealedKinds {
			c.sealed = append(c.sealed, &sealedApp{kind: k, c: c})
		}
	}
	for _, h := range c.sealed {
		h.load()
	}
}

// sealedApp is the app with this id, nil when there is none. c.sealed is made once, before anything reads it.
func (c *Controller) sealedApp(id string) *sealedApp {
	for _, h := range c.sealed {
		if h.kind.ID == id {
			return h
		}
	}
	return nil
}

func (h *sealedApp) load() {
	dir := filepath.Join(h.c.dataDir, h.kind.ID)
	var st sealedState
	_ = h.c.loadList(h.kind.Name, filepath.Join(dir, "state.json"), "Install "+h.kind.Name+" again under Settings → Integrations.", decodeInto(&st))
	if st.Accounts == nil {
		st.Accounts = map[string]*sealedAccount{}
	}
	for id, a := range st.Accounts {
		if a == nil || a.N <= 0 || a.Token == "" {
			delete(st.Accounts, id)
			continue
		}
		st.LastN = max(st.LastN, a.N)
	}
	for _, d := range []string{"home", "box"} { // after a damaged state.json: never somebody else's folder
		ents, _ := os.ReadDir(filepath.Join(dir, d))
		for _, e := range ents {
			if n, err := strconv.Atoi(e.Name()); err == nil {
				st.LastN = max(st.LastN, n)
			}
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.dir, h.st, h.boxes, h.sizes = dir, st, map[string]*sealedBox{}, map[string]int64{}
	h.shownLocked()
	if h.host == nil {
		h.host = systemdHost{}
	}
}

func (h *sealedApp) saveLocked() error {
	if err := os.MkdirAll(h.dir, 0o700); err != nil {
		return err
	}
	defer h.shownLocked()
	b, _ := json.MarshalIndent(h.st, "", " ")
	return keepFile(h.kind.Name, filepath.Join(h.dir, "state.json"), b, 0o600, keepNoOld)
}

// port is the port of the web page.
func (h *sealedApp) port() int {
	if n, err := strconv.Atoi(os.Getenv(h.kind.PortEnv)); err == nil && n > 0 && n < 65536 {
		return n
	}
	return h.kind.Port
}

// accountLocked is the account's record, made at the first use.
func (h *sealedApp) accountLocked(uid string) (*sealedAccount, error) {
	if a := h.st.Accounts[uid]; a != nil {
		return a, nil
	}
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return nil, err
	}
	h.st.LastN++
	a := &sealedAccount{N: h.st.LastN, Token: hex.EncodeToString(b)}
	h.st.Accounts[uid] = a
	return a, h.saveLocked()
}

func (h *sealedApp) onNow() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.st.On && h.st.Version != nil
}

// shownLocked notes what sealedForStateLocked tells, which must not wait for h.mu: it is held while the app's state is
// saved. h.mu must be held.
func (h *sealedApp) shownLocked() { h.on.Store(h.st.On && h.st.Version != nil) }

// sealedForStateLocked is what every signed-in page is told: which buttons to show, and where they lead. c.mu must be held.
func (c *Controller) sealedForStateLocked() []map[string]any {
	most := -1
	out := []map[string]any{}
	for _, h := range c.sealed {
		if !h.on.Load() {
			continue
		}
		if most < 0 {
			most = 0
			for id := range c.nodes {
				if hb := c.peekLiveLocked(id).hb; c.peekLiveLocked(id).conn != nil && hb != nil && hb.LoadedModel != "" && !hb.Paused {
					most = max(most, c.nodeCtxLocked(id))
				}
			}
		}
		out = append(out, map[string]any{"id": h.kind.ID, "name": h.kind.Name, "port": h.port(), "needs_ctx": h.kind.MinCtx, "most_ctx": most})
	}
	return out
}

// ---- routes ----

func (c *Controller) sealedRoutes(mux *http.ServeMux) {
	of := func(f func(*sealedApp, http.ResponseWriter, *http.Request)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if h := c.sealedApp(r.PathValue("app")); h != nil {
				f(h, w, r)
				return
			}
			writeJSON(w, 404, map[string]string{"error": "there is no such app"})
		}
	}
	mux.HandleFunc("GET /api/apps/{app}", c.auth(of((*sealedApp).handleGet)))
	mux.HandleFunc("POST /api/apps/{app}/restart", c.auth(of((*sealedApp).handleRestart)))
	mux.HandleFunc("POST /api/apps/{app}/install", c.authSession(of((*sealedApp).handleInstall)))
	mux.HandleFunc("POST /api/apps/{app}/check", c.authSession(of((*sealedApp).handleCheck)))
	mux.HandleFunc("POST /api/apps/{app}/settings", c.authSession(of((*sealedApp).handleSettings)))
	mux.HandleFunc("DELETE /api/apps/{app}", c.authSession(of((*sealedApp).handleRemove)))
	mux.HandleFunc("POST /api/apps/{app}/accounts/{id}/restart", c.authSession(of((*sealedApp).handleRestart)))
	mux.HandleFunc("DELETE /api/apps/{app}/accounts/{id}", c.authSession(of((*sealedApp).handleForget)))
}

type sealedAccountView struct {
	ID     string     `json:"id"`
	Name   string     `json:"name"`
	State  string     `json:"state"` // "", starting, running, failed, stopped
	Error  string     `json:"error,omitempty"`
	Opened *time.Time `json:"opened,omitempty"`
	Bytes  int64      `json:"bytes"`
}

func (h *sealedApp) handleGet(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, h.view(h.c.me(r)))
}

func (h *sealedApp) view(u *User) map[string]any {
	why := h.host.missing(h.kind.Name)
	h.c.mu.Lock()
	users := []*User{}
	for _, x := range h.c.users {
		if x.ID == u.ID || u.isAdmin() {
			y := *x
			users = append(users, &y)
		}
	}
	h.c.mu.Unlock()
	if len(users) == 0 {
		users = append(users, u)
	}
	accounts := []sealedAccountView{}
	h.mu.Lock()
	out := map[string]any{"on": h.st.On && h.st.Version != nil, "port": h.port(), "web_error": h.webErr}
	for _, x := range users {
		v := sealedAccountView{ID: x.ID, Name: x.Name}
		if a := h.st.Accounts[x.ID]; a != nil {
			if u.isAdmin() {
				v.Bytes = h.sizes[x.ID]
			}
			if !a.Opened.IsZero() {
				t := a.Opened
				v.Opened, v.State = &t, "stopped"
			}
			if b := h.boxes[x.ID]; b != nil {
				v.State, v.Error = b.stateNow()
			}
		}
		accounts = append(accounts, v)
	}
	if u.isAdmin() {
		out["missing"], out["local_only"] = why, netguard.On()
		out["version"], out["prev"], out["auto"] = nil, nil, !h.st.NoAuto
		if v := h.st.Version; v != nil {
			out["version"] = map[string]any{"name": v.Name, "built": v.Built}
		}
		if v := h.st.Prev; v != nil {
			out["prev"] = map[string]any{"name": v.Name, "built": v.Built}
		}
		out["checked"], out["check_error"], out["newer"], out["working"] = h.st.Checked, h.st.CheckErr, h.st.Newer, h.working
		if h.job != nil {
			j := *h.job
			out["job"] = j
		}
	}
	h.mu.Unlock()
	if u.isAdmin() {
		out["free"] = diskFree(h.c.dataDir)
	}
	slices.SortFunc(accounts, func(a, b sealedAccountView) int { return cmp.Compare(a.Name, b.Name) })
	out["accounts"] = accounts
	return out
}

func (h *sealedApp) handleSettings(w http.ResponseWriter, r *http.Request) {
	var req struct {
		On   *bool `json:"on"`
		Auto *bool `json:"auto"`
	}
	if err := readJSONBody(w, r, &req); err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	h.mu.Lock()
	if req.On != nil && *req.On && h.st.Version == nil {
		h.mu.Unlock()
		writeJSON(w, 409, map[string]string{"error": h.kind.Name + " is not installed yet"})
		return
	}
	if req.On != nil && *req.On && h.working { // a removal would lose sight of the copies that this starts
		h.mu.Unlock()
		writeJSON(w, 409, map[string]string{"error": h.kind.Name + " is being installed, updated or removed: wait until that is done"})
		return
	}
	was := h.st
	if req.On != nil {
		h.st.On = *req.On
	}
	if req.Auto != nil {
		h.st.NoAuto = !*req.Auto
	}
	err := h.saveLocked()
	if err != nil {
		h.st.On, h.st.NoAuto = was.On, was.NoAuto
		h.shownLocked()
	}
	h.mu.Unlock()
	if err != nil {
		writeJSON(w, 507, map[string]string{"error": "this could not be saved: " + explainErr(err)})
		return
	}
	if req.On != nil {
		h.c.audit(r, h.kind.ID+".switch", map[bool]string{true: "on", false: "off"}[*req.On])
	}
	h.wake.fire()
	writeJSON(w, 200, h.view(h.c.me(r)))
}

// handleRestart restarts the person's own copy, or for an admin the one of the account in the address.
func (h *sealedApp) handleRestart(w http.ResponseWriter, r *http.Request) {
	id := cmp.Or(r.PathValue("id"), h.c.me(r).ID)
	if !h.onNow() {
		writeJSON(w, 409, map[string]string{"error": h.kind.Name + " is off"})
		return
	}
	if err := h.stop(id); err != nil {
		writeJSON(w, 500, map[string]string{"error": h.kind.Name + " did not stop: " + explainErr(err)})
		return
	}
	h.wake.fire()
	writeJSON(w, 200, h.view(h.c.me(r)))
}

func (h *sealedApp) handleForget(w http.ResponseWriter, r *http.Request) {
	if err := h.forget(r.PathValue("id")); err != nil {
		writeJSON(w, 500, map[string]string{"error": "not everything could be deleted: " + explainErr(err)})
		return
	}
	h.c.audit(r, h.kind.ID+".delete", r.PathValue("id"))
	writeJSON(w, 200, h.view(h.c.me(r)))
}

// forget stops an account's copy and deletes everything it kept: its chats, memory, files and settings.
func (h *sealedApp) forget(uid string) error {
	h.turn.Lock() // no start in between
	defer h.turn.Unlock()
	h.mu.Lock()
	a := h.st.Accounts[uid]
	h.mu.Unlock()
	if a == nil {
		return nil
	}
	if err := h.stopInTurn(uid); err != nil {
		return err
	}
	if err := errors.Join(os.RemoveAll(sealedHome(h.dir, a.N)), os.RemoveAll(sealedBoxDir(h.dir, a.N))); err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.st.Accounts, uid)
	delete(h.sizes, uid)
	return h.saveLocked()
}

func (h *sealedApp) handleRemove(w http.ResponseWriter, r *http.Request) {
	if !h.begin("Removing " + h.kind.Name) {
		writeJSON(w, 409, map[string]string{"error": h.kind.Name + " is being installed or updated: wait until that is done"})
		return
	}
	err := errors.New("it was cut off")
	func() {
		defer func() { // a restart of the controller waits for the end
			if p := recover(); p != nil { // running after a fault (crash.go)
				defer crashAfterCleanup("the end of removing an app", p)()
			}
			h.end(err)
		}()
		err = h.remove()
	}()
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": "not everything could be removed: " + explainErr(err) + ". Remove it again"})
		return
	}
	h.c.audit(r, h.kind.ID+".remove", "")
	writeJSON(w, 200, h.view(h.c.me(r)))
}

func (h *sealedApp) remove() error {
	h.mu.Lock()
	h.st.On = false
	err := h.saveLocked()
	var ids []string
	for id := range h.st.Accounts {
		ids = append(ids, id)
	}
	h.mu.Unlock()
	if err != nil {
		return err
	}
	h.wake.fire()
	for _, id := range ids {
		if err := h.forget(id); err != nil {
			return err
		}
	}
	h.mu.Lock()
	last := h.st.LastN // a number is not used twice, also after installing again: files elsewhere may still carry it
	h.st = sealedState{Accounts: map[string]*sealedAccount{}, LastN: last}
	err = h.saveLocked()
	h.mu.Unlock()
	if err != nil {
		return err
	}
	h.step("Removing its files", 0, 0)
	return errors.Join(h.tidy(), os.RemoveAll(filepath.Join(h.dir, "home")), os.RemoveAll(filepath.Join(h.dir, "box")), os.RemoveAll(filepath.Join(h.dir, "download")))
}

// begin claims the one place for an installation, update or removal.
func (h *sealedApp) begin(step string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.working {
		return false
	}
	h.jobLocked(true, &sealedJob{Step: step})
	return true
}

func (h *sealedApp) end(err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err == nil {
		h.jobLocked(false, nil)
		return
	}
	log.Printf(h.kind.Name+": %v", explainErr(err))
	h.jobLocked(false, &sealedJob{Err: explainErr(err)})
}

// underWay is what an installation, update or removal is doing, "" when there is none.
// Every page asks for it with c.mu held, and h.mu is held while the app's state is saved, so it takes no lock.
func (h *sealedApp) underWay() string {
	if s := h.doing.Load(); s != nil {
		return *s
	}
	return ""
}

// jobLocked sets what is under way. h.mu must be held.
func (h *sealedApp) jobLocked(working bool, job *sealedJob) {
	h.working, h.job = working, job
	s := ""
	if working && job != nil {
		if s = h.kind.Name + ": " + job.Step; job.Total > 0 {
			s += fmt.Sprintf(" (%d%%)", 100*job.Done/job.Total)
		}
	}
	h.doing.Store(&s)
}

func (h *sealedApp) step(s string, done, total int64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.jobLocked(h.working, &sealedJob{Step: s, Done: done, Total: total})
}
