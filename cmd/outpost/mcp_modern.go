package main

// MCP 2026-07-28 for the client in mcp_client.go. That version has no initialize and no session: each request
// carries its version in _meta and in headers, tool arguments may have to be repeated in headers, and a
// server that wants to ask something answers with resultType "input_required" instead of a result.

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
)

const (
	mcpModernProto = "2026-07-28"
	mcpMeta        = "io.modelcontextprotocol/"

	mcpBadVersion     = -32022
	mcpHeaderMismatch = -32020
)

// mcpFail is an error the server gave as a JSON-RPC reply, whatever the HTTP status.
type mcpFail struct {
	Code      int
	Message   string
	Supported []string // versions, with mcpBadVersion
}

func (e *mcpFail) Error() string {
	if e.Code == mcpHeaderMismatch {
		return "the tool has changed on the server: refresh the connector's tools and try again"
	}
	return fmt.Sprintf("%s (code %d)", e.Message, e.Code)
}

// readRPCFail reads a JSON-RPC error reply, nil when b is something else.
func readRPCFail(b []byte) error {
	var r struct {
		Error *struct {
			Code    int             `json:"code"`
			Message string          `json:"message"`
			Data    json.RawMessage `json:"data"`
		} `json:"error"`
	}
	if json.Unmarshal(b, &r) != nil || r.Error == nil {
		return nil
	}
	e := &mcpFail{Code: r.Error.Code, Message: r.Error.Message}
	var d struct {
		Supported []string `json:"supported"`
	}
	_ = json.Unmarshal(r.Error.Data, &d)
	e.Supported = d.Supported
	return e
}

func needsInput(res json.RawMessage) error {
	var r struct {
		Type string `json:"resultType"`
	}
	if json.Unmarshal(res, &r) == nil && r.Type != "" && r.Type != "complete" {
		return errors.New("the server wants to ask something before it goes on, which Outpost cannot answer: give everything it needs in the first call")
	}
	return nil
}

func (m *mcpClient) isModern() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.modern
}

// tryModern is called when initialize failed with first. A server without initialize answers server/discover;
// any other keeps the first error.
func (m *mcpClient) tryModern(ctx context.Context, first error) error {
	// Only an answer that says "I do not know this". A refused sign-in or a server that cannot be reached would
	// give the same again.
	var status *mcpStatus
	var said *mcpFail
	if !errors.As(first, &said) && (!errors.As(first, &status) || status.code/100 != 4) {
		return first
	}
	m.mu.Lock()
	m.modern, m.proto = true, mcpModernProto
	m.mu.Unlock()
	res, err := m.post(ctx, "server/discover", nil, true)
	var d struct {
		Versions []string `json:"supportedVersions"`
	}
	var f *mcpFail
	if errors.As(err, &f) && f.Code == mcpBadVersion {
		d.Versions = f.Supported
	} else if err == nil {
		_ = json.Unmarshal(res, &d)
	}
	ok := slices.Contains(d.Versions, mcpModernProto)
	m.mu.Lock()
	m.modern, m.ready = ok, ok
	if !ok {
		m.proto = ""
	}
	m.mu.Unlock()
	if ok {
		return nil
	}
	if len(d.Versions) > 0 {
		return fmt.Errorf("the server speaks MCP version %s, which Outpost does not support", strings.Join(d.Versions[:min(len(d.Versions), 5)], ", "))
	}
	return first
}

// modernParams adds what every request must say.
func modernParams(params any, proto string) any {
	p := map[string]any{}
	if in, ok := params.(map[string]any); ok {
		maps.Copy(p, in)
	}
	p["_meta"] = map[string]any{
		mcpMeta + "protocolVersion":    proto,
		mcpMeta + "clientInfo":         map[string]any{"name": "outpost", "version": Version},
		mcpMeta + "clientCapabilities": map[string]any{},
	}
	return p
}

type toolSchemaKey struct{}

func withToolSchema(ctx context.Context, schema map[string]any) context.Context {
	return context.WithValue(ctx, toolSchemaKey{}, schema)
}

