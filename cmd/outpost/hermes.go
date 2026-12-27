package main

// Hermes Agent (Nous Research) as a part of Outpost: Settings → Integrations → Hermes. An admin installs it with one
// button; Outpost then keeps it up to date by itself, apart from its own releases, and gives every account a Hermes of
// its own, opened from the sidebar with the Outpost sign-in.
//
//   - hermes_install.go downloads the makers' own image and unpacks it, without a container engine; updates and the way back.
//   - hermes_run.go runs one Hermes per account as a sealed-off systemd unit and is its only way out: the models and the
//     MCP server of this controller as that account, and public internet addresses.
//   - hermes_box.go is the small part of Outpost that runs inside the seal and passes connections on.
//   - hermes_web.go serves each person their own Hermes on a port of its own.
//
// Hermes has no accounts: whoever opens one can run commands in it. So nobody but its account reaches it, and what it
// can do is what that account can do through the MCP server and the model API, nothing more.
//
// hermes.mu is a leaf: no other lock is taken while it is held.

import (
	"cmp"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"time"

	"outpost/internal/netguard"
)

const (
	hermesPortBase = 8446
)

type hermesVersion struct {
	ID    string    `json:"id"`   // the folder's name, from the image's digest
	Name  string    `json:"name"` // what Hermes calls itself: 1.1.1
	Built time.Time `json:"built"`
	Env   []string  `json:"env,omitempty"` // what the image sets for its programs
}

type hermesAccount struct {
	N      int       `json:"n"`     // names its folders and its system account; never given to somebody else
	Token  string    `json:"token"` // opens this Hermes's web page; only Outpost's proxy sends it
	Opened time.Time `json:"opened"`
}

// hermesState is saved as hermes/state.json.
type hermesState struct {
	On       bool                      `json:"on"`
	NoAuto   bool                      `json:"no_auto,omitempty"`
	Version  *hermesVersion            `json:"version,omitempty"`
	Prev     *hermesVersion            `json:"prev,omitempty"`
	Bad      string                    `json:"bad,omitempty"` // a version that did not start here: not tried again by itself
	Checked  time.Time                 `json:"checked"`
	CheckErr string                    `json:"check_err,omitempty"`
	Newer    bool                      `json:"newer,omitempty"`
	Accounts map[string]*hermesAccount `json:"accounts,omitempty"`
	LastN    int                       `json:"last_n"`
}

// hermesJob is an installation or update under way, or how the last one failed.
type hermesJob struct {
	Step  string `json:"step"` // what it is doing, for the page
	Done  int64  `json:"done"`
	Total int64  `json:"total"`
	Err   string `json:"error,omitempty"`
}

type hermes struct {
	mu      sync.Mutex
	dir     string // "" until loadHermes
	st      hermesState
	job     *hermesJob
	working bool // an installation, update or removal is under way
	boxes   map[string]*hermesBox
	sizes   map[string]int64 // what each account's home holds, as last measured (hermesMeasure)
	webErr  string           // why the web page's port could not be opened
	web     *http.Server     // only the loop uses it
	wake    wakeup
	turn    sync.Mutex // one start or stop of units at a time; taken before mu
	host    hermesHost // the machine's part, replaced in tests
}

