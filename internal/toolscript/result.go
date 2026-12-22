package toolscript

import (
	"fmt"
	"strings"

	"github.com/canonical/starlark/starlark"
)

// A toolResult is what a tool call returns inside a script. Tools return text, but a model that sees
// get_issue(number=3) writes issue["title"] as often as json.loads(issue)["title"], so the value is
// both: it is the text (print, str(), slices, string methods, "word" in result), and when the text holds
// JSON it also answers like the parsed data (result["title"], result[0], for x in result, .get, .items).
type toolResult struct {
	text string
	data starlark.Value // *starlark.Dict or *starlark.List when the text holds JSON, else nil
}

var (
	_ starlark.SafeMapping  = (*toolResult)(nil)
	_ starlark.HasSafeAttrs = (*toolResult)(nil)
	_ starlark.Sliceable    = (*toolResult)(nil)
	_ starlark.Iterable     = (*toolResult)(nil)
)

// newToolResult wraps text. JSON is looked for only where a tool would put it: the whole text, or the
// text after a first line of words.
func newToolResult(th *starlark.Thread, dec *starlark.Builtin, text string) *toolResult {
	r := &toolResult{text: text}
	t := strings.TrimSpace(text)
	cand := ""
	switch {
	case strings.HasPrefix(t, "{") || strings.HasPrefix(t, "["):
		cand = t
	default:
		if nl := strings.IndexByte(t, '\n'); nl >= 0 && nl < 300 {
			if rest := strings.TrimSpace(t[nl+1:]); strings.HasPrefix(rest, "{") || strings.HasPrefix(rest, "[") {
				cand = rest
			}
		}
	}
	if cand == "" {
		return r
	}
	if v, err := starlark.Call(th, dec, starlark.Tuple{starlark.String(cand)}, nil); err == nil {
		switch v.(type) {
		case *starlark.Dict, *starlark.List:
			r.data = v
		}
	}
	return r
}

func (r *toolResult) String() string        { return r.text }
func (r *toolResult) Type() string          { return "result" }
func (r *toolResult) Freeze()               {}
func (r *toolResult) Truth() starlark.Bool  { return r.text != "" }
func (r *toolResult) Hash() (uint32, error) { return starlark.String(r.text).Hash() }

func (r *toolResult) Len() int {
	switch d := r.data.(type) {
	case *starlark.Dict:
		return d.Len()
	case *starlark.List:
		return d.Len()
	}
	return starlark.String(r.text).Len()
}

func (r *toolResult) Index(i int) starlark.Value {
	if l, ok := r.data.(*starlark.List); ok {
		return l.Index(i)
	}
	return starlark.String(r.text).Index(i)
}

func (r *toolResult) Slice(start, end, step int) starlark.Value {
	if l, ok := r.data.(*starlark.List); ok {
		return l.Slice(start, end, step)
	}
	return starlark.String(r.text).Slice(start, end, step)
}

func (r *toolResult) Iterate() starlark.Iterator {
	if it, ok := r.data.(starlark.Iterable); ok {
		return it.Iterate()
	}
	// text has no items to loop over: its lines are the closest thing a script can mean
	lines := strings.Split(r.text, "\n")
	vals := make([]starlark.Value, len(lines))
	for i, l := range lines {
		vals[i] = starlark.String(l)
	}
	return starlark.NewList(vals).Iterate()
}

func (r *toolResult) Get(k starlark.Value) (starlark.Value, bool, error) { return r.SafeGet(nil, k) }

// SafeGet serves result[key], result[i] and "x in result".
func (r *toolResult) SafeGet(th *starlark.Thread, k starlark.Value) (starlark.Value, bool, error) {
	if i, err := starlark.AsInt32(k); err == nil {
		n := r.Len()
		if _, isDict := r.data.(*starlark.Dict); !isDict {
			if i < 0 {
				i += n
			}
			if i < 0 || i >= n {
				return nil, false, fmt.Errorf("index %d out of range: the result has %d items", i, n)
			}
			return r.Index(i), true, nil
		}
	}
	if d, ok := r.data.(*starlark.Dict); ok {
		if v, found, err := d.SafeGet(th, k); err != nil || found {
			return v, found, err
		}
	}
	s, isStr := starlark.AsString(k)
	if !isStr {
		return nil, false, nil
	}
	if d, ok := r.data.(*starlark.Dict); ok { // result["missing"]: say what is there
		if strings.Contains(r.text, s) {
			return starlark.None, true, nil // "word" in result: the text has it, though no key is named so
		}
		var keys []string
		for _, kv := range d.Keys() {
			if ks, ok := starlark.AsString(kv); ok && len(keys) < 30 {
				keys = append(keys, ks)
			}
		}
		return nil, false, fmt.Errorf("the result has no key %q. Its keys are: %s", s, strings.Join(keys, ", "))
	}
	if _, isList := r.data.(*starlark.List); isList {
		if strings.Contains(r.text, s) {
			return starlark.None, true, nil
		}
		return nil, false, fmt.Errorf("the result is a list, so it has no key %q. Loop over it, or take an item with result[0]", s)
	}
	if strings.Contains(r.text, s) {
		return starlark.None, true, nil
	}
	return nil, false, nil
}

func (r *toolResult) Attr(name string) (starlark.Value, error) { return r.SafeAttr(nil, name) }

func (r *toolResult) SafeAttr(th *starlark.Thread, name string) (starlark.Value, error) {
	if d, ok := r.data.(starlark.HasSafeAttrs); ok {
		if v, err := d.SafeAttr(th, name); v != nil && err == nil {
			return v, nil
		}
	}
	return starlark.String(r.text).SafeAttr(th, name)
}

func (r *toolResult) AttrNames() []string {
	names := starlark.String(r.text).AttrNames()
	if d, ok := r.data.(starlark.HasAttrs); ok {
		names = append(names, d.AttrNames()...)
	}
	return names
}

// SafeString lets print() and str() take the result while the interpreter's safety checks are on.
func (r *toolResult) SafeString(_ *starlark.Thread, sb starlark.StringBuilder) error {
	_, err := sb.WriteString(r.text)
	return err
}
