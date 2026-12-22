package main

// A small MCP client (Streamable HTTP) for connectors: outside MCP servers that Outpost's chat can use
// (connectors.go). It speaks JSON-RPC 2.0 over POST, accepts a JSON or an event-stream reply, keeps the
// Mcp-Session-Id the server hands out, and re-initializes once when the server forgets the session.
// No stdio servers (they would run programs on the controller). The credential is a static header or, when
// an admin signed the connector in, an OAuth access token (connectors_oauth.go).

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	mcpClientTimeout  = 60 * time.Second
	mcpClientMaxReply = 2 << 20
	mcpClientMaxTools = 200
	mcpClientProto    = "2025-06-18" // what we offer first
)

// mcpKnownProtos are the protocol versions this client speaks; the server picks one in its initialize reply.
var mcpKnownProtos = []string{"2024-11-05", "2025-03-26", "2025-06-18", "2025-11-25"}

type mcpClient struct {
	url        string
	headerName string
	headerVal  string
	hc         *http.Client
	// bearer, when set, gives the OAuth access token for a request. stale is a token the server just refused:
	// the answer is then a renewed token or an error.
	bearer func(ctx context.Context, stale string) (string, error)

	mu      sync.Mutex
	session string
	proto   string // negotiated; "" until initialize answers
	ready   bool
	nextID  int
}

// newMCPClient never follows redirects: a connector is exactly the address an admin typed.
func newMCPClient(rawURL, headerName, headerVal string) (*mcpClient, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return nil, errors.New("the address must be an http(s) link")
	}
	return &mcpClient{url: u.String(), headerName: headerName, headerVal: headerVal,
		hc: &http.Client{Timeout: mcpClientTimeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}

type mcpToolInfo struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	Schema      map[string]any `json:"input_schema,omitempty"`
	ReadOnly    bool           `json:"read_only,omitempty"` // the server's own hint; never trusted for policy
}

// mcpTokenRefused is a 401 for a request that carried an OAuth token.
type mcpTokenRefused struct{ token string }

func (e *mcpTokenRefused) Error() string { return "the server refused the sign-in (HTTP 401)" }

// post sends one JSON-RPC message. A notification (wantID false) expects no body. When the server refuses the
// OAuth token it is renewed and the message sent once more.
func (m *mcpClient) post(ctx context.Context, method string, params any, wantID bool) (json.RawMessage, error) {
	res, err := m.postOnce(ctx, method, params, wantID, "")
	var ref *mcpTokenRefused
	if errors.As(err, &ref) {
		tok, terr := m.bearer(ctx, ref.token)
		if terr != nil {
			return nil, terr
		}
		if tok == "" || tok == ref.token {
			return nil, errOAuthSignIn
		}
		if res, err = m.postOnce(ctx, method, params, wantID, tok); errors.As(err, &ref) {
			return nil, errOAuthSignIn
		}
	}
	return res, err
}

func (m *mcpClient) postOnce(ctx context.Context, method string, params any, wantID bool, token string) (json.RawMessage, error) {
	if m.bearer != nil && token == "" {
		var err error
		if token, err = m.bearer(ctx, ""); err != nil {
			return nil, err
		}
	}
	m.mu.Lock()
	m.nextID++
	id := m.nextID
	sess := m.session
	proto := m.proto
	m.mu.Unlock()
	if proto == "" {
		proto = mcpClientProto
	}
	msg := map[string]any{"jsonrpc": "2.0", "method": method}
	if params != nil {
		msg["params"] = params
	}
	if wantID {
		msg["id"] = id
	}
	body, _ := json.Marshal(msg)
	req, err := http.NewRequestWithContext(ctx, "POST", m.url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("MCP-Protocol-Version", proto)
	if sess != "" {
		req.Header.Set("Mcp-Session-Id", sess)
	}
	if m.headerName != "" && m.headerVal != "" {
		req.Header.Set(m.headerName, m.headerVal)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token) // after the static header: the sign-in wins over a saved Authorization
	}
	resp, err := m.hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if s := resp.Header.Get("Mcp-Session-Id"); s != "" {
		m.mu.Lock()
		m.session = s
		m.mu.Unlock()
	}
	if resp.StatusCode == 404 && sess != "" {
		return nil, errMCPSessionGone
	}
	if resp.StatusCode/100 == 3 {
		return nil, errors.New("the server redirected the request; use its final address")
	}
	if resp.StatusCode == 401 && token != "" {
		return nil, &mcpTokenRefused{token: token}
	}
	if resp.StatusCode == 403 && token != "" {
		return nil, errors.New("the server refused the request (HTTP 403): the sign-in may lack a permission this needs; sign in again")
	}
	if resp.StatusCode == 401 || resp.StatusCode == 403 {
		return nil, fmt.Errorf("the server refused the request (HTTP %d): check the header", resp.StatusCode)
	}
	if resp.StatusCode/100 != 2 {
		return nil, fmt.Errorf("the server answered %s", httpSays(resp.StatusCode))
	}
	if !wantID {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		return nil, nil
	}
	var raw []byte
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		raw, err = readSSEReply(resp.Body, id)
	} else {
		raw, err = io.ReadAll(io.LimitReader(resp.Body, mcpClientMaxReply+1))
		if err == nil && len(raw) > mcpClientMaxReply {
			err = errors.New("the server's reply is larger than 2 MB: ask for less at a time")
		}
	}
	if err != nil {
		return nil, err
	}
	var rr struct {
		Result json.RawMessage `json:"result"`
		Error  *rpcErr         `json:"error"`
	}
	if err := json.Unmarshal(raw, &rr); err != nil {
		return nil, errors.New("the server's reply is not MCP: check the address, which often ends in /mcp")
	}
	if rr.Error != nil {
		return nil, fmt.Errorf("%s (code %d)", rr.Error.Message, rr.Error.Code)
	}
	return rr.Result, nil
}

