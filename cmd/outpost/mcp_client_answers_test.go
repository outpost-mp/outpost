package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// answerMCP is an outside MCP server that gives one fixed result for every tool, and forgets its sessions on request in the
// way the official library's example does: with a 400.
func answerMCP(t *testing.T, result string, forget *bool) *mcpClient {
	n, live := 0, ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		if *forget {
			live, *forget = "", false
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case req.Method == "initialize":
			n++
			live = fmt.Sprint("s", n)
			w.Header().Set("Mcp-Session-Id", live)
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":"2025-06-18"}}`, req.ID)
		case r.Header.Get("Mcp-Session-Id") != live:
			w.WriteHeader(400)
			fmt.Fprint(w, `{"jsonrpc":"2.0","error":{"code":-32000,"message":"Bad Request: No valid session ID provided"},"id":null}`)
		case req.Method == "tools/call":
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":%s}`, req.ID, result)
		default:
			w.WriteHeader(202)
		}
	}))
	t.Cleanup(srv.Close)
	m, err := newMCPClient(srv.URL, "", "")
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// A connector whose server was restarted failed every call from then on, until the controller was restarted too.
func TestConnectorServerThatForgotItsSession(t *testing.T) {
	forget := false
	m := answerMCP(t, `{"content":[{"type":"text","text":"fine"}]}`, &forget)
	for i := range 3 {
		forget = i == 1
		if text, _, err := m.callTool(t.Context(), mcpToolInfo{Name: "x"}, nil); err != nil || text != "fine" {
			t.Errorf("call %d: %q %v", i, text, err)
		}
	}
}

// A file's text in a tool's answer was left out as "non-text": GitHub's own server gives the contents of a file this way.
func TestConnectorAnswersWithAFile(t *testing.T) {
	for result, want := range map[string]string{
		`{"content":[{"type":"text","text":"downloaded"},{"type":"resource","resource":{"uri":"repo://a/main.go","text":"package main"}}]}`: "downloaded\n[repo://a/main.go]\npackage main",
		`{"content":[{"type":"resource_link","name":"notes","uri":"file:///n.md"}]}`:                                                        "[link] notes file:///n.md",
		`{"content":[],"structuredContent":{"temp":21}}`:                                                                                    `{"temp":21}`,
	} {
		forget := false
		text, _, err := answerMCP(t, result, &forget).callTool(t.Context(), mcpToolInfo{Name: "x"}, nil)
		if err != nil || text != want {
			t.Errorf("%s: %q %v", result, text, err)
		}
	}
	forget := false
	text, _, _ := answerMCP(t, `{"content":[{"type":"resource","resource":{"uri":"a.png","blob":"AA=="}}]}`, &forget).callTool(t.Context(), mcpToolInfo{Name: "x"}, nil)
	if !strings.Contains(text, "left out") {
		t.Errorf("a picture: %q", text)
	}
}

// A tool that says something about a session of its own has answered: asking again would do its work twice.
func TestConnectorToolThatSpeaksOfASession(t *testing.T) {
	for body, want := range map[string]bool{
		`{"jsonrpc":"2.0","error":{"code":-32000,"message":"Bad Request: No valid session ID provided"},"id":null}`: true,
		`Invalid session ID`: true,
		`{"jsonrpc":"2.0","error":{"code":-32602,"message":"Checkout session cs_1 not found"},"id":7}`: false,
		`{"error":"bad arguments"}`: false,
	} {
		if got := mcpLostSession([]byte(body)); got != want {
			t.Errorf("%s: %v", body, got)
		}
	}
}
