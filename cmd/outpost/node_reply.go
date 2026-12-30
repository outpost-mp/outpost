package main

// What a model server sends, made safe to use. llama-server, vLLM and whatever a node's owner attaches all speak the
// same API, but broken builds, broken models and half-compatible servers differ in the details: no space after "data:",
// the whole answer in one piece, tool arguments as an object, thinking written into the answer, numbers that cannot be.
// readChatStream (node_llama.go) reads the answer with the help of these.

import (
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"time"
)

const (
	// maxAnswerBytes bounds one answer (thinking, text and tool calls together) whatever its length limit says.
	maxAnswerBytes = 8 << 20
	// answerSlack is how many pieces more than the length limit a server may send before it is taken to ignore the limit.
	answerSlack = 64
	// maxTokenCount is more than any call can use: a count beyond it is a mistake of the server's.
	maxTokenCount = 100 << 20
	// maxTokenSpeed is more tokens a second than any machine writes or reads.
	maxTokenSpeed = 1e6
)

// answerBytes is how much text an answer limited to maxTokens may be. Tokens are about 4 characters; 32 leaves room for
// long runs of spaces, which are one token.
func answerBytes(maxTokens int) int {
	if maxTokens <= 0 || maxTokens > maxAnswerBytes/32 {
		return maxAnswerBytes
	}
	return min(maxTokens*32+64<<10, maxAnswerBytes)
}

// sseData is the data of one line of a server-sent event stream; the space after the colon is optional.
func sseData(line string) (string, bool) {
	data, ok := strings.CutPrefix(line, "data:")
	return strings.TrimSpace(data), ok
}

// thinkSplitter takes thinking a server left inside the answer ("<think>…</think>" at its very start) out of it, piece by
// piece as it streams. llama-server does this itself for the templates it knows; vLLM without a reasoning parser and
// models with a home-made template do not, and the person then saw the thinking as the answer.
type thinkSplitter struct {
	state int    // 0: nothing but blanks so far, 1: inside, 2: past it, or there was none
	held  string // the end of what came, while it may be the start of a tag
}

const thinkOpenTag, thinkCloseTag = "<think>", "</think>"

func (t *thinkSplitter) feed(s string) (think, text string) {
	if t.state == 2 {
		return "", s
	}
	s, t.held = t.held+s, ""
	if t.state == 0 {
		lead := strings.TrimLeft(s, " \t\r\n")
		if len(lead) < len(thinkOpenTag) && strings.HasPrefix(thinkOpenTag, lead) {
			t.held = s
			return "", ""
		}
		rest, ok := strings.CutPrefix(lead, thinkOpenTag)
		if !ok {
			t.state = 2
			return "", s
		}
		t.state, s = 1, strings.TrimLeft(rest, "\r\n")
	}
	if think, text, ok := strings.Cut(s, thinkCloseTag); ok {
		t.state = 2
		return think, strings.TrimLeft(text, " \t\r\n")
	}
	keep := 0
	for n := min(len(thinkCloseTag)-1, len(s)); n > 0; n-- {
		if strings.HasSuffix(s, thinkCloseTag[:n]) {
			keep = n
			break
		}
	}
	t.held = s[len(s)-keep:]
	return s[:len(s)-keep], ""
}

// end gives back what was held when the answer is over.
func (t *thinkSplitter) end() (think, text string) {
	held := t.held
	t.held = ""
	if t.state == 1 {
		return held, ""
	}
	return "", held
}

// splitClosedThink takes thinking off an answer that has only the closing tag, on a line of its own: templates that
// open the thinking for the model leave it like that. Not inside a code block or after a task's file: there it is content.
func splitClosedThink(text string) (think, rest string) {
	i := strings.Index(text, thinkCloseTag)
	if i < 0 || strings.Contains(text[:i], thinkOpenTag) || strings.Count(text[:i], "```")%2 != 0 || strings.Contains(text[:i], "<<<FILE ") {
		return "", text
	}
	if before := strings.TrimRight(text[:i], " \t"); before != "" && !strings.HasSuffix(before, "\n") {
		return "", text
	}
	after := strings.TrimLeft(text[i+len(thinkCloseTag):], " \t\r")
	if after != "" && !strings.HasPrefix(after, "\n") {
		return "", text
	}
	return strings.TrimSpace(text[:i]), strings.TrimLeft(after, "\r\n")
}

// argPiece is a piece of a tool call's arguments: text, as the API has it, or the object itself, as some servers send it.
func argPiece(raw json.RawMessage) string {
	var s string
	if len(raw) == 0 || string(raw) == "null" || json.Unmarshal(raw, &s) == nil {
		return s
	}
	return string(raw)
}

// llama-server's words when it has streamed the start of a tool call and then no longer reads one in what the model wrote
// (llama.cpp issue 36078). The controller knows them too (droppedToolCall).
const (
	invalidDiff = "Invalid diff"
	lessCalls   = invalidDiff + ": now finding less tool calls!"
)