var errMCPSessionGone = errors.New("the server forgot the session: try again")

// readSSEReply returns the data of the event that answers request id.
func readSSEReply(r io.Reader, id int) ([]byte, error) {
	sc := bufio.NewScanner(io.LimitReader(r, mcpClientMaxReply+1))
	sc.Buffer(make([]byte, 64<<10), mcpClientMaxReply+1)
	var data []string
	flush := func() []byte {
		if len(data) == 0 {
			return nil
		}
		d := strings.Join(data, "\n")
		data = nil
		var probe struct {
			ID json.RawMessage `json:"id"`
		}
		if json.Unmarshal([]byte(d), &probe) == nil && string(probe.ID) == fmt.Sprint(id) {
			return []byte(d)
		}
		return nil
	}
	for sc.Scan() {
		line := sc.Text()
		switch {
		case line == "":
			if d := flush(); d != nil {
				return d, nil
			}
		case strings.HasPrefix(line, "data:"):
			data = append(data, strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
		}
	}
	if d := flush(); d != nil {
		return d, nil
	}
	if sc.Err() != nil {
		return nil, errors.New("the server's reply is larger than 2 MB or was cut off")
	}
	return nil, errors.New("the server's event stream ended without an answer: try again")
}

func (m *mcpClient) initialize(ctx context.Context) error {
	m.mu.Lock()
	m.session, m.proto, m.ready = "", "", false
	m.mu.Unlock()
	res, err := m.post(ctx, "initialize", map[string]any{"protocolVersion": mcpClientProto, "capabilities": map[string]any{},
		"clientInfo": map[string]any{"name": "outpost", "version": Version}}, true)
	if err != nil {
		return err
	}
	var ir struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	_ = json.Unmarshal(res, &ir)
	if ir.ProtocolVersion != "" {
		if !slices.Contains(mcpKnownProtos, ir.ProtocolVersion) {
			return fmt.Errorf("the server speaks MCP version %s, which Outpost does not support", ir.ProtocolVersion)
		}
		m.mu.Lock()
		m.proto = ir.ProtocolVersion
		m.mu.Unlock()
	}
	if _, err := m.post(ctx, "notifications/initialized", nil, false); err != nil {
		return err
	}
	m.mu.Lock()
	m.ready = true
	m.mu.Unlock()
	return nil
}

// call sends one request, initializing first and once more when the server forgot the session.
func (m *mcpClient) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	m.mu.Lock()
	ready := m.ready
	m.mu.Unlock()
	if !ready {
		if err := m.initialize(ctx); err != nil {
			return nil, err
		}
	}
	res, err := m.post(ctx, method, params, true)
	if errors.Is(err, errMCPSessionGone) {
		if err = m.initialize(ctx); err != nil {
			return nil, err
		}
		res, err = m.post(ctx, method, params, true)
	}
	return res, err
}

// listTools returns the server's tools (at most mcpClientMaxTools).
func (m *mcpClient) listTools(ctx context.Context) ([]mcpToolInfo, error) {
	var out []mcpToolInfo
	cursor := ""
	for page := 0; page < 20 && len(out) < mcpClientMaxTools; page++ {
		var params any
		if cursor != "" {
			params = map[string]any{"cursor": cursor}
		}
		res, err := m.call(ctx, "tools/list", params)
		if err != nil {
			return nil, err
		}
		var tr struct {
			Tools []struct {
				Name        string         `json:"name"`
				Description string         `json:"description"`
				InputSchema map[string]any `json:"inputSchema"`
				Annotations struct {
					ReadOnly bool `json:"readOnlyHint"`
				} `json:"annotations"`
			} `json:"tools"`
			NextCursor string `json:"nextCursor"`
		}
		if err := json.Unmarshal(res, &tr); err != nil {
			return nil, errors.New("the server's tool list could not be read: check that the address is an MCP server")
		}
		for _, t := range tr.Tools {
			if t.Name != "" && len(out) < mcpClientMaxTools {
				out = append(out, mcpToolInfo{Name: t.Name, Description: t.Description, Schema: t.InputSchema, ReadOnly: t.Annotations.ReadOnly})
			}
		}
		if tr.NextCursor == "" {
			break
		}
		cursor = tr.NextCursor
	}
	return out, nil
}

// callTool runs a tool and returns its text; images and other content are dropped with a note.
func (m *mcpClient) callTool(ctx context.Context, name string, args map[string]any) (string, bool, error) {
	if args == nil {
		args = map[string]any{}
	}
	res, err := m.call(ctx, "tools/call", map[string]any{"name": name, "arguments": args})
	if err != nil {
		return "", false, err
	}
	var cr struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		IsError bool `json:"isError"`
	}
	if err := json.Unmarshal(res, &cr); err != nil {
		return "", false, errors.New("the tool's result could not be read: try again, and tell whoever runs the server if it repeats")
	}
	var sb strings.Builder
	dropped := 0
	for _, c := range cr.Content {
		if c.Type == "text" {
			if sb.Len() > 0 {
				sb.WriteString("\n")
			}
			sb.WriteString(c.Text)
		} else {
			dropped++
		}
	}
	if dropped > 0 {
		fmt.Fprintf(&sb, "\n[%d non-text part(s) of the result were left out]", dropped)
	}
	return sb.String(), cr.IsError, nil
}
