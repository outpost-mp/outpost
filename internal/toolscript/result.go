package toolscript

import (
	"fmt"
	"strings"

	"github.com/canonical/starlark/starlark"
)

// A tool call returns its text. Most results are plain text and come back as a plain string, with
// everything a string can do. A result that holds JSON comes back as a toolResult: a model that sees
// get_issue(number=3) writes issue["title"] as often as json.loads(issue)["title"], so that value answers
// like the parsed data (result["title"], result[0], for x in result, .get, .items, "key" in result) and
// still prints, and passes on to another tool, as the text it was.
type toolResult struct {
	text string
	data starlark.Value // *starlark.Dict or *starlark.List
}

var (
	_ starlark.SafeMapping  = (*toolResult)(nil)
	_ starlark.HasSafeAttrs = (*toolResult)(nil)
	_ starlark.Sliceable    = (*toolResult)(nil)
	_ starlark.Iterable     = (*toolResult)(nil)
)

// newToolResult wraps text. JSON is looked for only where a tool would put it: the whole text, or the
// text after a first line of words.
func newToolResult(th *starlark.Thread, dec *starlark.Builtin, text string) starlark.Value {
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
		return starlark.String(text)
	}
	if v, err := starlark.Call(th, dec, starlark.Tuple{starlark.String(cand)}, nil); err == nil {
		switch v.(type) {
		case *starlark.Dict, *starlark.List:
			r.data = v
			return r
		}
	}
	return starlark.String(text)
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
	if l, ok := r.data.(*starlark.List); ok {
		for i := 0; i < l.Len(); i++ { // "open" in result: is it one of the items
			a, aok := starlark.AsString(l.Index(i))
			b, bok := starlark.AsString(k)
			if aok && bok && a == b {
				return starlark.None, true, nil
			}
		}
		if s, isStr := starlark.AsString(k); isStr {
			// an error is "not found" to `in` and the message to result["key"]
			return nil, false, fmt.Errorf("the result is a list, so it has no key %q. Loop over it, or take an item with result[0]. To look for a word in its text, use %q in str(result)", clip(s, 80), clip(s, 80))
		}
		return nil, false, nil
	}
	s, isStr := starlark.AsString(k)
	if !isStr {
		return nil, false, nil
	}
	var keys []string
	if d, ok := r.data.(*starlark.Dict); ok {
		for _, kv := range d.Keys() {
			if ks, ok := starlark.AsString(kv); ok && len(keys) < 30 {
				keys = append(keys, clip(ks, 40))
			}
		}
	}
	return nil, false, fmt.Errorf("the result has no key %q. Its keys are: %s. To look for a word in its text, use %q in str(result)", clip(s, 80), strings.Join(keys, ", "), clip(s, 80))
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
