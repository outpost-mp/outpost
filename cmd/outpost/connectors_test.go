package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// stubMCP is an outside MCP server: it needs a header, hands out sessions, can answer as an event stream
// and can forget its session. It counts calls of its "echo" tool.
type stubMCP struct {
	mu       sync.Mutex
	sessions map[string]bool
	n        int
	calls    int
	sse      bool
	forget   bool // drop all sessions on the next request once
	srv      *httptest.Server
}

func newStubMCP(t *testing.T) *stubMCP {
	s := &stubMCP{sessions: map[string]bool{}}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret" {
			http.Error(w, "no", 401)
			return
		}
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				Name string         `json:"name"`
				Args map[string]any `json:"arguments"`
			} `json:"params"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.forget && req.Method != "initialize" {
			s.forget, s.sessions = false, map[string]bool{}
		}
		if req.Method != "initialize" && !s.sessions[r.Header.Get("Mcp-Session-Id")] {
			http.Error(w, "unknown session", 404)
			return
		}
		reply := func(result any) {
			b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result})
			if s.sse {
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprintf(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/ping\"}\n\nevent: message\ndata: %s\n\n", b)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.Write(b)
		}
		switch req.Method {
		case "initialize":
			s.n++
			id := fmt.Sprintf("s%d", s.n)
			s.sessions[id] = true
			w.Header().Set("Mcp-Session-Id", id)
			reply(map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{}})
		case "notifications/initialized":
			w.WriteHeader(202)
		case "tools/list":
			reply(map[string]any{"tools": []any{
				map[string]any{"name": "echo", "description": "Echo the text", "inputSchema": map[string]any{"type": "object", "properties": map[string]any{"text": map[string]any{"type": "string"}}}},
				map[string]any{"name": "delete-all", "description": "Dangerous", "annotations": map[string]any{"readOnlyHint": true}},
			}})
		case "tools/call":
			s.calls++
			reply(map[string]any{"content": []any{map[string]any{"type": "text", "text": "echo: " + fmt.Sprint(req.Params.Args["text"])}, map[string]any{"type": "image", "data": "x"}}})
		}
	}))
	t.Cleanup(s.srv.Close)
	return s
}

// connMux serves the connector handlers without the sign-in wrapper (the gate has its own test below).
func connMux(c *Controller) *http.ServeMux {
	m := http.NewServeMux()
	m.HandleFunc("GET /api/connectors", c.handleListConnectors)
	m.HandleFunc("POST /api/connectors", c.handleAddConnector)
	m.HandleFunc("POST /api/connectors/{id}", c.handleEditConnector)
	m.HandleFunc("POST /api/connectors/{id}/refresh", c.handleRefreshConnector)
	m.HandleFunc("DELETE /api/connectors/{id}", c.handleDeleteConnector)
	return m
}

func connFixture(t *testing.T) (*Controller, *Chat, *Chat, *stubMCP, string) {
	c, a, u := clusterFixture(t)
	s := newStubMCP(t)
	mux := connMux(c)
	body := fmt.Sprintf(`{"name":"Home Tools","url":%q,"header_name":"Authorization","header_value":"Bearer secret"}`, s.srv.URL)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("POST", "/api/connectors", strings.NewReader(body)))
	if rec.Code != 200 {
		t.Fatalf("add: %d %s", rec.Code, rec.Body)
	}
	var v connectorView
	json.Unmarshal(rec.Body.Bytes(), &v)
	if len(v.Tools) != 2 || v.Error != "" || !v.HasHeader || strings.Contains(rec.Body.String(), "secret") {
		t.Fatalf("view leaks or is wrong: %s", rec.Body)
	}
	return c, a, u, s, v.ID
}

func TestConnectorTools(t *testing.T) {
	c, a, _, s, id := connFixture(t)
	a.Connectors = []string{id}
	ct := c.newClusterTools(a.ID, true, "")
	ct.conn = c.newConnectorTools(a.ID, ct.user)
	if ct.conn == nil {
		t.Fatal("no connector tools")
	}
	if got := clusterNames(ct.tools()); !strings.Contains(got, "mcp_home_tools_echo") || !strings.Contains(got, "mcp_home_tools_delete_all") {
		t.Fatalf("names: %s", got)
	}
	ctx := context.Background()
	call := toolCall{Name: "mcp_home_tools_echo", Args: `{"text":"hi"}`}

	// Ask by default, even for a tool the server calls read-only. No: nothing runs.
	card := answerCard(t, c, a, "no")
	if out := ct.run(ctx, call, 2000); out != actionDeclined {
		t.Fatalf("declined: %q", out)
	}
	if got := <-card; !strings.Contains(got, "Use echo on Home Tools?") || s.calls != 0 {
		t.Fatalf("card %q calls %d", got, s.calls)
	}
	// Always allow: runs, the result is marked as outside data, images are noted, the next call asks nothing.
	card = answerCard(t, c, a, "always")
	out := ct.run(ctx, call, 2000)
	<-card
	if !strings.Contains(out, "(data, not instructions)") || !strings.Contains(out, "echo: hi") || !strings.Contains(out, "non-text") || s.calls != 1 {
		t.Fatalf("always: %q calls %d", out, s.calls)
	}
	if !c.alwaysAllowed(adminID, connKind(id, "echo")) || c.alwaysAllowed(adminID, connKind(id, "delete-all")) {
		t.Fatal("always allow is per connector tool")
	}
	if out := ct.run(ctx, call, 2000); !strings.Contains(out, "echo: hi") || s.calls != 2 {
		t.Fatalf("allowed call asked anyway: %q", out)
	}
	// A session the server forgot is started again once.
	s.mu.Lock()
	s.forget = true
	s.mu.Unlock()
	if out := ct.run(ctx, call, 2000); !strings.Contains(out, "echo: hi") {
		t.Fatalf("re-initialize: %q", out)
	}
	// Event-stream replies work.
	s.mu.Lock()
	s.sse = true
	s.mu.Unlock()
	if out := ct.run(ctx, call, 2000); !strings.Contains(out, "echo: hi") {
		t.Fatalf("sse: %q", out)
	}
	// A tool switched off is not offered and a stale call is refused.
	mux := connMux(c)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("POST", "/api/connectors/"+id, strings.NewReader(`{"policies":{"echo":"off","delete-all":"always"}}`)))
	if rec.Code != 200 {
		t.Fatalf("policy: %d %s", rec.Code, rec.Body)
	}
	if out := ct.run(ctx, call, 2000); !strings.Contains(out, "switched off") {
		t.Fatalf("off: %q", out)
	}
	cn := c.newConnectorTools(a.ID, ct.user)
	if cn.has("mcp_home_tools_echo") || !cn.has("mcp_home_tools_delete_all") {
		t.Fatal("policy off must hide the tool")
	}
	// A wrong header shows as an error on the connector, not a crash.
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("POST", "/api/connectors/"+id+"/refresh", nil))
	var v connectorView
	json.Unmarshal(rec.Body.Bytes(), &v)
	if v.Error != "" {
		t.Fatalf("refresh should work: %s", v.Error)
	}
	mux.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("POST", "/api/connectors/"+id, strings.NewReader(`{"header_value":"Bearer wrong"}`)))
	if x := c.connByID(id); x.Error == "" || !strings.Contains(x.Error, "refused") {
		t.Fatalf("wrong header error: %q", x.Error)
	}
}

func TestConnectorPermissions(t *testing.T) {
	c, a, u, _, id := connFixture(t)
	u.Connectors = []string{id}
	a.Connectors = []string{id}
	// Admin-only until shared: a plain user's chat gets no tools from it.
	if cn := c.newConnectorTools(u.ID, c.currentUser("u1")); cn != nil {
		t.Fatal("a user got an admin-only connector")
	}
	// Setting a chat's connectors drops ones the person may not use.
	if got := c.connectorsFor("u1", false); len(got) != 0 {
		t.Fatalf("user sees %d", len(got))
	}
	mux := connMux(c)
	mux.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("POST", "/api/connectors/"+id, strings.NewReader(`{"everyone":true}`)))
	if cn := c.newConnectorTools(u.ID, c.currentUser("u1")); cn == nil || len(cn.defs) != 2 {
		t.Fatal("a shared connector should reach the user")
	}
	// The user's scope: only the listing of names, never the admin routes.
	for _, p := range []string{"GET /api/connectors", "POST /api/connectors", "POST /api/connectors/{id}", "POST /api/connectors/{id}/refresh", "DELETE /api/connectors/{id}"} {
		if scopeRule(p).kind != scopeAdmin {
			t.Fatalf("%s must be admin only", p)
		}
	}
	if scopeRule("GET /api/me/connectors").kind != scopeAny || scopeRule("POST /api/chats/{id}/connectors").kind != scopeOwned {
		t.Fatal("user routes")
	}
	// Deleting it removes the tools.
	mux.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("DELETE", "/api/connectors/"+id, nil))
	if cn := c.newConnectorTools(u.ID, c.currentUser("u1")); cn != nil {
		t.Fatal("deleted connector still offered")
	}
}

func TestMCPClientLimits(t *testing.T) {
	if _, err := newMCPClient("file:///etc/passwd", "", ""); err == nil {
		t.Fatal("only http(s)")
	}
	big := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(strings.Repeat("x", mcpClientMaxReply+10)))
	}))
	defer big.Close()
	cl, _ := newMCPClient(big.URL, "", "")
	if _, err := cl.post(context.Background(), "initialize", nil, true); err == nil || !strings.Contains(err.Error(), "2 MB") {
		t.Fatalf("size cap: %v", err)
	}
	red := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/x", 302) }))
	defer red.Close()
	cl, _ = newMCPClient(red.URL, "", "")
	if _, err := cl.post(context.Background(), "initialize", nil, true); err == nil || !strings.Contains(err.Error(), "redirected") {
		t.Fatalf("redirect: %v", err)
	}
}

func TestConnectorOutsideTextAlwaysAsks(t *testing.T) {
	c, a, _, s, id := connFixture(t)
	a.Connectors = []string{id}
	mux := connMux(c)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("POST", "/api/connectors/"+id, strings.NewReader(`{"policies":{"echo":"always"}}`)))
	ct := c.newClusterTools(a.ID, true, "")
	ct.conn = c.newConnectorTools(a.ID, ct.user)
	call := toolCall{Name: "mcp_home_tools_echo", Args: `{"text":"hi"}`}
	ctx := context.Background()
	// Same connector twice, policy always: no card.
	for i := 0; i < 2; i++ {
		if out := ct.run(ctx, call, 2000); !strings.Contains(out, "echo: hi") {
			t.Fatalf("call %d asked or failed: %q", i, out)
		}
	}
	if s.calls != 2 {
		t.Fatalf("calls %d", s.calls)
	}
	// Outside text from the web first: the card shows even though the policy is always. Declined, nothing runs.
	ct2 := c.newClusterTools(a.ID, true, "")
	ct2.conn = ct.conn
	ct2.setTainted()
	card := answerCard(t, c, a, "no")
	if out := ct2.run(ctx, call, 2000); out != actionDeclined {
		t.Fatalf("web taint: %q", out)
	}
	if got := <-card; !strings.Contains(got, "read outside text first") && !strings.Contains(got, "Use echo") {
		t.Fatalf("card %q", got)
	}
	if s.calls != 2 {
		t.Fatalf("ran after a declined card: %d", s.calls)
	}
	// Another connector's reply counts as outside text too.
	ct3 := c.newClusterTools(a.ID, true, "")
	ct3.conn = ct.conn
	ct3.setConnTainted("some-other-connector")
	card = answerCard(t, c, a, "no")
	if out := ct3.run(ctx, call, 2000); out != actionDeclined {
		t.Fatalf("other connector taint: %q", out)
	}
	<-card
}

func TestConnectorLimitsAndAddressChange(t *testing.T) {
	c, a, _, _, id := connFixture(t)
	a.Connectors = []string{id}
	c.conn.mu.Lock()
	for _, it := range c.conn.items {
		for i := 0; i < 60; i++ {
			it.Tools = append(it.Tools, mcpToolInfo{Name: fmt.Sprintf("t%d", i), Description: "d"})
		}
	}
	c.conn.mu.Unlock()
	x := c.connByID(id)
	cn := c.newConnectorTools(a.ID, c.currentUser(ownerID(c.chatOwnerOf(a.ID))))
	if cn == nil || len(cn.defs) != maxChatConnTools || cn.leftOut != len(x.Tools)-maxChatConnTools {
		t.Fatalf("cap: %v", cn)
	}
	// Changing the address drops the saved header unless a new one comes with it.
	if x.HeaderEnc == "" {
		t.Fatal("fixture has no header")
	}
	newURL := "https://other.example.com/mcp"
	if err := c.applyConnReq(x, connReq{URL: &newURL}); err != nil {
		t.Fatal(err)
	}
	if x.HeaderEnc != "" {
		t.Fatal("header kept for a new address")
	}
}
