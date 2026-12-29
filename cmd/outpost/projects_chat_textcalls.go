package main

// Some local models (Qwen coder builds in particular) write a tool call as
// plain text instead of using the server's tool-call field, for example
// "[read_file] [path:README.md] [/read_file]". Without this the raw syntax
// became the answer. textToolCalls reads the common variants so the call runs.

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

var (
	// [read_file] [path:README.md] [start_line:1] [/read_file]
	bracketCallRe = regexp.MustCompile(`(?s)\[(\w+)\]((?:\s*\[\w+\s*[:=][^\]]*\])*)\s*(?:\[/\w+\])?`)
	bracketArgRe  = regexp.MustCompile(`\[(\w+)\s*[:=]\s*([^\]]*)\]`)
	// [read_thread] Thread: Review the README (chat_ab12) [/read_thread]: the only argument as plain text between the tags
	plainCallRe = regexp.MustCompile(`(?s)\[(\w+)\]\s*(?:(\w+)\s*[:=]\s*)?([^\[\]]*?)\s*\[/(\w+)\]`)
	// <tool_call>{"name":"read_file","arguments":{...}}</tool_call>
	tagCallRe = regexp.MustCompile(`(?s)<tool_call>\s*(.*?)\s*(?:</tool_call>|$)`)
	// <function=read_file><parameter=path>README.md</parameter></function> (Qwen3-coder's own format),
	// with or without a <tool_call> wrapper around it
	xmlFuncRe      = regexp.MustCompile(`(?s)<function=(\w+)>(.*?)</function>`)
	xmlParamRe     = regexp.MustCompile(`(?s)<parameter=(\w+)>\s*(.*?)\s*</parameter>`)
	emptyWrapperRe = regexp.MustCompile(`<tool_call>\s*</tool_call>`)
	// read_file(path="README.md", start_line=1) alone on its line, optionally in [ ]
	pyCallRe = regexp.MustCompile(`(?m)^[ \t]*\[?(\w+)\(([^()\n]*)\)\]?[ \t]*$`)
	pyArgRe  = regexp.MustCompile(`(\w+)\s*=\s*("(?:[^"\\]|\\.)*"|'(?:[^'\\]|\\.)*'|[^,\s]+)`)
)

// jsonCall reads {"name": ..., "arguments": {...}} as models write it: the arguments may be called
// "parameters" and may be a JSON string holding the object.
func jsonCall(raw string) (name string, args map[string]any, ok bool) {
	var v struct {
		Name       string          `json:"name"`
		Arguments  json.RawMessage `json:"arguments"`
		Parameters json.RawMessage `json:"parameters"`
	}
	if json.Unmarshal([]byte(raw), &v) != nil || v.Name == "" {
		return "", nil, false
	}
	a := v.Arguments
	if len(a) == 0 {
		a = v.Parameters
	}
	args = map[string]any{}
	if len(a) > 0 && string(a) != "null" {
		if json.Unmarshal(a, &args) != nil {
			var str string // the arguments written as a string holding JSON
			if json.Unmarshal(a, &str) != nil || json.Unmarshal([]byte(str), &args) != nil {
				return "", nil, false
			}
		}
	}
	return v.Name, args, true
}

// wholeAnswerJSON returns the answer with a single wrapping code fence removed, so an answer that is
// only a JSON call ({"name": ..., "arguments": ...}), plain or fenced, can be read as one.
func wholeAnswerJSON(text string) string {
	t := strings.TrimSpace(text)
	if strings.HasPrefix(t, "```") && strings.HasSuffix(t, "```") && strings.Count(t, "```") == 2 {
		t = strings.TrimSpace(t[3 : len(t)-3])
		if i := strings.Index(t, "\n"); i >= 0 && !strings.HasPrefix(t, "{") {
			t = strings.TrimSpace(t[i+1:]) // the language tag line
		}
	}
	if strings.HasPrefix(t, "{") && strings.HasSuffix(t, "}") {
		return t
	}
	return ""
}

// pyArgValue turns the text after "=" in a call written like code into a JSON value.
func pyArgValue(v string) any {
	if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
		if v[0] == '"' {
			var s string
			if json.Unmarshal([]byte(v), &s) == nil {
				return s
			}
		}
		return v[1 : len(v)-1]
	}
	switch v {
	case "true", "True":
		return true
	case "false", "False":
		return false
	}
	var n float64
	if json.Unmarshal([]byte(v), &n) == nil {
		return n
	}
	return v
}

// maxTextCalls is how many calls written as text one answer may run.
const maxTextCalls = 5

// textSegments splits text into runs that may hold calls and runs that may not:
// fenced code blocks and quoted lines ("> ...") are quotation, not the model's own call.
func textSegments(text string) (segs []string, protected []bool) {
	var cur strings.Builder
	curProt := false
	flush := func() {
		if cur.Len() > 0 {
			segs, protected = append(segs, cur.String()), append(protected, curProt)
			cur.Reset()
		}
	}
	inFence := false
	for _, line := range strings.SplitAfter(text, "\n") {
		trim := strings.TrimSpace(line)
		fence := strings.HasPrefix(trim, "```") || strings.HasPrefix(trim, "~~~")
		prot := inFence || fence || strings.HasPrefix(trim, ">")
		if fence {
			inFence = !inFence
		}
		if prot != curProt {
			flush()
			curProt = prot
		}
		cur.WriteString(line)
	}
	flush()
	return
}