// modernHeaders repeats the parts of a request that must also be in headers.
func modernHeaders(ctx context.Context, method string, params any) map[string]string {
	h := map[string]string{"Mcp-Method": method}
	p, _ := params.(map[string]any)
	if name, ok := p["name"].(string); ok && method == "tools/call" {
		h["Mcp-Name"] = mcpHeaderValue(name)
		schema, _ := ctx.Value(toolSchemaKey{}).(map[string]any)
		hs, _ := paramHeaders(schema)
		for header, path := range hs {
			if v, ok := argAt(p["arguments"], path); ok {
				h["Mcp-Param-"+header] = mcpHeaderValue(v)
			}
		}
	}
	return h
}

// mcpHeaderValue writes a value so that it survives as an HTTP header.
func mcpHeaderValue(v string) string {
	plain := strings.TrimSpace(v) == v && !(strings.HasPrefix(v, "=?base64?") && strings.HasSuffix(v, "?="))
	for _, r := range v {
		plain = plain && (r >= 0x20 && r <= 0x7e || r == '\t')
	}
	if plain {
		return v
	}
	return "=?base64?" + base64.StdEncoding.EncodeToString([]byte(v)) + "?="
}

// paramHeaders finds the arguments that a tool wants repeated in headers ("x-mcp-header" in its schema): the
// header's name and the way to the argument. An error means the marks break the protocol's rules.
func paramHeaders(schema map[string]any) (map[string][]string, error) {
	out := map[string][]string{}
	seen := map[string]bool{}
	found := 0
	var walk func(s map[string]any, path []string) error
	walk = func(s map[string]any, path []string) error {
		if raw, ok := s["x-mcp-header"]; ok {
			name, _ := raw.(string)
			kind, _ := s["type"].(string)
			if len(path) == 0 || name == "" || len(name) > 100 || strings.Trim(name, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789!#$%&'*+-.^_`|~") != "" ||
				seen[strings.ToLower(name)] || kind != "string" && kind != "integer" && kind != "boolean" {
				return errors.New("a bad x-mcp-header mark")
			}
			seen[strings.ToLower(name)] = true
			out[name] = slices.Clone(path)
			found++
		}
		props, _ := s["properties"].(map[string]any)
		for k, v := range props {
			if sub, ok := v.(map[string]any); ok && len(path) < 16 {
				if err := walk(sub, append(path, k)); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := walk(schema, nil); err != nil {
		return nil, err
	}
	if countMarks(schema, 0) != found {
		return nil, errors.New("an x-mcp-header mark in a place that is not allowed")
	}
	return out, nil
}

// countMarks counts the marks anywhere in a schema. A property may itself be called "x-mcp-header": the names
// under "properties" are not keywords.
func countMarks(v any, depth int) int {
	n := 0
	if depth > 64 {
		return 0
	}
	switch x := v.(type) {
	case map[string]any:
		for k, in := range x {
			if k == "x-mcp-header" {
				n++
				continue
			}
			if props, ok := in.(map[string]any); ok && k == "properties" {
				for _, p := range props {
					n += countMarks(p, depth+1)
				}
				continue
			}
			if k != "default" && k != "const" && k != "enum" && k != "examples" { // data, not schema
				n += countMarks(in, depth+1)
			}
		}
	case []any:
		for _, in := range x {
			n += countMarks(in, depth+1)
		}
	}
	return n
}

// argAt reads one argument as text; false when it is not there.
func argAt(args any, path []string) (string, bool) {
	for _, k := range path {
		m, ok := args.(map[string]any)
		if !ok {
			return "", false
		}
		args = m[k]
	}
	switch v := args.(type) {
	case string:
		return v, true
	case bool:
		return strconv.FormatBool(v), true
	case float64:
		if v == math.Trunc(v) && math.Abs(v) < 1<<53 {
			return strconv.FormatInt(int64(v), 10), true
		}
	case int:
		return strconv.Itoa(v), true
	case json.Number:
		return v.String(), true
	}
	return "", false
}
