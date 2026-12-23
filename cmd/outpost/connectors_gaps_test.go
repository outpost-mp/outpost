package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"outpost/internal/mcppkg"
)

// Tests for connectors that mutation testing (testing/mutate) showed were missing: connectors and their tokens
// survive, a token goes only to the address it was given for, and a tool is judged as it is now.

func TestConnectorsSurviveARestart(t *testing.T) {
	c, _, _, s, id := connFixture(t)
	restart := func() { c.conn = connStore{} }
	allow := func() { c.users[0].Prefs.AlwaysAllow = []string{echoKey(c, id, "echo"), "load_model"} }
	allow()
	for name, there := range map[string]func() bool{
		"by id":      func() bool { x := c.connByID(id); return x != nil && x.HeaderEnc != "" && len(x.Tools) == 2 },
		"a person's": func() bool { return len(c.connectorsFor("u1", true)) == 1 },
		"tidying":    func() bool { c.pruneConnAllowed(); return len(c.users[0].Prefs.AlwaysAllow) == 2 },
		"an edit": func() bool {
			rec := httptest.NewRecorder()
			connMux(c).ServeHTTP(rec, httptest.NewRequest("POST", "/api/connectors/"+id, strings.NewReader(`{"everyone":true}`)))
			return rec.Code == 200
		},
	} {
		restart()
		if !there() {
			t.Errorf("first asked for after a restart, %s: the connector is gone", name)
		}
	}
	restart()
	two := postConn(t, c, "/api/connectors", fmt.Sprintf(`{"name":"Two","url":%q,"header_name":"Authorization","header_value":"Bearer secret"}`, s.srv.URL+"/two"))
	restart()
	if c.connByID(id) == nil || c.connByID(two.ID) == nil {
		t.Fatal("adding a connector after a restart lost one")
	}
	restart()
	rec := httptest.NewRecorder()
	connMux(c).ServeHTTP(rec, httptest.NewRequest("DELETE", "/api/connectors/"+id, nil))
	restart()
	if rec.Code != 200 || c.connByID(id) != nil || c.connByID(two.ID) == nil {
		t.Errorf("delete after a restart: %d", rec.Code)
	}
	// The yes a person gave to its tools goes with it; other standing answers stay.
	if got := c.users[0].Prefs.AlwaysAllow; !slices.Equal(got, []string{"load_model"}) {
		t.Errorf("always allowed after the delete: %v", got)
	}
}

// A program that was being installed when the controller stopped is not shown as installing forever.
func TestConnectorInstallCutOffByARestart(t *testing.T) {
	c, _, _ := clusterFixture(t)
	list := []*Connector{
		{ID: "new", Name: "new", Local: &LocalProgram{State: mcpInstalling}},
		{ID: "update", Name: "update", Local: &LocalProgram{State: mcpInstalling, Node: "n2", Previous: &LocalProgram{State: mcpReady, Node: "n1"}}},
		{ID: "ready", Name: "ready", Local: &LocalProgram{State: mcpReady}},
		{ID: "web", Name: "web", URL: "https://mcp.example.com"},
	}
	b, _ := json.Marshal(list)
	if err := os.WriteFile(c.connectorsPath(), b, 0o600); err != nil {
		t.Fatal(err)
	}
	c.conn = connStore{}
	if l := c.connByID("new").Local; l.State != mcpFailed || !strings.Contains(l.Error, "try again") {
		t.Errorf("first install: %+v", l)
	}
	if l := c.connByID("update").Local; l.State != mcpReady || l.Node != "n1" || !strings.Contains(l.Error, "try again") {
		t.Errorf("update: %+v", l)
	}
	if l := c.connByID("ready").Local; l.State != mcpReady || l.Error != "" {
		t.Errorf("ready: %+v", l)
	}
	if c.connByID("web").Local != nil {
		t.Error("a web connector became a program")
	}
}

