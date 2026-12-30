package llm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

type Request struct {
	System      string
	User        string
	CacheAt     []int // places in User up to which it is sent again in a later call: a Claude model keeps it in its cache until there
	MaxTokens   int
	MinTokens   int     // cloud task calls: below this much room under a spending cap the task pauses instead (0 = a default)
	Temperature float64 // not sent to Claude (claude.go)
	Label       string
	WebSearch   bool    // Claude only: allow the web search tool (priced per search)
	Sub         string  // subtask id, for the live view
	Live        Sink    // streamed text goes here (cloud planners)
	Images      []Image // attached to the user turn (planner only)
	Msgs        []Msg   // agent mode: the conversation so far; replaces User
	Tools       []Tool
	JSONSchema  json.RawMessage // local planners only: constrain the answer (see InferenceParams)
}

type Response struct {
	Text          string
	Cut           bool   // the answer stopped at the length limit, so its end is missing
	StopReason    string // why the provider says the answer ended ("end_turn", "refusal", "content_filter" ...)
	Limit         int    // the max_tokens a task's cloud call was sent with
	ModelMax      int    // the model's own output limit, when it was below what was asked for and the call was cut to it
	Afford        int    // OpenRouter: the output the account's credit paid for, when the call was cut to that
	Looped        bool   // it was stopped because it only repeated itself; Cut is set too
	InTokens      int
	OutTokens     int
	CacheRead     int
	CacheWrite    int
	CostUSD       float64
	WebSearches   int
	Calls         []ToolCall // agent mode: tools the model asked for
	Model         string
	TokensPerSec  float64
	ElapsedSecond float64
}

// UsageCost prices one Claude response.
func UsageCost(model string, in, out, cacheW, cacheR int) float64 {
	p := PriceOf(model)
	inP, outP, writeP, readP := p.In, p.Out, p.CacheWrite, p.CacheR
	if p.LongIn > 0 && in+cacheW+cacheR > 100000 {
		inP, outP = p.LongIn, p.LongOut
		writeP, readP = writeP*p.LongIn/p.In, readP*p.LongIn/p.In // the cache prices follow the input price
	}
	return (float64(in)*inP + float64(out)*outP + float64(cacheW)*writeP + float64(cacheR)*readP) / 1e6
}

// EstimateCost gives an upper-bound guess for a call that may write up to maxOut tokens: every one of them (a model's
// thinking counts among them), and the input at the price of writing it to the cache, which is the highest.
func EstimateCost(model string, inputChars, maxOut int) float64 {
	in := inputChars / CharsPerToken
	return UsageCost(model, 0, maxOut, in, 0)
}

type claudeError struct {
	Status  int
	Message string
	Type    string // error.type, such as "billing_error"
	Code    string // error.details.error_code, such as "enforced_spend_limit_reached"
}

func (e *claudeError) Error() string { return fmt.Sprintf("Claude API %d: %s", e.Status, e.Message) }

func claudeErrorOf(status int, raw []byte) *claudeError {
	var e struct {
		Error struct {
			Message string `json:"message"`
			Type    string `json:"type"`
			Details struct {
				Code string `json:"error_code"`
			} `json:"details"`
		} `json:"error"`
	}
	_ = json.Unmarshal(raw, &e)
	if e.Error.Message == "" {
		e.Error.Message = strings.TrimSpace(string(raw))
	}
	return &claudeError{Status: status, Message: shortMsg(e.Error.Message), Type: e.Error.Type, Code: e.Error.Details.Code}
}

func anthropicBaseURL() string {
	if u := os.Getenv("OUTPOST_ANTHROPIC_URL"); u != "" { // for testing against a stub
		return strings.TrimRight(u, "/")
	}
	return "https://api.anthropic.com"
}

// CallClaude sends one Messages API request (non-streaming) with the system
// prompt cached, retrying overload and rate-limit errors.
func CallClaude(ctx context.Context, key, model string, req Request) (*Response, error) {
	r, err := callClaude(ctx, key, model, req)
	return r, keyHidden(err, key)
}