// textToolCalls finds tool calls written as text. rest is the text with them
// removed. Only names in tools count, so ordinary brackets are left alone.
// Calls inside code fences or quoted lines are ignored (a page or file the
// model quotes may contain call syntax) and at most maxTextCalls run.
func textToolCalls(text string, tools []agentTool) (calls []toolCall, rest string) {
	known := map[string]bool{}
	sole := map[string]string{} // tools with exactly one required argument: its name
	for _, t := range tools {
		known[t.Name] = true
		if req, _ := t.Params["required"].([]string); len(req) == 1 {
			sole[t.Name] = req[0]
		}
	}
	add := func(name string, args map[string]any) bool {
		if len(calls) >= maxTextCalls {
			return false
		}
		b, _ := json.Marshal(args)
		calls = append(calls, toolCall{ID: fmt.Sprintf("text%d", len(calls)+1), Name: name, Args: string(b)})
		return true
	}
	// An answer that is only a JSON call: {"name": "read_file", "arguments": {...}}.
	if whole := wholeAnswerJSON(text); whole != "" {
		if name, args, ok := jsonCall(whole); ok && known[name] && add(name, args) {
			return calls, ""
		}
	}
	segs, prot := textSegments(text)
	var out strings.Builder
	for i, seg := range segs {
		if prot[i] {
			out.WriteString(seg)
			continue
		}
		seg = xmlFuncRe.ReplaceAllStringFunc(seg, func(m string) string {
			sub := xmlFuncRe.FindStringSubmatch(m)
			if !known[sub[1]] {
				return m
			}
			args := map[string]any{}
			for _, p := range xmlParamRe.FindAllStringSubmatch(sub[2], -1) {
				args[p[1]] = p[2] // text; the tools read numbers given as text (intArg)
			}
			if !add(sub[1], args) {
				return m
			}
			return ""
		})
		seg = emptyWrapperRe.ReplaceAllString(seg, "")
		seg = tagCallRe.ReplaceAllStringFunc(seg, func(m string) string {
			name, args, ok := jsonCall(tagCallRe.FindStringSubmatch(m)[1])
			if !ok || !known[name] {
				return m
			}
			if !add(name, args) {
				return m
			}
			return ""
		})
		seg = pyCallRe.ReplaceAllStringFunc(seg, func(m string) string {
			sub := pyCallRe.FindStringSubmatch(m)
			if !known[sub[1]] {
				return m
			}
			args := map[string]any{}
			for _, a := range pyArgRe.FindAllStringSubmatch(sub[2], -1) {
				args[a[1]] = pyArgValue(a[2])
			}
			if len(args) == 0 {
				if arg, ok := sole[sub[1]]; ok && strings.TrimSpace(sub[2]) != "" {
					args[arg] = pyArgValue(strings.TrimSpace(sub[2]))
				} else if strings.TrimSpace(sub[2]) != "" {
					return m // arguments we cannot read: leave it as text
				}
			}
			if !add(sub[1], args) {
				return m
			}
			return ""
		})
		seg = plainCallRe.ReplaceAllStringFunc(seg, func(m string) string {
			sub := plainCallRe.FindStringSubmatch(m)
			arg, ok := sole[sub[1]]
			if !ok || sub[4] != sub[1] || strings.TrimSpace(sub[3]) == "" || strings.Contains(sub[3], "[") {
				return m
			}
			if !add(sub[1], map[string]any{arg: strings.TrimSpace(sub[3])}) {
				return m
			}
			return ""
		})
		seg = bracketCallRe.ReplaceAllStringFunc(seg, func(m string) string {
			sub := bracketCallRe.FindStringSubmatch(m)
			if !known[sub[1]] {
				return m
			}
			args := map[string]any{}
			for _, a := range bracketArgRe.FindAllStringSubmatch(sub[2], -1) {
				args[a[1]] = strings.TrimSpace(a[2])
			}
			if !add(sub[1], args) {
				return m
			}
			return ""
		})
		out.WriteString(seg)
	}
	if len(calls) == 0 {
		return nil, text
	}
	return calls, strings.TrimSpace(out.String())
}

// withoutAskingTools drops the tools that act on the cluster (the ones that show
// a card), so a call written as text for one of them is left as text. Used on
// an answer that read outside text.
func withoutAskingTools(tools []agentTool) []agentTool {
	var out []agentTool
	for _, t := range tools {
		if !slices.Contains(actionKinds, t.Name) && t.Name != toolSaveSkill && t.Name != toolMergePull && t.Name != toolStartWorkflow {
			out = append(out, t)
		}
	}
	return out
}

// maskQuoted swaps the fenced code and quoted lines of text for placeholders so block parsers do not read
// blocks inside them (the same rule textToolCalls uses). restore puts the text back.
func maskQuoted(text string) (string, func(string) string) {
	segs, prot := textSegments(text)
	var out strings.Builder
	saved := map[string]string{}
	for i, s := range segs {
		if !prot[i] {
			out.WriteString(s)
			continue
		}
		key := fmt.Sprintf("\x00q%d\x00", i)
		// The line break after it stays, so that a tag below still stands at the start of a line.
		body := strings.TrimSuffix(s, "\n")
		saved[key] = body
		out.WriteString(key + s[len(body):])
	}
	if len(saved) == 0 {
		return text, func(s string) string { return s }
	}
	return out.String(), func(s string) string {
		for k, v := range saved {
			s = strings.Replace(s, k, v, 1)
		}
		return s
	}
}