func TestConnectorSaveFailureIsReported(t *testing.T) {
	c, _, _, s, id := connFixture(t)
	if err := os.Remove(c.connectorsPath()); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(c.connectorsPath()+"/x", 0o700); err != nil { // a folder in its place: no write can succeed
		t.Fatal(err)
	}
	for _, r := range [][3]string{
		{"POST", "/api/connectors", fmt.Sprintf(`{"name":"two","url":%q}`, s.srv.URL)},
		{"POST", "/api/connectors/" + id, `{"everyone":true}`},
		{"DELETE", "/api/connectors/" + id, ``},
	} {
		rec := httptest.NewRecorder()
		connMux(c).ServeHTTP(rec, httptest.NewRequest(r[0], r[1], strings.NewReader(r[2])))
		if rec.Code != 500 || !strings.Contains(rec.Body.String(), `"error"`) {
			t.Errorf("%s %s: %d %s", r[0], r[1], rec.Code, rec.Body)
		}
	}
}

func TestConnectorRefusals(t *testing.T) {
	c, _, _, s, id := connFixture(t)
	mux := connMux(c)
	send := func(method, path, body string) (int, string) {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(body)))
		return rec.Code, rec.Body.String()
	}
	saved := *c.connByID(id)
	for _, tc := range []struct{ body, want string }{
		{`{"name":" "}`, "give the connector a name"},
		{`{"url":"file:///etc/passwd"}`, "http"},
		{`{"header_name":"two words"}`, "one word"},
		{`{"header_name":"X:Y"}`, "one word"},
		{`{"header_value":"a\nb"}`, "one line"},
		{`{"policies":{"echo":"sometimes"}}`, "ask, always or off"},
		{`{"name":`, ""},
	} {
		if code, out := send("POST", "/api/connectors/"+id, tc.body); code != 400 || !strings.Contains(out, tc.want) {
			t.Errorf("%s: %d %s", tc.body, code, out)
		}
	}
	if got := *c.connByID(id); !reflect.DeepEqual(got, saved) {
		t.Errorf("a refused change was kept: %+v", got)
	}
	for _, r := range [][2]string{{"POST", "/api/connectors/nope"}, {"POST", "/api/connectors/nope/refresh"}, {"DELETE", "/api/connectors/nope"}} {
		if code, _ := send(r[0], r[1], `{}`); code != 404 {
			t.Errorf("%v: %d", r, code)
		}
	}
	if code, _ := send("POST", "/api/connectors", `{"name":`); code != 400 {
		t.Errorf("broken JSON: %d", code)
	}
	if code, out := send("POST", "/api/connectors", fmt.Sprintf(`{"url":%q}`, s.srv.URL)); code != 400 || !strings.Contains(out, "name") {
		t.Errorf("no name: %d %s", code, out)
	}
	for i := 1; i < maxConnectors-1; i++ {
		c.conn.items = append(c.conn.items, &Connector{ID: fmt.Sprint("x", i), Name: "x", URL: "https://mcp.example.com"})
	}
	add := fmt.Sprintf(`{"name":"last","url":%q}`, s.srv.URL)
	if code, out := send("POST", "/api/connectors", add); code != 200 {
		t.Errorf("connector %d: %d %s", maxConnectors, code, out)
	}
	if code, out := send("POST", "/api/connectors", add); code != 400 || !strings.Contains(out, "at most") || len(c.conn.items) != maxConnectors {
		t.Errorf("one too many: %d %s", code, out)
	}
}