func callClaude(ctx context.Context, key, model string, req Request) (*Response, error) {
	if key == "" {
		return nil, errors.New("no Claude API key: add one in Settings, or pick a planner on your nodes")
	}
	body := map[string]any{
		"model":      model,
		"max_tokens": req.MaxTokens,
		"system":     []map[string]any{{"type": "text", "text": req.System, "cache_control": map[string]string{"type": "ephemeral"}}},
		"messages":   []map[string]any{{"role": "user", "content": claudeUser(req)}},
	}
	if len(req.Msgs) > 0 {
		body["messages"] = claudeMessages(req.Msgs)
	}
	if req.WebSearch {
		body["tools"] = []map[string]any{{"type": "web_search_20250305", "name": "web_search", "max_uses": WebSearchUses}}
	}
	if len(req.Tools) > 0 {
		body["tools"] = claudeTools(req.Tools)
	}
	// No temperature: Claude models from Opus 4.7 and Sonnet 5 on answer 400 to any value but the default.
	// Always streamed, also with nobody watching: a long answer that is waited for in one piece can lose its
	// connection, and is then sent, and paid for, again.
	body["stream"] = true
	b, _ := json.Marshal(body)
	client := &http.Client{Timeout: longAnswerTimeout(req.MaxTokens)}
	start := time.Now()
	var lastErr error
	// lost is what the tries that broke off had used by then. Anthropic may bill it, so it is counted: added to the
	// answer of a later try, or returned beside the error.
	var lost Response
	spent := func(err error) (*Response, error) {
		if lost.InTokens+lost.OutTokens+lost.CacheRead+lost.CacheWrite+lost.WebSearches == 0 {
			return nil, err
		}
		u := lost
		u.Model = model
		return &u, err
	}
	// Each try is priced by itself: a prompt's length decides its price, and two short ones are not a long one.
	cost := func(r *Response) float64 {
		return UsageCost(model, r.InTokens, r.OutTokens, r.CacheWrite, r.CacheRead) + float64(r.WebSearches)*WebSearchUSD
	}
	addLost := func(to *Response) {
		to.CostUSD = cost(to) + lost.CostUSD
		to.InTokens += lost.InTokens
		to.OutTokens += lost.OutTokens
		to.CacheRead += lost.CacheRead
		to.CacheWrite += lost.CacheWrite
		to.WebSearches += lost.WebSearches
	}
	modelMax, broke := 0, 0
	for attempt := 0; attempt < maxTries; attempt++ {
		orDiscard(req.Live).Reset()
		hr, _ := http.NewRequestWithContext(ctx, "POST", anthropicBaseURL()+"/v1/messages", bytes.NewReader(b))
		hr.Header.Set("x-api-key", key)
		hr.Header.Set("anthropic-version", "2023-06-01")
		hr.Header.Set("content-type", "application/json")
		tried := time.Now()
		resp, err := client.Do(hr)
		if err != nil {
			if ctx.Err() != nil {
				return spent(ctx.Err())
			}
			if time.Since(tried) >= client.Timeout {
				return spent(errTooLong(client.Timeout))
			}
			lastErr = &downError{err}
		} else {
			if resp.StatusCode == 200 && strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
				r, serr := readClaudeStream(resp.Body, req.Live)
				resp.Body.Close()
				if serr == nil {
					addLost(r)
					r.ModelMax = modelMax
					r.Model, r.ElapsedSecond = model, time.Since(start).Seconds()
					return r, nil
				}
				if r != nil {
					addLost(r)
					lost = Response{InTokens: r.InTokens, OutTokens: r.OutTokens, CacheRead: r.CacheRead, CacheWrite: r.CacheWrite, WebSearches: r.WebSearches, CostUSD: r.CostUSD}
				}
				if ctx.Err() != nil {
					return spent(ctx.Err())
				}
				if time.Since(tried) >= client.Timeout {
					return spent(errTooLong(client.Timeout)) // it would take as long again, and be paid for again
				}
				var refused *streamError
				if !errors.As(serr, &refused) || refused.passes() {
					serr = &downError{serr}
				}
				lastErr = serr
				// What a broken answer had thought is not reported, and may be billed: it is not asked for over and over.
				if broke++; broke >= maxBrokenTries {
					return spent(serr)
				}
				if err := waitRetry(ctx, attempt); err != nil {
					return spent(err)
				}
				continue
			}
			raw, _ := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
			resp.Body.Close()
			if resp.StatusCode == 200 {
				var out struct {
					Content []struct {
						Type  string          `json:"type"`
						Text  string          `json:"text"`
						ID    string          `json:"id"`
						Name  string          `json:"name"`
						Input json.RawMessage `json:"input"`
					} `json:"content"`
					StopReason string `json:"stop_reason"`
					Usage      struct {
						In     int `json:"input_tokens"`
						Out    int `json:"output_tokens"`
						CacheW int `json:"cache_creation_input_tokens"`
						CacheR int `json:"cache_read_input_tokens"`
						Server struct {
							Searches int `json:"web_search_requests"`
						} `json:"server_tool_use"`
					} `json:"usage"`
				}
				if err := json.Unmarshal(raw, &out); err != nil {
					return spent(fmt.Errorf("the Claude API sent an answer that cannot be read (%v): try again", err))
				}
				var text strings.Builder
				var calls []ToolCall
				for _, c := range out.Content {
					if c.Type == "text" {
						text.WriteString(c.Text)
					}
					if c.Type == "tool_use" {
						args := string(c.Input)
						if strings.TrimSpace(args) == "" {
							args = "{}"
						}
						calls = append(calls, ToolCall{ID: c.ID, Name: c.Name, Args: args})
					}
				}
				r := &Response{Text: text.String(), Cut: cutStop(out.StopReason), StopReason: out.StopReason, Calls: calls, InTokens: out.Usage.In, OutTokens: out.Usage.Out,
					CacheRead: out.Usage.CacheR, CacheWrite: out.Usage.CacheW, Model: model,
					ModelMax: modelMax, WebSearches: out.Usage.Server.Searches, ElapsedSecond: time.Since(start).Seconds()}
				addLost(r) // what broken tries before this one had used
				return r, nil
			}
			ce := claudeErrorOf(resp.StatusCode, raw)
			// An older model may write less than was asked for. The refusal names its limit: ask again for that.
			if m := tooManyTokens.FindStringSubmatch(ce.Message); resp.StatusCode == 400 && m != nil && modelMax == 0 {
				if n, err := strconv.Atoi(m[1]); err == nil && n > 0 && n < req.MaxTokens {
					modelMax = n
					body["max_tokens"] = n
					b, _ = json.Marshal(body)
					continue
				}
			}
			if Away(ce) == AwayCredit || resp.StatusCode != 429 && resp.StatusCode != 529 && resp.StatusCode < 500 {
				return spent(ce) // 400/401/403/404 and a used-up account: retrying will not help
			}
			lastErr = ce
		}
		if err := waitRetry(ctx, attempt); err != nil {
			return spent(err)
		}
	}
	return spent(lastErr)
}

