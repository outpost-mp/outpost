package main

import (
	"regexp"
	"strings"
)

// Settings Outpost chooses on its own at load time when nobody chose any: a small
// draft model for speculative decoding and an 8-bit KV cache when the cache would
// not fit. Both are tried first, and if llama-server then fails to start, the load is
// repeated without them (node_llama.go), so a wrong guess costs a retry, not a model.

var sizeTokenRe = regexp.MustCompile(`^(\d+(\.\d+)?b|a\d+(\.\d+)?b|e\d+b|q\d.*|mxfp4|f16|bf16|it|instruct)$`)

// modelFamily is the part of a model's name before its size, such as "qwen3.5" for
// "qwen3.5-122b-a10b-q4km". Models of one family share a tokenizer, which a draft
// model must have in common with its main model.
func modelFamily(name string) string {
	var keep []string
	for _, p := range strings.Split(strings.ToLower(name), "-") {
		if sizeTokenRe.MatchString(p) {
			break
		}
		keep = append(keep, p)
	}
	return strings.Join(keep, "-")
}

const (
	autoDraftMinMain  = 4 << 30   // below this a draft model gains too little
	autoDraftMinBytes = 100 << 20 // not a test file or an embedding model
	autoDraftMaxShare = 4         // the draft must be under 1/4 of the main model
)

// autoDraftFor picks a draft model for main among the models on this node: the
// smallest other model of the same family that is under a quarter of its size. "" when
// there is none, or when main is too small to gain from one.
func autoDraftFor(models []ModelInfo, main string) string {
	fam := modelFamily(main)
	if fam == "" || strings.Contains(strings.ToLower(main), "embed") {
		return ""
	}
	var mainBytes int64
	for _, m := range models {
		if m.Name == main {
			mainBytes = m.Bytes
		}
	}
	if mainBytes < autoDraftMinMain {
		return ""
	}
	best := ""
	var bestBytes int64
	for _, m := range models {
		if m.Name == main || modelFamily(m.Name) != fam || strings.Contains(strings.ToLower(m.Name), "embed") {
			continue
		}
		if m.Bytes < autoDraftMinBytes || m.Bytes*autoDraftMaxShare > mainBytes {
			continue
		}
		if best == "" || m.Bytes < bestBytes {
			best, bestBytes = m.Name, m.Bytes
		}
	}
	return best
}