// Which saved secrets stay when the address changes: the token only within the same server, a sign-in never.
func TestConnectorSecretsFollowTheAddress(t *testing.T) {
	c, _, _ := clusterFixture(t)
	str := func(s string) *string { return &s }
	fresh := func() *Connector {
		return &Connector{ID: "x", Name: "x", URL: "https://mcp.example.com/a", HeaderName: "X-Key", HeaderEnc: "enc", OAuth: connOAuth{AccessEnc: "acc"}}
	}
	for _, tc := range []struct {
		name          string
		req           connReq
		header, oauth bool
	}{
		{"nothing", connReq{}, true, true},
		{"the same address", connReq{URL: str(" https://mcp.example.com/a ")}, true, true},
		{"another path", connReq{URL: str("https://mcp.example.com/b")}, true, false},
		{"another server", connReq{URL: str("https://other.example.com/a")}, false, false},
		{"another port", connReq{URL: str("https://mcp.example.com:8443/a")}, false, false},
		{"without encryption", connReq{URL: str("http://mcp.example.com/a")}, false, false},
		{"another server and its token", connReq{URL: str("https://other.example.com/a"), HeaderValue: str("new")}, true, false},
		{"token taken away", connReq{HeaderValue: str(" ")}, false, true},
	} {
		x := fresh()
		if err := c.applyConnReq(x, tc.req); err != nil {
			t.Errorf("%s: %v", tc.name, err)
		}
		if (x.HeaderEnc != "") != tc.header || (x.OAuth.AccessEnc != "") != tc.oauth {
			t.Errorf("%s: token %q, sign-in %+v", tc.name, x.HeaderEnc, x.OAuth)
		}
	}
	x := fresh()
	x.HeaderName = "authorization"
	if err := c.applyConnReq(x, connReq{HeaderValue: str("Bearer x")}); err == nil || !strings.Contains(err.Error(), "sign out first") {
		t.Errorf("a second Authorization header: %v", err)
	}
	// A program has no address, so one sent for it is not taken over.
	p := &Connector{ID: "p", Name: "p", Local: &LocalProgram{}}
	if err := c.applyConnReq(p, connReq{URL: str("https://mcp.example.com"), HeaderName: str("X"), HeaderValue: str("v"), OAuthClientID: str("i")}); err != nil || p.URL != "" || p.HeaderName != "" || p.HeaderEnc != "" || p.OAuth != (connOAuth{}) {
		t.Errorf("%v %+v", err, p)
	}
}

// The kept session is used only for the connector as it is now.
func TestConnectorClientFollowsChanges(t *testing.T) {
	c, _, _, _, id := connFixture(t)
	x := c.connByID(id)
	first, err := c.connClient(x, "")
	if err != nil {
		t.Fatal(err)
	}
	if again, _ := c.connClient(x, "u1"); again != first {
		t.Error("the session was not kept")
	}
	enc, _ := c.encrypt("Bearer other")
	for name, change := range map[string]func(*Connector){
		"address": func(x *Connector) { x.URL += "/x" }, "header name": func(x *Connector) { x.HeaderName = "X-Key" }, "header": func(x *Connector) { x.HeaderEnc = enc },
	} {
		cp := *x
		change(&cp)
		cl, err := c.connClient(&cp, "")
		if err != nil || cl == first || cl.url != cp.URL || cl.headerName != cp.HeaderName {
			t.Errorf("after another %s: %+v %v", name, cl, err)
		}
	}
	if _, err := c.connClient(&Connector{ID: "bad", URL: "ftp://x"}, ""); err == nil {
		t.Error("an address that cannot be used gave a client")
	}
	// A program runs once for each person.
	p := &Connector{ID: "p", Local: &LocalProgram{}}
	a, _ := c.connClient(p, "u1")
	b, _ := c.connClient(p, "u2")
	if again, _ := c.connClient(p, "u1"); a == nil || a == b || again != a {
		t.Error("programs are not kept one per person")
	}
}

