package main

// Some local models (Qwen coder builds in particular) write a tool call as
// plain text instead of using the server's tool-call field, for example
// "[read_file] [path:README.md] [/read_file]". Without this the raw syntax
// became the answer. textToolCalls reads the common variants so the call runs.

import (
	"encoding/json"
	"fmt"
	"regexp"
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

// textToolCalls finds tool calls written as text. rest is the text with them
// removed. Only names in tools count, so ordinary brackets are left alone.
func textToolCalls(text string, tools []agentTool) (calls []toolCall, rest string) {
	known := map[string]bool{}
	sole := map[string]string{} // tools with exactly one required argument: its name
	for _, t := range tools {
		known[t.Name] = true
		if req, _ := t.Params["required"].([]string); len(req) == 1 {
			sole[t.Name] = req[0]
		}
	}
	rest = text
	add := func(name string, args map[string]any) {
		b, _ := json.Marshal(args)
		calls = append(calls, toolCall{ID: fmt.Sprintf("text%d", len(calls)+1), Name: name, Args: string(b)})
	}
	rest = tagCallRe.ReplaceAllStringFunc(rest, func(m string) string {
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
		add(v.Name, v.Args)
		return ""
	})
	rest = plainCallRe.ReplaceAllStringFunc(rest, func(m string) string {
		sub := plainCallRe.FindStringSubmatch(m)
		arg, ok := sole[sub[1]]
		if !ok || sub[4] != sub[1] || strings.TrimSpace(sub[3]) == "" || strings.Contains(sub[3], "[") {
			return m
		}
		add(sub[1], map[string]any{arg: strings.TrimSpace(sub[3])})
		return ""
	})
	rest = bracketCallRe.ReplaceAllStringFunc(rest, func(m string) string {
		sub := bracketCallRe.FindStringSubmatch(m)
		if !known[sub[1]] {
			return m
		}
		args := map[string]any{}
		for _, a := range bracketArgRe.FindAllStringSubmatch(sub[2], -1) {
			args[a[1]] = strings.TrimSpace(a[2])
		}
		add(sub[1], args)
		return ""
	})
	if len(calls) == 0 {
		return nil, text
	}
	return calls, strings.TrimSpace(rest)
}
