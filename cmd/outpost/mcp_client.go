package main

// A small MCP client (Streamable HTTP) for connectors: outside MCP servers that Outpost's chat can use
// (connectors.go). It speaks JSON-RPC 2.0 over POST, accepts a JSON or an event-stream reply, keeps the
// Mcp-Session-Id the server hands out, and re-initializes once when the server forgets the session.
// Servers of MCP 2026-07-28 and later have no session and no initialize: every request says its version
// (mcp_modern.go). The old way is tried first, so a server that speaks both is used as it always was.
// A stdio server is a program on a node (controller_mcp.go): the messages are the same, and send carries them. The credential is a static header or, when
// an admin signed the connector in, an OAuth access token (connectors_oauth.go).

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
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
	// send, when set, carries a message to a program on a node instead of posting it. The answer is the whole reply.
	send func(ctx context.Context, method string, msg []byte, wantID bool) ([]byte, error)

	reset func() // ends the program after a failed start: it must not get a second initialize

	// hide lists what must never come back out of this client: the header value, keys in the address, sign-in
	// tokens, a program's own settings. A careless server repeats them ("invalid key sk-..."), and what a
	// connector says goes to models, into chats of people who are not admins, and into the saved error.
	hide   func() []string
	tokens []string // sign-in tokens this client has sent (under mu), newest last

	initMu sync.Mutex // one initialize at a time: a program must not get two

	mu      sync.Mutex
	session string
	proto   string // negotiated; "" until initialize answers
	modern  bool   // the server has no initialize (mcp_modern.go)
	ready   bool
	began   int // how often it was initialized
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
	res, err := m.postRaw(ctx, method, params, wantID)
	forms := m.secretForms()
	if len(forms) == 0 {
		return res, err
	}
	return hideSecretsJSON(res, forms), hideSecretsErr(err, forms)
}

// secretForms is everything post takes out of answers and errors.
func (m *mcpClient) secretForms() []string {
	vals := []string{m.headerVal}
	vals = append(vals, addrSecrets(m.url)...)
	if m.hide != nil {
		vals = append(vals, m.hide()...)
	}
	m.mu.Lock()
	vals = append(vals, m.tokens...)
	m.mu.Unlock()
	return secretForms(vals...)
}

func (m *mcpClient) postRaw(ctx context.Context, method string, params any, wantID bool) (json.RawMessage, error) {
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
	modern := m.modern
	m.mu.Unlock()
	if proto == "" {
		proto = mcpClientProto
	}
	msg := map[string]any{"jsonrpc": "2.0", "method": method}
	if modern {
		params = modernParams(params, proto)
	}
	if params != nil {
		msg["params"] = params
	}
	if wantID {
		msg["id"] = id
	}
	body, _ := json.Marshal(msg)
	if m.send != nil {
		raw, err := m.send(ctx, method, body, wantID)
		if err != nil || !wantID {
			return nil, err
		}
		return mcpResult(raw)
	}
	req, err := http.NewRequestWithContext(ctx, "POST", m.url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("MCP-Protocol-Version", proto)
	if modern {
		for k, v := range modernHeaders(ctx, method, params) {
			req.Header.Set(k, v)
		}
	} else if sess != "" {
		req.Header.Set("Mcp-Session-Id", sess)
	}
	if m.headerName != "" && m.headerVal != "" {
		req.Header.Set(m.headerName, m.headerVal)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token) // after the static header: the sign-in wins over a saved Authorization
		m.mu.Lock()
		if !slices.Contains(m.tokens, token) {
			if m.tokens = append(m.tokens, token); len(m.tokens) > 4 {
				m.tokens = m.tokens[len(m.tokens)-4:]
			}
		}
		m.mu.Unlock()
	}
	resp, err := m.hc.Do(req)
	if err != nil {
		return nil, hideAddr(err) // Go's error names the whole address, and many hosted servers put a key in it
	}
	defer resp.Body.Close()
	if s := resp.Header.Get("Mcp-Session-Id"); s != "" && !modern {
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
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		if resp.StatusCode == 400 && sess != "" && !modern && mcpLostSession(b) {
			return nil, errMCPSessionGone // the protocol says 404, but servers built from the official library's example say 400
		}
		if e := readRPCFail(b); e != nil {
			return nil, e
		}
		return nil, &mcpStatus{resp.StatusCode}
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
			err = errMCPTooLarge
		} else if err != nil {
			err = mcpCutOff(err)
		}
	}
	if err != nil {
		return nil, err
	}
	return mcpResult(raw)
}

// mcpResult takes the result out of a reply.
func mcpResult(raw []byte) (json.RawMessage, error) {
	var rr struct {
		Result json.RawMessage `json:"result"`
	}
	if err := json.Unmarshal(raw, &rr); err != nil {
		return nil, errors.New("the server's reply is not MCP: check the address, which often ends in /mcp")
	}
	if e := readRPCFail(raw); e != nil {
		return nil, e
	}
	return rr.Result, needsInput(rr.Result)
}

// mcpStatus is an HTTP error with nothing of MCP in it.
type mcpStatus struct{ code int }

func (e *mcpStatus) Error() string { return "the server answered " + httpSays(e.code) }

// mcpNoSessionRe: "Bad Request: No valid session ID provided", "Invalid session", "Session not found or expired".
var mcpNoSessionRe = regexp.MustCompile(`(?i)\b(no valid|invalid|unknown|expired) (mcp[- ])?session|\bsession\b[^"]{0,60}\b(not found|expired|invalid|does not exist|not valid)`)