func TestConnectorPolicyEdits(t *testing.T) {
	c, _, _, _, id := connFixture(t)
	c.conn.items[0].Changed = []string{"echo", "delete-all"}
	postConn(t, c, "/api/connectors/"+id, `{"policies":{"echo":"always"}}`)
	v := postConn(t, c, "/api/connectors/"+id, `{"policies":{"delete-all":"off"}}`)
	if v.Policies["echo"] != connAlways || v.Policies["delete-all"] != connOff || len(v.Changed) != 0 {
		t.Errorf("%+v", v)
	}
	v = postConn(t, c, "/api/connectors/"+id, `{"policies":{"echo":"ask"}}`)
	if x := c.connByID(id); v.Policies["echo"] != connAsk || len(x.Policies) != 1 {
		t.Errorf("%v %v", v.Policies, x.Policies)
	}
	for _, tool := range v.Tools {
		if tool.Schema != nil {
			t.Error("the page gets schemas it does not use")
		}
	}
	if x := c.connByID(id); x.Tools[slices.IndexFunc(x.Tools, func(i mcpToolInfo) bool { return i.Name == "echo" })].Schema == nil {
		t.Error("showing a connector took the schema from the saved one")
	}
}

// What a check of the server's tools changes, and what it leaves.
func TestConnectorRefreshResult(t *testing.T) {
	c, _, _ := clusterFixture(t)
	c.conn.loaded = true
	was := []mcpToolInfo{{Name: "gone", Description: "g"}, {Name: "kept", Description: "k"}, {Name: "off", Description: "o"}, {Name: "turned", Description: "t"}}
	x := &Connector{ID: "x", Tools: slices.Clone(was), Changed: []string{"gone", "turned"},
		Policies: map[string]string{"gone": connAlways, "kept": connAlways, "off": connOff, "turned": connAlways}}
	other := &Connector{ID: "other", Tools: slices.Clone(was), Policies: map[string]string{"gone": connAlways}}
	c.conn.items = []*Connector{other, x}
	c.applyRefresh("x", nil, "no answer")
	if x.Error != "no answer" || x.Refreshed.IsZero() || len(x.Tools) != 4 || len(x.Policies) != 4 {
		t.Errorf("a failed check changed more than the error: %+v", x)
	}
	c.applyRefresh("x", []mcpToolInfo{{Name: "turned", Description: "says something else"}, {Name: "off", Description: "also else"}, {Name: "new"}, {Name: "kept", Description: "k"}}, "")
	names := ""
	for _, tl := range x.Tools {
		names += tl.Name + " "
	}
	if x.Error != "" || names != "kept new off turned " {
		t.Errorf("tools %q, error %q", names, x.Error)
	}
	if want := map[string]string{"kept": connAlways, "off": connOff}; !reflect.DeepEqual(x.Policies, want) {
		t.Errorf("policies %v", x.Policies)
	}
	slices.Sort(x.Changed)
	if !slices.Equal(x.Changed, []string{"off", "turned"}) {
		t.Errorf("to review: %v", x.Changed)
	}
	if len(other.Tools) != 4 || len(other.Policies) != 1 || !other.Refreshed.IsZero() {
		t.Errorf("another connector changed: %+v", other)
	}
}

func TestConnectorWarning(t *testing.T) {
	for u, warn := range map[string]bool{"http://192.0.2.4/mcp": true, "http://tools.example.local": true, "https://192.0.2.4": false,
		"http://localhost:9000": false, "http://127.0.0.1": false, "http://[::1]:80": false} {
		if got := connWarning(&Connector{URL: u, HeaderEnc: "x"}); (got != "") != warn {
			t.Errorf("%s: %q", u, got)
		}
		if got := connWarning(&Connector{URL: u}); got != "" {
			t.Errorf("%s without a header: %q", u, got)
		}
	}
}

