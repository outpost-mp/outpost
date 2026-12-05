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
)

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
	segs, prot := textSegments(text)
	var out strings.Builder
	for i, seg := range segs {
		if prot[i] {
			out.WriteString(seg)
			continue
		}
		seg = tagCallRe.ReplaceAllStringFunc(seg, func(m string) string {
			var v struct {
				Name string         `json:"name"`
				Args map[string]any `json:"arguments"`
			}
			if json.Unmarshal([]byte(tagCallRe.FindStringSubmatch(m)[1]), &v) != nil || !known[v.Name] {
				return m
			}
			if v.Args == nil {
				v.Args = map[string]any{}
			}
			if !add(v.Name, v.Args) {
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
		if !slices.Contains(actionKinds, t.Name) {
			out = append(out, t)
		}
	}
	return out
}
