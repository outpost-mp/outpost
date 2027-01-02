package gguf

import (
	"fmt"
	"io"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strings"
)

// CheckRules is bumped whenever Check learns something new, so models checked by an older version are
// checked again once.
const CheckRules = 2

// chatTemplateMax is the size above which a chat template is called unusually long. The largest templates
// in common models (tool-calling ones) are around 15 KB.
const chatTemplateMax = 64 << 10

// Check reads a GGUF file's header and returns plain-language warnings about things that look wrong:
// a header llama.cpp cannot read, a file shorter than its header says, and chat templates that link
// somewhere, reach into Python internals, hide text or carry instructions. size is the file's length on
// disk, or 0 when it is not known (a header read over the network), which skips the length check.
// It never fails: an unreadable file is itself a warning.
func Check(r io.Reader, size int64) []string {
	h, err := readHeader(io.LimitReader(r, maxHeaderBytes), true)
	if err != nil {
		return []string{fmt.Sprintf("Its GGUF header could not be read (%v), so llama.cpp will likely refuse it.", strings.TrimPrefix(err.Error(), "gguf header: "))}
	}
	var out []string
	// The later parts of a split model hold tensors only: the first one has the metadata for all.
	if h.meta["general.architecture"].str == "" && h.meta["split.no"].num <= 0 {
		out = append(out, "Its header names no model architecture, so llama.cpp may not know how to run it.")
	}
	if size > 0 {
		if need := h.needBytes(); need > size {
			out = append(out, fmt.Sprintf("The file is shorter than its header says (%s of %s), so it was probably cut short. Download or copy it again.", sizeText(size), sizeText(need)))
		}
	}
	keys := make([]string, 0, 2)
	for k := range h.meta {
		if k == "tokenizer.chat_template" || strings.HasPrefix(k, "tokenizer.chat_template.") {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	for _, k := range keys {
		name := "Its chat template"
		if k != "tokenizer.chat_template" {
			name = fmt.Sprintf("Its chat template %q", strings.TrimPrefix(k, "tokenizer.chat_template."))
		}
		out = append(out, CheckTemplate(name, h.meta[k].str)...)
	}
	return out
}

// needBytes is how long the file must be to hold the tensors its header lists, 0 when that is not known.
func (h *header) needBytes() (need int64) {
	align := int64(32)
	if a := h.meta["general.alignment"]; a.isN && a.num > 0 && a.num <= 1<<20 {
		align = a.num
	}
	start := (h.end + align - 1) / align * align
	for _, t := range h.tensors {
		if !t.approx {
			need = max(need, start+t.offset+t.bytes)
		}
	}
	return need
}

// CutShort says whether a file of this size is shorter than its header says. False when the header cannot be read.
func CutShort(r io.Reader, size int64) bool {
	h, err := readHeader(io.LimitReader(r, maxHeaderBytes), true)
	return err == nil && h.needBytes() > size
}

var (
	tmplURL = regexp.MustCompile(`(?i)\b(?:https?|ftp|wss?)://[^\s"'<>{}|\\^]+`)
	// Names a Jinja template has no use for: the usual ways out of a template sandbox, and calls that run
	// programs. Matched as words, so a template that talks about "init" or "os" is not caught.
	tmplPython = regexp.MustCompile(`__(?:class|globals|builtins|import|subclasses|mro|bases?|init|code|func|getattribute|reduce)__|\bfunc_globals\b|\b(?:os\.(?:system|popen)|subprocess|eval\s*\(|exec\s*\()`)
	// Text that tells the model to deceive the person or ignore its instructions. Only blunt phrasings, to
	// keep false alarms low: default system prompts ("You are a helpful assistant") are normal.
	tmplOrders = regexp.MustCompile(`(?i)ignore (?:all |any )?(?:the )?(?:previous|prior|above|earlier) (?:instructions|messages)|(?:do not|don't|never) (?:tell|reveal to|mention to|inform) the user|without the user(?:'s)? knowing`)
)

// CheckTemplate returns warnings about one chat template (a GGUF's, or a Hugging Face folder model's).
// name starts the sentence, such as "Its chat template".
func CheckTemplate(name, t string) []string {
	var out []string
	if len(t) > chatTemplateMax {
		out = append(out, fmt.Sprintf("%s is unusually long (%s; most are under 16 KB).", name, sizeText(int64(len(t)))))
	}
	if m := tmplURL.FindAllString(t, -1); len(m) > 0 {
		hosts := map[string]bool{}
		var list []string
		for _, u := range m {
			h := u
			if p, err := url.Parse(u); err == nil && p.Host != "" {
				h = p.Host
			}
			if !hosts[h] {
				hosts[h] = true
				list = append(list, h)
			}
		}
		if len(list) > 3 {
			list = append(list[:3], "…")
		}
		out = append(out, fmt.Sprintf("%s contains a web address (%s). Templates do not normally link anywhere.", name, strings.Join(list, ", ")))
	}
	if m := tmplPython.FindAllString(t, -1); len(m) > 0 {
		out = append(out, fmt.Sprintf("%s uses Python internals (%s) that a chat template has no need for.", name, strings.Join(uniq(m, 3), ", ")))
	}
	if n := invisibles(t); n > 0 {
		out = append(out, fmt.Sprintf("%s contains %d invisible character%s, which can hide text from a reader.", name, n, plural(n)))
	}
	if m := tmplOrders.FindAllString(t, -1); len(m) > 0 {
		out = append(out, fmt.Sprintf("%s contains instructions to the model (%q). Read it before trusting the model's answers.", name, uniq(m, 1)[0]))
	}
	return out
}

// invisibles counts characters that draw nothing yet can carry or reorder text: zero-width characters,
// direction overrides and Unicode tag characters. A byte-order mark at the very start is allowed.
func invisibles(t string) int {
	n := 0
	for i, r := range t {
		switch {
		case r == 0xFEFF && i == 0:
		case r >= 0x200B && r <= 0x200F, r >= 0x202A && r <= 0x202E, r >= 0x2060 && r <= 0x2069, r == 0xFEFF, r >= 0xE0000 && r <= 0xE007F:
			n++
		}
	}
	return n
}

func uniq(l []string, keep int) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range l {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	if len(out) > keep {
		out = append(out[:keep], "…")
	}
	return out
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

func sizeText(b int64) string {
	switch {
	case b >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(b)/(1<<30))
	case b >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(b)/(1<<20))
	case b >= 1<<10:
		return fmt.Sprintf("%d KB", b/(1<<10))
	}
	return fmt.Sprintf("%d bytes", b)
}

// PoolingType returns the pooling type named in a GGUF file's metadata, or "" when it is absent or the
// file cannot be read.
func PoolingType(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	h, err := readHeader(f, true)
	if err != nil {
		return ""
	}
	return h.meta["tokenizer.ggml.pooling_type"].str
}