// tooManyTokens is the API's refusal of a max_tokens above the model's own limit.
var tooManyTokens = regexp.MustCompile(`max_tokens: \d+ > (\d+), which is the maximum`)

// longAnswerTimeout is how long one try may take: a long answer is still arriving after ten minutes, and cutting it off
// would send it, and pay for it, again.
func longAnswerTimeout(maxTokens int) time.Duration {
	if maxTokens > 64000 {
		return 90 * time.Minute
	}
	if maxTokens > 16000 {
		return 30 * time.Minute
	}
	return 10 * time.Minute
}

// cutStop: the answer stopped because there was no more room for it.
func cutStop(reason string) bool {
	return reason == "max_tokens" || reason == "model_context_window_exceeded"
}

func errTooLong(d time.Duration) error {
	return fmt.Errorf("the answer was still not complete after %d minutes, so the call was stopped; ask for less at a time", int(d.Minutes()))
}

// maxTries is how often a call that may work later (a busy or failing service) is sent.
const maxTries = 6

// maxBrokenTries is how often a Claude answer may break off part way before the call is given up.
const maxBrokenTries = 3

// RetryStep is the unit of the wait between tries. A variable, so that tests need not wait.
var RetryStep = time.Second

// waitRetry waits before the next try, longer each time, and not at all after the last one.
func waitRetry(ctx context.Context, attempt int) error {
	if attempt+1 >= maxTries {
		return ctx.Err()
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(time.Duration(2<<attempt) * RetryStep):
		return nil
	}
}