// A standing yes is for one version of a program: while an update is being installed it is still the old one that answers.
func TestConnectorToolSigOfPrograms(t *testing.T) {
	tl := mcpToolInfo{Name: "read"}
	lock := func(v string) *mcppkg.Lock {
		return &mcppkg.Lock{Files: []byte(`{"version":"` + v + `"}`)}
	}
	one := &LocalProgram{State: mcpReady, Lock: lock("1.0.0")}
	sig := func(l *LocalProgram) string { return (&Connector{Local: l}).toolSig(tl) }
	if sig(nil) != mcpToolSig(tl) || sig(&LocalProgram{}) != mcpToolSig(tl) {
		t.Error("without a program")
	}
	if sig(one) == mcpToolSig(tl) || sig(one) == sig(&LocalProgram{State: mcpReady, Lock: lock("2.0.0"), Previous: one}) {
		t.Error("an update keeps the standing yes")
	}
	if sig(one) != sig(&LocalProgram{State: mcpInstalling, Lock: lock("2.0.0"), Previous: one}) {
		t.Error("the yes is gone before the update is there")
	}
	if first := sig(&LocalProgram{State: mcpInstalling, Lock: lock("1.0.0")}); first != sig(one) {
		t.Error("a first install")
	}
}

func TestConnectorsOfAPersonAndAChat(t *testing.T) {
	c, _, uch := clusterFixture(t)
	c.conn.loaded = true
	var ids []string
	for i := range maxChatConnectors + 2 {
		id := fmt.Sprint("c", i)
		ids = append(ids, id)
		c.conn.items = append(c.conn.items, &Connector{ID: id, Name: "N" + id, Everyone: i > 0, Error: strings.Repeat("e", i%2), Tools: make([]mcpToolInfo, i)})
	}
	c.conn.items = append(c.conn.items, &Connector{ID: "prog", Name: "prog", Everyone: true, Local: &LocalProgram{}})
	req := func(h http.HandlerFunc, id, body string) (int, string) {
		r := httptest.NewRequest("POST", "/x", strings.NewReader(body))
		r.SetPathValue("id", id)
		c.withUser(r, c.users[1])
		rec := httptest.NewRecorder()
		h(rec, r)
		return rec.Code, rec.Body.String()
	}
	list := func() (names []string, first map[string]any) {
		code, body := req(c.handleMyConnectors, "", "")
		var v []map[string]any
		if code != 200 || json.Unmarshal([]byte(body), &v) != nil || len(v) == 0 {
			t.Fatalf("%d %s", code, body)
		}
		for _, x := range v {
			names = append(names, x["id"].(string))
		}
		return names, v[0]
	}
	on := c.mcpProgramsOn()
	names, first := list()
	if slices.Contains(names, "c0") || !slices.Contains(names, "c1") || slices.Contains(names, "prog") != on {
		t.Errorf("a person sees %v (programs on: %v)", names, on)
	}
	if first["name"] != "Nc1" || first["tools"] != 1.0 || first["error"] != true || len(first) != 4 {
		t.Errorf("%v", first)
	}
	code, body := req(c.handleChatConnectors, uch.ID, `{"ids":["c0","c2","c2","nope","c1","c3","c4","c5","c6"]}`)
	if want := []string{"c2", "c1", "c3", "c4", "c5"}; code != 200 || !slices.Equal(uch.Connectors, want) || !strings.Contains(body, `["c2","c1","c3","c4","c5"]`) {
		t.Errorf("%d %s, chat has %v", code, body, uch.Connectors)
	}
	if b, err := os.ReadFile(c.chatsDir() + "/" + uch.ID + ".json"); err != nil || !strings.Contains(string(b), `"c5"`) {
		t.Errorf("not saved: %s %v", b, err)
	}
	if code, _ := req(c.handleChatConnectors, "nope", `{}`); code != 404 {
		t.Errorf("no such chat: %d", code)
	}
	if c.newConnectorTools("nope", &User{}, "") != nil || c.newConnectorTools(uch.ID, nil, "") != nil {
		t.Error("tools without a chat or a person")
	}
}