func (c *Controller) loadHermes() {
	h := &c.herm
	dir := filepath.Join(c.dataDir, "hermes")
	var st hermesState
	_ = c.loadList("Hermes", filepath.Join(dir, "state.json"), "Install Hermes again under Settings → Integrations.", decodeInto(&st))
	if st.Accounts == nil {
		st.Accounts = map[string]*hermesAccount{}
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
	h.dir, h.st, h.boxes, h.sizes = dir, st, map[string]*hermesBox{}, map[string]int64{}
	if h.host == nil {
		h.host = systemdHost{}
	}
}

func (h *hermes) saveLocked() error {
	if err := os.MkdirAll(h.dir, 0o700); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(h.st, "", " ")
	return keepFile("Hermes", filepath.Join(h.dir, "state.json"), b, 0o600, keepNoOld)
}

// hermesPort is the port of the web page. It must be its own: to a browser another port is another origin, so nothing
// a page in Hermes does can read Outpost's pages.
func hermesPort() int {
	if n, err := strconv.Atoi(os.Getenv("OUTPOST_HERMES_PORT")); err == nil && n > 0 && n < 65536 {
		return n
	}
	return hermesPortBase
}

// accountLocked is the account's record, made at the first use.
func (h *hermes) accountLocked(uid string) (*hermesAccount, error) {
	if a := h.st.Accounts[uid]; a != nil {
		return a, nil
	}
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return nil, err
	}
	h.st.LastN++
	a := &hermesAccount{N: h.st.LastN, Token: hex.EncodeToString(b)}
	h.st.Accounts[uid] = a
	return a, h.saveLocked()
}

func (h *hermes) onNow() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.st.On && h.st.Version != nil
}

// hermesForState is what every signed-in page is told: whether to show the button, and where it leads.
func (c *Controller) hermesForStateLocked() map[string]any {
	if !c.herm.onNow() {
		return nil
	}
	most := 0
	for id := range c.nodes {
		if hb := c.peekLiveLocked(id).hb; c.peekLiveLocked(id).conn != nil && hb != nil && hb.LoadedModel != "" && !hb.Paused {
			most = max(most, c.nodeCtxLocked(id))
		}
	}
	return map[string]any{"port": hermesPort(), "needs_ctx": hermesMinCtx, "most_ctx": most}
}

// ---- routes ----

func (c *Controller) hermesRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/hermes", c.auth(c.handleHermes))
	mux.HandleFunc("POST /api/hermes/restart", c.auth(c.handleHermesRestart))
	mux.HandleFunc("POST /api/hermes/install", c.authSession(c.handleHermesInstall))
	mux.HandleFunc("POST /api/hermes/check", c.authSession(c.handleHermesCheck))
	mux.HandleFunc("POST /api/hermes/settings", c.authSession(c.handleHermesSettings))
	mux.HandleFunc("DELETE /api/hermes", c.authSession(c.handleHermesRemove))
	mux.HandleFunc("POST /api/hermes/accounts/{id}/restart", c.authSession(c.handleHermesRestart))
	mux.HandleFunc("DELETE /api/hermes/accounts/{id}", c.authSession(c.handleHermesForget))
}

type hermesAccountView struct {
	ID     string     `json:"id"`
	Name   string     `json:"name"`
	State  string     `json:"state"` // "", starting, running, failed, stopped
	Error  string     `json:"error,omitempty"`
	Opened *time.Time `json:"opened,omitempty"`
	Bytes  int64      `json:"bytes"`
}

func (c *Controller) handleHermes(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, c.hermesView(c.me(r)))
}

func (c *Controller) hermesView(u *User) map[string]any {
	h := &c.herm
	why := h.host.missing()
	c.mu.Lock()
	users := []*User{}
	for _, x := range c.users {
		if x.ID == u.ID || u.isAdmin() {
			y := *x
			users = append(users, &y)
		}
	}
	c.mu.Unlock()
	if len(users) == 0 {
		users = append(users, u)
	}
	accounts := []hermesAccountView{}
	h.mu.Lock()
	out := map[string]any{"on": h.st.On && h.st.Version != nil, "port": hermesPort(), "web_error": h.webErr}
	for _, x := range users {
		v := hermesAccountView{ID: x.ID, Name: x.Name}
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
		out["free"] = diskFree(c.dataDir)
	}
	slices.SortFunc(accounts, func(a, b hermesAccountView) int { return cmp.Compare(a.Name, b.Name) })
	out["accounts"] = accounts
	return out
}