// ---------- file blocks exchanged with models ----------

// Models return files as:
//
//	<<<FILE path/to/file>>>
//	...content...
//	<<<END>>>
const FileFormatHelp = "Write each file in exactly this format, with nothing else between files:\n<<<FILE path/relative/to/project>>>\n(complete file content)\n<<<END>>>\nDo not wrap files in markdown code fences. Always output complete files, never diffs or placeholders like \"rest unchanged\"."

// Changes in a file that is too long to write out again are returned as:
//
//	<<<EDIT path/to/file>>>
//	<<<OLD>>>
//	...lines that are in the file now...
//	<<<NEW>>>
//	...what takes their place...
//	<<<END>>>
const EditFormatHelp = "To change part of a file and keep the rest as it is, write an edit block:\n<<<EDIT path/relative/to/project>>>\n<<<OLD>>>\n(the lines to replace, copied exactly from the file)\n<<<NEW>>>\n(the lines that take their place)\n<<<END>>>\nThe text under <<<OLD>>> must be in the file exactly once: add a line before or after it if it is not. Keep it short, and use one block for each place you change. To add lines, repeat the line they go after in both parts."

// EditBlock is one replacement in a file.
type EditBlock struct {
	Path     string
	Old, New string
}

// blockStart is where the next block of an answer begins.
var blockStart = regexp.MustCompile(`(?m)^<<<(EDIT|FILE) `)

// EditBlocks are the complete edits in the answer.
func (r *Response) EditBlocks() []EditBlock {
	out, _ := r.edits()
	return out
}

// BrokenEdits are the files whose edits are not all there: a block has no end or no new text, or the answer broke off in
// its edits, so that more may have been to come.
func (r *Response) BrokenEdits() map[string]bool {
	_, broken := r.edits()
	return broken
}

func (r *Response) edits() (out []EditBlock, broken map[string]bool) {
	broken = map[string]bool{}
	rest := r.Text
	for {
		_, after, ok := strings.Cut(rest, "<<<EDIT ")
		if !ok {
			return out, broken
		}
		block, last := after, true
		if at := blockStart.FindStringIndex(after); at != nil {
			block, rest, last = after[:at[0]], after[at[0]:], false
		} else {
			rest = ""
		}
		path, body, _ := strings.Cut(block, ">>>")
		path = strings.TrimPrefix(strings.TrimSpace(path), "./")
		if path == "" {
			continue
		}
		end := strings.LastIndex(body, "<<<END>>>") // the last one: the text itself may have the marker in it
		if end < 0 || strings.Contains(body[end:], "<<<OLD>>>") || last && r.Cut {
			broken[path] = true
		}
		if end < 0 {
			continue
		}
		parts := strings.Split(body[:end], "<<<OLD>>>")[1:]
		for i, part := range parts { // a model may put several changes of a file in one block
			from, to, ok := strings.Cut(part, "<<<NEW>>>")
			if !ok {
				broken[path] = true
				continue
			}
			if i < len(parts)-1 { // each change with an end marker of its own
				to = strings.TrimSuffix(strings.TrimRight(to, "\r\n"), "<<<END>>>")
			}
			out = append(out, EditBlock{Path: path, Old: blockLines(from), New: blockLines(to)})
		}
	}
}

// blockLines is the text between two marker lines, without the line ends that belong to the markers.
func blockLines(s string) string {
	s = strings.TrimPrefix(strings.TrimPrefix(s, "\r"), "\n")
	return strings.TrimSuffix(strings.TrimSuffix(s, "\n"), "\r")
}

type FileBlock struct {
	Path    string
	Content string
}

// brokenEnd is an end marker a small model got slightly wrong, on a last line of its own.
var brokenEnd = regexp.MustCompile(`(?m)^[<>]{2,3}END>{2,4}\s*\z`)

