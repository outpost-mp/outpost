package main

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// What a connector's server answers is outside input: Home Assistant's MCP server is one. Fuzz the client that
// reads it, with a reply as one JSON body or as an event stream.

type fuzzMCPReply struct {
	status int
	ctype  string
	body   []byte
}

func (r fuzzMCPReply) RoundTrip(q *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: r.status, Header: http.Header{"Content-Type": {r.ctype}, "Mcp-Session-Id": {"s"}},
		Body: io.NopCloser(strings.NewReader(string(r.body))), Request: q}, nil
}

func FuzzConnectorReply(f *testing.F) {
	ok := func(id, result string) string { return `{"jsonrpc":"2.0","id":` + id + `,"result":` + result + `}` }
	for _, s := range []string{
		ok("1", `{"protocolVersion":"2025-06-18"}`),
		ok("1", `{"tools":[{"name":"HassTurnOn","description":"Turns on a device","inputSchema":{"type":"object","properties":{"name":{"type":"string"},"domain":{"type":"array","items":{"type":"string"}}}},"annotations":{"readOnlyHint":false}}]}`),
		ok("1", `{"tools":[{"name":"x","inputSchema":{"type":"object","properties":{"a":{"type":"string","x-mcp-header":"A"}}}},{"name":"x"},{"name":""},null],"nextCursor":"c"}`),
		ok("1", `{"content":[{"type":"text","text":"{\"success\":true}"},{"type":"resource","resource":{"uri":"u","text":"t"}},{"type":"resource_link","name":"n","uri":"u"},{"type":"image"},null],"isError":false}`),
		ok("1", `{"content":null,"structuredContent":{"a":1e999},"isError":true}`),
		ok("1", `{"resultType":"input_required"}`),
		ok("1", `null`),
		`{"error":{"code":-32602,"message":"no","data":{"supported":["2026-07-28"]}}}`,
		`{"error":{"code":1e99,"data":[]}}`,
		"event: message\ndata: " + ok("1", `{"tools":[]}`) + "\n\n",
		"data: {\"id\":1,\"method\":\"ping\"}\n\ndata: {\"id\":1,\ndata: \"result\":{}}\n\n",
		"data:\n\ndata\n:\n",
		ok("1", `{"content":[{"type":"text","text":"s3cr3t-token \u0073ecret"}]}`),
		strings.Repeat("[", 20000),
		ok("1", `{"tools":[{"name":"deep","inputSchema":`+strings.Repeat(`{"properties":{"a":`, 3000)+`{}`+strings.Repeat(`}}`, 3000)+`}]}`),
	} {
		f.Add([]byte(s), 200, false)
		f.Add([]byte(s), 200, true)
		f.Add([]byte(s), 400, false)
	}
	f.Fuzz(func(t *testing.T, body []byte, status int, stream bool) {
		if len(body) > 1<<19 || status < 100 || status > 599 {
			return
		}
		ctype := "application/json"
		if stream {
			ctype = "text/event-stream"
		}
		client := func() *mcpClient {
			m, err := newMCPClient("http://homeassistant.example.local:8123/api/mcp/assist", "Authorization", "Bearer s3cr3t-token")
			if err != nil {
				t.Fatal(err)
			}
			m.hc.Transport = fuzzMCPReply{status, ctype, body}
			return m
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		start := time.Now()
		_ = client().initialize(ctx)
		// Past the start, so that the body is read as a tool list and as a tool's result (ids count from 1).
		m := client()
		m.ready = true
		tools, err := m.listTools(ctx)
		if err != nil && strings.Contains(err.Error(), "s3cr3t-token") {
			t.Fatalf("the token is in the error: %s", err)
		}
		if len(tools) > mcpClientMaxTools {
			t.Fatalf("%d tools", len(tools))
		}
		x := &Connector{ID: "ha", Name: "Home Assistant"}
		taken := map[string]connTool{}
		for _, tl := range tools {
			name := connToolName(x.Name, tl.Name, taken)
			if len(name) > 64 || !utf8.ValidString(name) {
				t.Fatalf("a tool name no model takes: %q", name)
			}
			taken[name] = connTool{}
			x.toolSig(tl)
		}
		m = client()
		m.ready = true
		text, _, err := m.callTool(ctx, mcpToolInfo{Name: "HassTurnOn"}, map[string]any{"name": "kitchen"})
		if strings.Contains(text, "s3cr3t-token") || err != nil && strings.Contains(err.Error(), "s3cr3t-token") {
			t.Fatal("the token came back out of the client")
		}
		if took := time.Since(start); took > 5*time.Second {
			t.Fatalf("took %s", took)
		}
	})
}