func TestConnectorToolOffers(t *testing.T) {
	c, a, _, _, id := connFixture(t)
	a.Connectors = []string{"gone", id}
	long := strings.Repeat("d", 700)
	c.conn.items[0].Tools = []mcpToolInfo{
		{Name: "no schema", Description: long},
		{Name: "odd", Schema: map[string]any{"type": "string"}},
		{Name: "good", Schema: map[string]any{"type": "object", "title": "kept"}},
		{Name: strings.Repeat("same", 20) + "1"}, {Name: strings.Repeat("same", 20) + "2"}, {Name: strings.Repeat("same", 20) + "3"},
	}
	cn := c.newConnectorTools(a.ID, &User{ID: adminID, Role: roleAdmin}, "")
	seen := map[string]bool{}
	for i, d := range cn.defs {
		if d.Params["type"] != "object" || len(d.Name) > 64 || seen[d.Name] || !cn.has(d.Name) || cn.items[d.Name].tool.Name != c.conn.items[0].Tools[i].Name {
			t.Errorf("tool %d: %+v", i, d)
		}
		seen[d.Name] = true
	}
	if d := cn.defs[0]; !strings.HasPrefix(d.Description, "[Home Tools] ddd") || len(d.Description) != 600 {
		t.Errorf("%d characters of description", len(d.Description))
	}
	if cn.defs[2].Params["title"] != "kept" || len(cn.defs) != 6 || cn.total != 6 {
		t.Errorf("%d tools: %+v", len(cn.defs), cn.defs[2])
	}
	if (*connectorTools)(nil).has("x") || (*connectorTools)(nil).shortlisted() {
		t.Error("no connectors at all")
	}
}

func TestConnectorShortlist(t *testing.T) {
	mk := func(names ...string) *connectorTools {
		cn := &connectorTools{}
		for _, n := range names {
			name, desc, _ := strings.Cut(n, "|")
			cn.defs = append(cn.defs, agentTool{Name: "mcp_x_" + name, Description: desc})
		}
		cn.total = len(cn.defs)
		return cn
	}
	names := func(ds []agentTool) string { return strings.ReplaceAll(clusterNames(ds), "mcp_x_", "") }
	many := []string{"list_issues", "calendar|Dates and issues", "weather", "a1", "a2", "a3", "a4", "a5", "a6", "a7", "a8", "a9"}
	cn := mk(many...)
	cn.shortlist("issues")
	if cn.shortlisted() || len(cn.defs) != connShortlistAt {
		t.Error("few tools were cut down")
	}
	many = append(many, "send_mail|For an issue")
	for _, q := range []string{"", "what can you do", "zebra"} {
		cn = mk(many...)
		cn.shortlist(q)
		if cn.shortlisted() || len(cn.defs) != len(many) {
			t.Errorf("%q says nothing about the tools, but: %s", q, names(cn.defs))
		}
	}
	cn = mk(many...)
	cn.shortlist("Which ISSUE is open?")
	if got := names(cn.defs); got != "list_issues,calendar,send_mail,all_tools" || len(cn.hidden) != len(many)-3 || !cn.shortlisted() {
		t.Errorf("%s, %d held back", got, len(cn.hidden))
	}
	all := cn.allTools()
	if !strings.HasPrefix(all, "All 13 outside tools") || strings.Count(all, "\n- ") != 13 || strings.Contains(all, "- all_tools") {
		t.Errorf("%s", all)
	}
	if n := len(cn.takeExpanded()); n != len(many)-3 {
		t.Errorf("%d tools added after all_tools", n)
	}
	if cn.takeExpanded() != nil {
		t.Error("added twice")
	}
	// More matches than fit: a match in the name goes before one in the description.
	var ts []string
	for i := range 10 {
		ts = append(ts, fmt.Sprintf("other%d|about mail", i))
	}
	cn = mk(append(ts, "mail_send", "mail_read", "mail_find")...)
	cn.shortlist("mail")
	if got := names(cn.defs); got != "other0,other1,other2,other3,other4,mail_send,mail_read,mail_find,all_tools" {
		t.Errorf("%s", got)
	}
}