// mcpLostSession says whether a 400 is about the session that was sent. An answer to the request itself carries the request's
// id: "Checkout session 12 not found" is what a tool says, and that call must not be made a second time.
func mcpLostSession(body []byte) bool {
	var rr struct {
		ID any `json:"id"`
	}
	return (json.Unmarshal(body, &rr) != nil || rr.ID == nil) && mcpNoSessionRe.Match(body)
}

var errMCPSessionGone = errors.New("the server forgot the session: try again")

var errMCPTooLarge = errors.New("the server's reply is larger than 2 MB: ask for less at a time")

// mcpCutOff says why a reply that had begun did not come to its end.
func mcpCutOff(err error) error {
	var ne net.Error
	switch {
	case errors.Is(err, context.Canceled):
		return err
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &ne) && ne.Timeout():
		return errors.New("the server did not finish its reply in time")
	}
	return errors.New("the connection was cut before the server's reply was complete: try again")
}

// readSSEReply returns the data of the event that answers request id.
func readSSEReply(r io.Reader, id int) ([]byte, error) {
	lr := &io.LimitedReader{R: r, N: mcpClientMaxReply + 1}
	sc := bufio.NewScanner(lr)
	sc.Buffer(make([]byte, 64<<10), mcpClientMaxReply+1)
	var data []string
	flush := func() []byte {
		if len(data) == 0 {
			return nil
		}
		d := strings.Join(data, "\n")
		data = nil
		var probe struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		// A message with a method is a request of the server's own, such as a ping: it counts its ids by itself, from the
		// same small numbers.
		if json.Unmarshal([]byte(d), &probe) == nil && probe.Method == "" && string(probe.ID) == fmt.Sprint(id) {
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
	if lr.N <= 0 || errors.Is(sc.Err(), bufio.ErrTooLong) {
		return nil, errMCPTooLarge
	}
	if sc.Err() != nil {
		return nil, mcpCutOff(sc.Err())
	}
	return nil, errors.New("the server's event stream ended without an answer: try again")
}

func (m *mcpClient) initialize(ctx context.Context) error {
	m.mu.Lock()
	m.session, m.proto, m.modern, m.ready = "", "", false, false
	m.mu.Unlock()
	res, err := m.post(ctx, "initialize", map[string]any{"protocolVersion": mcpClientProto, "capabilities": map[string]any{},
		"clientInfo": map[string]any{"name": "outpost", "version": Version}}, true)
	if err != nil {
		return m.tryModern(ctx, err)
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

// begin initializes unless that was done already, or, with gone set, unless it was done again since then.
func (m *mcpClient) begin(ctx context.Context, gone int) (int, error) {
	m.initMu.Lock()
	defer m.initMu.Unlock()
	m.mu.Lock()
	ready, began := m.ready, m.began
	m.mu.Unlock()
	if ready && began != gone {
		return began, nil
	}
	if err := m.initialize(ctx); err != nil {
		if m.reset != nil {
			m.reset()
		}
		return 0, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.began++
	return m.began, nil
}

// call sends one request, initializing first and once more when the server forgot the session.
func (m *mcpClient) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	began, err := m.begin(ctx, 0)
	if err != nil {
		return nil, err
	}
	res, err := m.post(ctx, method, params, true)
	if errors.Is(err, errMCPSessionGone) {
		if _, err = m.begin(ctx, began); err != nil {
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
			if _, err := paramHeaders(t.InputSchema); err != nil && m.isModern() {
				continue // the protocol says to leave such a tool out
			}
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

// callTool runs a tool and returns its text, also that of a file in the answer; images and other content are dropped with
// a note.
func (m *mcpClient) callTool(ctx context.Context, t mcpToolInfo, args map[string]any) (string, bool, error) {
	if args == nil {
		args = map[string]any{}
	}
	res, err := m.call(withToolSchema(ctx, t.Schema), "tools/call", map[string]any{"name": t.Name, "arguments": args})
	if err != nil {
		return "", false, err
	}
	var cr struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
			// resource (GitHub's server hands over the text of a file this way) and resource_link
			Resource struct {
				URI  string  `json:"uri"`
				Text *string `json:"text"`
			} `json:"resource"`
			URI  string `json:"uri"`
			Name string `json:"name"`
		} `json:"content"`
		Structured json.RawMessage `json:"structuredContent"`
		IsError    bool            `json:"isError"`
	}
	if err := json.Unmarshal(res, &cr); err != nil {
		return "", false, errors.New("the tool's result could not be read: try again, and tell whoever runs the server if it repeats")
	}
	var sb strings.Builder
	dropped := 0
	add := func(s string) {
		if sb.Len() > 0 {
			sb.WriteString("\n")
		}
		sb.WriteString(s)
	}
	for _, c := range cr.Content {
		switch {
		case c.Type == "text":
			add(c.Text)
		case c.Type == "resource" && c.Resource.Text != nil:
			add("[" + c.Resource.URI + "]\n" + *c.Resource.Text)
		case c.Type == "resource_link":
			add(strings.TrimSpace("[link] " + c.Name + " " + c.URI))
		default:
			dropped++
		}
	}
	if sb.Len() == 0 && len(cr.Structured) > 0 && string(cr.Structured) != "null" { // it should be in the text too, but not every server does that
		add(string(cr.Structured))
	}
	if dropped > 0 {
		fmt.Fprintf(&sb, "\n[%d non-text part(s) of the result were left out]", dropped)
	}
	return sb.String(), cr.IsError, nil
}