func (c *Controller) handleHermesSettings(w http.ResponseWriter, r *http.Request) {
	var req struct {
		On   *bool `json:"on"`
		Auto *bool `json:"auto"`
	}
	if err := readJSONBody(w, r, &req); err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	h := &c.herm
	h.mu.Lock()
	if req.On != nil && *req.On && h.st.Version == nil {
		h.mu.Unlock()
		writeJSON(w, 409, map[string]string{"error": "Hermes is not installed yet"})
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
	}
	h.mu.Unlock()
	if err != nil {
		writeJSON(w, 507, map[string]string{"error": "this could not be saved: " + explainErr(err)})
		return
	}
	if req.On != nil {
		c.audit(r, "hermes.switch", map[bool]string{true: "on", false: "off"}[*req.On])
	}
	h.wake.fire()
	writeJSON(w, 200, c.hermesView(c.me(r)))
}

// handleHermesRestart restarts the person's own Hermes, or for an admin the one of the account in the address.
func (c *Controller) handleHermesRestart(w http.ResponseWriter, r *http.Request) {
	id := cmp.Or(r.PathValue("id"), c.me(r).ID)
	if !c.herm.onNow() {
		writeJSON(w, 409, map[string]string{"error": "Hermes is off"})
		return
	}
	if err := c.hermesStop(id); err != nil {
		writeJSON(w, 500, map[string]string{"error": "Hermes did not stop: " + explainErr(err)})
		return
	}
	c.herm.wake.fire()
	writeJSON(w, 200, c.hermesView(c.me(r)))
}

func (c *Controller) handleHermesForget(w http.ResponseWriter, r *http.Request) {
	if err := c.hermesForget(r.PathValue("id")); err != nil {
		writeJSON(w, 500, map[string]string{"error": "not everything could be deleted: " + explainErr(err)})
		return
	}
	c.audit(r, "hermes.delete", r.PathValue("id"))
	writeJSON(w, 200, c.hermesView(c.me(r)))
}

// hermesForget stops an account's Hermes and deletes everything it kept: its chats, memory, files and settings.
func (c *Controller) hermesForget(uid string) error {
	h := &c.herm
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
	if err := errors.Join(os.RemoveAll(hermesHome(h.dir, a.N)), os.RemoveAll(hermesBoxDir(h.dir, a.N))); err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.st.Accounts, uid)
	delete(h.sizes, uid)
	return h.saveLocked()
}

func (c *Controller) handleHermesRemove(w http.ResponseWriter, r *http.Request) {
	h := &c.herm
	if !h.begin("Removing Hermes") {
		writeJSON(w, 409, map[string]string{"error": "Hermes is being installed or updated: wait until that is done"})
		return
	}
	err := c.hermesRemove()
	h.end(err)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": "not everything could be removed: " + explainErr(err) + ". Remove it again"})
		return
	}
	c.audit(r, "hermes.remove", "")
	writeJSON(w, 200, c.hermesView(c.me(r)))
}

func (c *Controller) hermesRemove() error {
	h := &c.herm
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
		if err := c.hermesForget(id); err != nil {
			return err
		}
	}
	h.mu.Lock()
	last := h.st.LastN // a number is not used twice, also after installing again: files elsewhere may still carry it
	h.st = hermesState{Accounts: map[string]*hermesAccount{}, LastN: last}
	err = h.saveLocked()
	h.mu.Unlock()
	if err != nil {
		return err
	}
	h.step("Removing its files", 0, 0)
	return errors.Join(c.hermesTidy(), os.RemoveAll(filepath.Join(h.dir, "home")), os.RemoveAll(filepath.Join(h.dir, "box")), os.RemoveAll(filepath.Join(h.dir, "download")))
}

// begin claims the one place for an installation, update or removal.
func (h *hermes) begin(step string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.working {
		return false
	}
	h.working, h.job = true, &hermesJob{Step: step}
	return true
}

func (h *hermes) end(err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.working = false
	if err == nil {
		h.job = nil
		return
	}
	log.Printf("Hermes: %v", explainErr(err))
	h.job = &hermesJob{Err: explainErr(err)}
}

func (h *hermes) step(s string, done, total int64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.job = &hermesJob{Step: s, Done: done, Total: total}
}