func ParseFileBlocks(text string) []FileBlock {
	var out []FileBlock
	rest := text
	for {
		i := strings.Index(rest, "<<<FILE ")
		if i < 0 {
			return out
		}
		rest = rest[i+len("<<<FILE "):]
		j := strings.Index(rest, ">>>")
		if j < 0 {
			return out
		}
		p := strings.TrimSpace(rest[:j])
		rest = rest[j+3:]
		rest = strings.TrimPrefix(strings.TrimPrefix(rest, "\r"), "\n")
		k := strings.Index(rest, "<<<END>>>")
		var content string
		if k < 0 { // truncated output: keep what is there only if it is the last block
			content, rest = rest, ""
		} else {
			content, rest = rest[:k], rest[k+len("<<<END>>>"):]
		}
		content = brokenEnd.ReplaceAllString(content, "")
		content = StripFence(content)
		if p != "" {
			out = append(out, FileBlock{Path: p, Content: content})
		}
		if k < 0 {
			return out
		}
	}
}

// FileBlocks are the files in the answer. In an answer that stopped at the length limit the file it was writing is
// left out: half a file is worse than none, because nothing after it would notice.
func (r *Response) FileBlocks() []FileBlock {
	blocks := ParseFileBlocks(r.Text)
	if r.Cut && len(blocks) > 0 && strings.LastIndex(r.Text, "<<<FILE ") > strings.LastIndex(r.Text, "<<<END>>>") {
		blocks = blocks[:len(blocks)-1]
	}
	return blocks
}

// StripFence removes a markdown fence that small models sometimes add anyway.
func StripFence(s string) string {
	t := strings.TrimSpace(s)
	if strings.HasPrefix(t, "```") && strings.HasSuffix(t, "```") && len(t) > 6 {
		if nl := strings.Index(t, "\n"); nl > 0 {
			t = strings.TrimSuffix(t[nl+1:], "```")
			return strings.TrimRight(t, " \t\r\n") + "\n"
		}
	}
	if !strings.HasSuffix(s, "\n") && s != "" {
		return s + "\n"
	}
	return s
}

// ExtractJSON returns the outermost JSON object in a model's answer.
func ExtractJSON(text string) string {
	i := strings.Index(text, "{")
	j := strings.LastIndex(text, "}")
	if i < 0 || j <= i {
		return ""
	}
	return text[i : j+1]
}

// sseData calls fn with the data payload of each server-sent event in r.
func sseData(r io.Reader, fn func(data string) bool) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	for sc.Scan() {
		if line := sc.Text(); strings.HasPrefix(line, "data:") {
			if !fn(strings.TrimSpace(strings.TrimPrefix(line, "data:"))) {
				return nil
			}
		}
	}
	return sc.Err()
}