// streamError is the text of an "error" field: an object with a message, or the message alone.
func streamError(raw json.RawMessage) string {
	var o struct {
		Message string `json:"message"`
		Type    string `json:"type"`
	}
	var s string
	switch {
	case json.Unmarshal(raw, &s) == nil:
	case json.Unmarshal(raw, &o) == nil && o.Message != "":
		if s = o.Message; strings.Contains(o.Type, "parse_error") && !strings.Contains(s, "parse_error") {
			s += " (" + o.Type + ")" // toolCallParseError looks for it
		}
	default:
		s = string(raw)
	}
	// "Invalid diff: ..." goes on with the tool call and the text that the model wrote: not for logs or a person's eyes.
	if i := strings.Index(s, invalidDiff); i >= 0 {
		s = strings.TrimSpace(s[:i]) + " " + invalidDiff + ": what the model wrote changed while the server read it"
		if strings.Contains(o.Message, "less tool calls") || strings.Contains(o.Message, "tool call mismatch") {
			s = lessCalls
		}
	}
	return clipText(strings.TrimSpace(strings.ToValidUTF8(s, "")), 600)
}

// streamFault says whether an "error" field is a 500 and not a refusal of the request.
func streamFault(raw json.RawMessage) bool {
	var o struct {
		Code json.Number `json:"code"`
		Type string      `json:"type"`
	}
	_ = json.Unmarshal(raw, &o)
	return o.Code == "500" || o.Type == "server_error"
}

// serverRefusal is what a model server's error reply says, for a person: its message without the JSON around it, and
// not the source of an HTML page (a proxy's, or some other program on that port).
func serverRefusal(who, status string, body []byte) string {
	text := strings.TrimSpace(strings.ToValidUTF8(string(body), ""))
	var o struct {
		Error   json.RawMessage `json:"error"`
		Message string          `json:"message"`
		Detail  json.RawMessage `json:"detail"`
	}
	low := strings.ToLower(text)
	switch {
	case json.Unmarshal([]byte(text), &o) == nil && (len(o.Error) > 0 || o.Message != "" || len(o.Detail) > 0):
		switch {
		case len(o.Error) > 0:
			text = streamError(o.Error)
		case o.Message != "":
			text = o.Message
		default:
			text = streamError(o.Detail)
		}
	case strings.HasPrefix(low, "<!doctype") || strings.HasPrefix(low, "<html"):
		text = "it sent a web page, not an answer"
	}
	if text == "" {
		return who + " " + status
	}
	return fmt.Sprintf("%s %s: %s", who, status, clipText(text, 600))
}

// refusedErr is the error for an HTTP error reply. A gateway error or "loading" means the server is not there right now,
// so another node may answer; any other refusal is about this request.
func refusedErr(who, status string, code int, body []byte) *ErrInfo {
	if code == 502 || code == 503 || code == 504 {
		return errf("inference_unavailable", true, "%s", serverRefusal(who, status, body))
	}
	e := errf("inference_failed", code >= 500, "%s", serverRefusal(who, status, body))
	if code == 500 { // not 501: what this model cannot do, it cannot do after a restart either
		var o struct {
			Error json.RawMessage `json:"error"`
		}
		_ = json.Unmarshal(body, &o)
		e.fault = "error 500"
		if len(o.Error) > 0 {
			e.fault = firstNonEmpty(streamError(o.Error), e.fault)
		}
	}
	return e
}

// tidyOutput corrects what a server cannot have meant: counts below zero or beyond any context, impossible speeds, tool
// calls without a name or an id. It runs on the node and again on the controller, whose nodes may be older.
func tidyOutput(out *InferenceOutput) {
	for _, n := range []*int{&out.PromptTokens, &out.CachedTokens, &out.OutputTokens, &out.ThinkSecs, &out.FirstTokenMS} {
		if *n < 0 || *n > maxTokenCount {
			*n = 0
		}
	}
	for _, v := range []*float64{&out.TokensPerSec, &out.PromptTPS} {
		if !(*v >= 0 && *v <= maxTokenSpeed) { // written so that NaN fails too
			*v = 0
		}
	}
	calls := out.ToolCalls[:0:0]
	for _, w := range out.ToolCalls {
		if strings.TrimSpace(w.Function.Name) == "" {
			continue
		}
		if w.ID == "" {
			w.ID = "call_" + randHex(12) // the result is matched to the call by it
		}
		calls = append(calls, w)
	}
	out.ToolCalls = calls
	if len(calls) == 0 && out.FinishReason == "tool_calls" {
		out.FinishReason = "stop"
	}
}

// sendableCalls is an assistant turn's tool calls as they go back to a model server. llama-server refuses the whole
// conversation when the arguments of any earlier call are not a JSON object (a call cut off at the length limit), so every try
// after a broken call failed too. The result that follows the call says what was wrong with it.
func sendableCalls(calls []WireToolCall) []WireToolCall {
	var out []WireToolCall
	for i, w := range calls {
		if a := strings.TrimSpace(w.Function.Arguments); strings.HasPrefix(a, "{") && json.Valid([]byte(a)) {
			continue
		}
		if out == nil {
			out = append([]WireToolCall(nil), calls...)
		}
		out[i].Function.Arguments = "{}"
	}
	if out == nil {
		return calls
	}
	return out
}

// notAnAnswer is the error for a reply that held nothing readable.
func notAnAnswer(model string, size int) *ErrInfo {
	log.Printf("the model server's reply for %s could not be read (%d characters)", model, size) // not its text: this log stays on the node
	return errf("inference_unavailable", true, "the model server sent something that is not an answer: check that the address is a model server's, or load the model again")
}

// minGenSecs is the shortest time a writing speed is measured over: an answer that arrives in one piece has none.
const minGenSecs = 50 * time.Millisecond