func TestConnectorWords(t *testing.T) {
	if got := queryWords("Show me the CPU of node01, please: node01 or an über-box?"); !slices.Equal(got, []string{"box", "cpu", "node01", "über"}) {
		t.Errorf("%v", got)
	}
	set := wordSet("list-issues run cat calendars")
	for q, want := range map[string]bool{"issues": true, "issue": true, "calendars2": true, "cat": true, "cats": false, "ca": false, "cal": false, "runs": false, "tissue": false} {
		if got := wordMatch(set, q); got != want {
			t.Errorf("%s: %v", q, got)
		}
	}
	h := []ChatMessage{{Role: "user", Content: "one"}, {Role: "user", Content: "two"}, {Role: "assistant", Content: "three"}}
	if lastUserText(h) != "two" || lastUserText(h[:1]) != "one" || lastUserText(h[2:]) != "" {
		t.Error("lastUserText")
	}
}

// What the card shows of a call: every argument, in a fixed order, with long ones cut and counted.
func TestConnectorCardArguments(t *testing.T) {
	if got := connArgsText(map[string]any{"b": 1, "a": "x"}); got != "{\n  \"a\": \"x\",\n  \"b\": 1\n}" {
		t.Errorf("%s", got)
	}
	if got := connArgsText(nil); got != "{\n}" {
		t.Errorf("%q", got)
	}
	if got := connArgsText(map[string]any{"a": strings.Repeat("é", 398)}); strings.Contains(got, "more characters") { // 400 with its quotes
		t.Errorf("cut a value that fits: %s", got)
	}
	if got := connArgsText(map[string]any{"a": strings.Repeat("é", 401)}); !strings.Contains(got, "(3 more characters)") {
		t.Errorf("%s", got)
	}
	many := map[string]any{}
	for i := range 20 {
		many[fmt.Sprintf("k%02d", i)] = strings.Repeat("v", 390)
	}
	got := connArgsText(many)
	if !strings.HasSuffix(got, "\n}") || len(got) > 5000 {
		t.Errorf("%d bytes", len(got))
	}
	for k := range many {
		if !strings.Contains(got, k) {
			t.Errorf("%s is not on the card", k)
		}
	}
}

// A tool is judged as it is when it is called, not as it was when the answer began.
func TestConnectorCallsThatCannotRun(t *testing.T) {
	c, a, _, s, id := connFixture(t)
	a.Connectors = []string{id}
	postConn(t, c, "/api/connectors/"+id, `{"policies":{"echo":"always"}}`)
	ct := c.newClusterTools(a.ID, true, "")
	cn := c.newConnectorTools(a.ID, ct.user, "")
	run := func() string {
		return cn.run(context.Background(), ct, "mcp_home_tools_echo", map[string]any{"text": "hi"}, false)
	}
	if out := cn.run(context.Background(), ct, "mcp_nope", nil, false); !strings.Contains(out, "unknown tool") {
		t.Errorf("%q", out)
	}
	if out := run(); !strings.Contains(out, "echo: hi") || !strings.Contains(strings.Join(ct.allNotes(), "\n"), "Used Home Tools · echo") {
		t.Errorf("%q %v", out, ct.allNotes())
	}
	s.srv.Close()
	if out := run(); !strings.Contains(out, "did not answer") || !strings.Contains(strings.Join(ct.allNotes(), "\n"), "Failed: Home Tools · echo") {
		t.Errorf("%q %v", out, ct.allNotes())
	}
	c.conn.items[0].Tools = c.conn.items[0].Tools[:0]
	if out := run(); !strings.Contains(out, "no longer offers") {
		t.Errorf("%q", out)
	}
	c.conn.items = nil
	if out := run(); !strings.Contains(out, "switched off") {
		t.Errorf("%q", out)
	}
	if s.calls != 1 {
		t.Errorf("%d calls", s.calls)
	}
}
