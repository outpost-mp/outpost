package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"
)

// Job spec J-7 (Fable review): call every /api route as the admin with a broken body and an id that does not exist.
// Pass: never a 500 or a panic (502 to 504 are allowed for an unreachable node or web service), and an error answer is JSON with an "error" text (not plain text from http.Error,
// not a 200 that carries an error). Routes that stream, restart the controller, install an update or download from the
// internet are skipped (an earlier run of this walk installed a real release).
var apiConsistencySkip = map[string]bool{
	"GET /api/state/events":              true, // streams forever
	"POST /api/controller/update":        true, // would restart the controller
	"POST /api/config/import":            true,
	"POST /api/backup":                   true,
	"POST /api/tls":                      true,
	"POST /api/password":                 true,
	"POST /api/logout":                   true,
	"POST /api/sessions/logout-all":      true,
	"GET /api/connectors/oauth/callback": true, // a sign-in service sends the browser here: it answers a page
}

func TestAPIErrorsAreConsistent(t *testing.T) {
	c := authTestController(t)
	// The state a started controller has (see runController), so handlers meet what they meet in production.
	c.nodes, c.conns, c.lastHB, c.lastSeen = map[string]*NodeRec{}, map[string]*nodeConn{}, map[string]*Heartbeat{}, map[string]time.Time{}
	c.tokens, c.usedTok = map[string]time.Time{}, map[string]usedToken{}
	c.jobs, c.updates, c.waiters, c.nodeOps = map[string]*JobRec{}, map[string]*UpdateStatus{}, map[string]chan *JobResult{}, map[string]*nodeOpView{}
	c.pipelines, c.reserved, c.cooldown, c.restarts, c.poolStale = map[string]*pipeline{}, map[string]int{}, map[string]time.Time{}, map[string]time.Time{}, map[string]time.Time{}
	c.resumeWake = make(chan struct{}, 1)
	c.loadReleases()
	c.loadSettings()
	c.loadModels()
	c.loadRuntimes()
	c.loadGens()
	c.loadCad()
	c.loadProjects()
	c.loadChats()
	c.loadGroups()
	c.loadTemplates()
	c.loadSavedCatalog()
	c.loadTasks()
	c.sessions[sessionKey("adm")] = farFuture()
	c.sessMeta[sessionKey("adm")] = sessionMeta{User: adminID}
	mux := c.controllerRoutes()
	h := c.scopeGate(mux)
	fill := regexp.MustCompile(`\{[^}]*\}`)
	for _, pat := range routePatterns(t) {
		if apiConsistencySkip[pat] || strings.HasSuffix(pat, "/events") || strings.Contains(pat, "/api/github-updates/") ||
			strings.Contains(pat, "/api/runtime/") || strings.Contains(pat, "/api/hf/") || strings.Contains(pat, "/install") {
			continue
		}
		method, path, _ := strings.Cut(pat, " ")
		r := httptest.NewRequest(method, fill.ReplaceAllString(path, "nope"), strings.NewReader("{not json"))
		r.RemoteAddr = "192.0.2.7:1"
		r.AddCookie(&http.Cookie{Name: "outpost_session", Value: "adm"})
		w := httptest.NewRecorder()
		done := make(chan struct{})
		go func() {
			defer close(done)
			defer func() {
				if p := recover(); p != nil {
					t.Errorf("%s panicked: %v", pat, p)
				}
			}()
			h.ServeHTTP(w, r)
		}()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Errorf("%s did not answer within 10 s", pat)
			continue
		}
		code := w.Code
		// 502 to 504 are honest answers when a node or a web service cannot be reached; a plain 500 is a bug.
		if code == 500 || code > 504 {
			t.Errorf("%s answered %d to a broken request", pat, code)
			continue
		}
		var body map[string]any
		if code < 400 { // some routes accept an empty or unknown body, but none may report an error as a success
			if json.Unmarshal(w.Body.Bytes(), &body) == nil && body["error"] != nil && body["error"] != "" {
				t.Errorf("%s answered %d with an error in it: %.80q", pat, code, w.Body.String())
			}
			continue
		}
		if json.Unmarshal(w.Body.Bytes(), &body) != nil || body["error"] == nil {
			t.Errorf("%s answered %d with a non-JSON or error-less body: %.80q", pat, code, w.Body.String())
		}
	}
}
