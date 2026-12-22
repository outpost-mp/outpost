package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

// modernMCP is a server that speaks only MCP 2026-07-28 and checks what that version demands.
func modernMCP(t *testing.T, versions string, log *[]string) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var q struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				Name string         `json:"name"`
				Args map[string]any `json:"arguments"`
				Meta map[string]any `json:"_meta"`
			} `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&q)
		*log = append(*log, q.Method)
		fail := func(status, code int, msg, data string) {
			w.WriteHeader(status)
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"error":{"code":%d,"message":%q,"data":%s}}`, q.ID, code, msg, data)
		}
		v, _ := q.Params.Meta["io.modelcontextprotocol/protocolVersion"].(string)
		if v == "" {
			fail(400, -32602, "this server speaks 2026-07-28", "null")
			return
		}
		if r.Header.Get("MCP-Protocol-Version") != v || r.Header.Get("Mcp-Method") != q.Method || r.Header.Get("Mcp-Session-Id") != "" {
			fail(400, -32020, "headers", "null")
			return
		}
		if !strings.Contains(versions, `"`+v+`"`) {
			fail(400, -32022, "Unsupported protocol version", `{"supported":`+versions+`}`)
			return
		}
		res := ""
		switch q.Method {
		case "server/discover":
			res = `{"resultType":"complete","supportedVersions":` + versions + `,"capabilities":{"tools":{}}}`
		case "tools/list":
			res = `{"resultType":"complete","ttlMs":1,"cacheScope":"private","tools":[
			 {"name":"query","inputSchema":{"type":"object","properties":{"where":{"type":"object","properties":{"region":{"type":"string","x-mcp-header":"Region"}}},"n":{"type":"integer","x-mcp-header":"N"}}}},
			 {"name":"bad","inputSchema":{"type":"object","properties":{"a":{"type":"array","items":{"type":"string","x-mcp-header":"A"}}}}},
			 {"name":"ask"}]}`
		case "tools/call":
			if r.Header.Get("Mcp-Name") != q.Params.Name {
				fail(400, -32020, "name", "null")
				return
			}
			if q.Params.Name == "ask" {
				res = `{"resultType":"input_required","inputRequests":{}}`
				break
			}
			res = fmt.Sprintf(`{"resultType":"complete","content":[{"type":"text","text":%q}]}`, r.Header.Get("Mcp-Param-Region")+"|"+r.Header.Get("Mcp-Param-N"))
		default:
			fail(404, -32601, "Method not found", "null")
			return
		}
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":`+string(q.ID)+`,"result":`+res+`}`)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestMCPWithoutHandshake(t *testing.T) {
	var log []string
	srv := modernMCP(t, `["2026-07-28"]`, &log)
	m, err := newMCPClient(srv.URL, "", "")
	if err != nil {
		t.Fatal(err)
	}
	tools, err := m.listTools(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(tools) != 2 || tools[0].Name != "query" || tools[1].Name != "ask" {
		t.Fatalf("%+v", tools) // "bad" marks an argument that cannot be a header
	}
	out, _, err := m.callTool(context.Background(), tools[0], map[string]any{"where": map[string]any{"region": "Zürich"}, "n": float64(7)})
	if err != nil || out != "=?base64?WsO8cmljaA==?=|7" {
		t.Errorf("%q %v", out, err)
	}
	if _, _, err := m.callTool(context.Background(), tools[1], nil); err == nil || !strings.Contains(err.Error(), "ask something") {
		t.Errorf("a question instead of a result: %v", err)
	}
	if want := []string{"initialize", "server/discover", "tools/list", "tools/call", "tools/call"}; !reflect.DeepEqual(log, want) {
		t.Errorf("sent %v", log)
	}
}

func TestMCPNewerThanKnown(t *testing.T) {
	var log []string
	m, _ := newMCPClient(modernMCP(t, `["2027-05-01"]`, &log).URL, "", "")
	if _, err := m.listTools(context.Background()); err == nil || !strings.Contains(err.Error(), "2027-05-01") {
		t.Errorf("%v", err)
	}
}

// A server that is neither keeps its own first error.
func TestMCPNeither(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "teapot", 418) }))
	defer srv.Close()
	m, _ := newMCPClient(srv.URL, "", "")
	if _, err := m.listTools(context.Background()); err == nil || !strings.Contains(err.Error(), "418") {
		t.Errorf("%v", err)
	}
	if m.isModern() {
		t.Error("taken for a new server")
	}
}

func TestParamHeaders(t *testing.T) {
	for in, want := range map[string]string{
		`{"properties":{"a":{"type":"string","x-mcp-header":"A"}}}`:                                          "map[A:[a]]",
		`{"properties":{"x-mcp-header":{"type":"string"}}}`:                                                  "map[]",
		`{"properties":{"a":{"type":"string","default":{"x-mcp-header":"A"}}}}`:                              "map[]",
		`{"properties":{"a":{"type":"number","x-mcp-header":"A"}}}`:                                          "error",
		`{"properties":{"a":{"type":"string","x-mcp-header":"A\r\nX: y"}}}`:                                  "error",
		`{"properties":{"a":{"type":"string","x-mcp-header":""}}}`:                                           "error",
		`{"properties":{"a":{"type":"string","x-mcp-header":"A"},"b":{"type":"string","x-mcp-header":"a"}}}`: "error",
		`{"oneOf":[{"properties":{"a":{"type":"string","x-mcp-header":"A"}}}]}`:                              "error",
		`{"x-mcp-header":"A","type":"string"}`:                                                               "error",
	} {
		var s map[string]any
		if err := json.Unmarshal([]byte(in), &s); err != nil {
			t.Fatal(err)
		}
		hs, err := paramHeaders(s)
		if got := fmt.Sprint(hs); err != nil && want != "error" || err == nil && got != want {
			t.Errorf("%s: %s %v", in, got, err)
		}
	}
	for in, want := range map[string]string{"us-west1": "us-west1", " padded ": "=?base64?IHBhZGRlZCA=?=", "line1\nline2": "=?base64?bGluZTEKbGluZTI=?=", "=?base64?literal?=": "=?base64?PT9iYXNlNjQ/bGl0ZXJhbD89?="} {
		if got := mcpHeaderValue(in); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
}