// readClaudeStream reads a streamed Messages response, sending text to live as it arrives.
func readClaudeStream(body io.Reader, live Sink) (*Response, error) {
	live = orDiscard(live)
	r := &Response{}
	var text strings.Builder
	type pendingCall struct {
		ToolCall
		args strings.Builder
	}
	tools := map[int]*pendingCall{} // tool_use blocks by content index; arguments arrive as JSON pieces
	var order []int
	var streamErr error
	done := false
	err := sseData(body, func(data string) bool {
		var ev struct {
			Type         string `json:"type"`
			Index        int    `json:"index"`
			ContentBlock struct {
				Type string `json:"type"`
				ID   string `json:"id"`
				Name string `json:"name"`
			} `json:"content_block"`
			Delta struct {
				Type        string `json:"type"`
				Text        string `json:"text"`
				PartialJSON string `json:"partial_json"`
				StopReason  string `json:"stop_reason"`
			} `json:"delta"`
			Message struct {
				Usage struct {
					In     int `json:"input_tokens"`
					CacheW int `json:"cache_creation_input_tokens"`
					CacheR int `json:"cache_read_input_tokens"`
				} `json:"usage"`
			} `json:"message"`
			Usage struct {
				In     int `json:"input_tokens"`
				CacheW int `json:"cache_creation_input_tokens"`
				CacheR int `json:"cache_read_input_tokens"`
				Out    int `json:"output_tokens"`
				Server struct {
					Searches int `json:"web_search_requests"`
				} `json:"server_tool_use"`
			} `json:"usage"`
			Error struct {
				Message string `json:"message"`
				Type    string `json:"type"`
			} `json:"error"`
		}
		if json.Unmarshal([]byte(data), &ev) != nil {
			return true
		}
		switch ev.Type {
		case "message_start":
			r.InTokens, r.CacheWrite, r.CacheRead = ev.Message.Usage.In, ev.Message.Usage.CacheW, ev.Message.Usage.CacheR
		case "content_block_start":
			if ev.ContentBlock.Type == "tool_use" {
				tools[ev.Index] = &pendingCall{ToolCall: ToolCall{ID: ev.ContentBlock.ID, Name: ev.ContentBlock.Name}}
				order = append(order, ev.Index)
			}
		case "content_block_delta":
			if ev.Delta.Type == "text_delta" && ev.Delta.Text != "" {
				text.WriteString(ev.Delta.Text)
				live.Write(ev.Delta.Text)
			}
			if ev.Delta.Type == "input_json_delta" && tools[ev.Index] != nil {
				tools[ev.Index].args.WriteString(ev.Delta.PartialJSON)
			}
		case "message_delta":
			r.OutTokens = ev.Usage.Out
			if u := ev.Usage; u.In+u.CacheW+u.CacheR > r.InTokens+r.CacheWrite+r.CacheRead {
				r.InTokens, r.CacheWrite, r.CacheRead = u.In, u.CacheW, u.CacheR // what web searches brought in was read too
			}
			r.Cut, r.StopReason = cutStop(ev.Delta.StopReason), ev.Delta.StopReason
			if n := ev.Usage.Server.Searches; n > r.WebSearches {
				r.WebSearches = n // web searches cost money too; the count arrives with the final usage
			}
		case "message_stop":
			done = true
			return false
		case "error":
			streamErr = &streamError{kind: ev.Error.Type, message: ev.Error.Message}
			return false
		}
		return true
	})
	if streamErr == nil {
		streamErr = err
	}
	if streamErr == nil && !done {
		streamErr = errors.New("the Claude API stopped before the answer was complete: try again")
	}
	if streamErr != nil {
		// What the try had used: the input as the API reported it, and a low guess for the output (the final count
		// never came, and thinking is not streamed as text).
		if r.OutTokens == 0 {
			n := text.Len()
			for _, c := range tools {
				n += c.args.Len() // an agent's step is mostly tool calls
			}
			r.OutTokens = n / 4
		}
		return r, streamErr
	}
	r.Text = text.String()
	for _, i := range order {
		c := tools[i]
		c.Args = strings.TrimSpace(c.args.String())
		if c.Args == "" {
			c.Args = "{}"
		}
		r.Calls = append(r.Calls, c.ToolCall)
	}
	return r, nil
}

func claudeImage(img Image) map[string]any {
	return map[string]any{"type": "image", "source": map[string]string{"type": "base64", "media_type": img.Media, "data": img.B64}}
}

// claudeUser is the user turn: plain text, or image blocks followed by the text, cut where the cache is to reach to.
func claudeUser(req Request) any {
	if len(req.Images) == 0 && len(req.CacheAt) == 0 {
		return req.User
	}
	blocks := make([]map[string]any, 0, len(req.Images)+1)
	for _, img := range req.Images {
		blocks = append(blocks, claudeImage(img))
	}
	return append(blocks, cachedText(req)...)
}

// maxUserCacheMarks is how many places of the user turn can be marked: a request has four at most, and the
// instructions take one.
const maxUserCacheMarks = 3

// cachedText is the user's text as blocks, those that end at CacheAt marked for the cache. The next call finds the
// entry only when it cuts its text at the same places, so callers keep them and only add to the end.
func cachedText(req Request) []map[string]any {
	var out []map[string]any
	from, marks := 0, len(req.CacheAt)
	for i, at := range append(slices.Clone(req.CacheAt), len(req.User)) {
		if at > len(req.User) || at < from || strings.TrimSpace(req.User[from:at]) == "" { // a blank block is refused
			continue
		}
		b := map[string]any{"type": "text", "text": req.User[from:at]}
		if i < marks && i >= marks-maxUserCacheMarks {
			b["cache_control"] = map[string]string{"type": "ephemeral"}
		}
		out = append(out, b)
		from = at
	}
	if len(out) == 0 {
		return []map[string]any{{"type": "text", "text": req.User}}
	}
	return out
}
