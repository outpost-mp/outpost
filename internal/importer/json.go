package importer

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"strings"
	"time"
)

// budget is a reader that gives up when one value is larger than maxElem, or the whole file than maxJSONFile. The JSON
// decoder holds a value in memory until it is complete, so an export must not choose how large that is.
type budget struct {
	r           io.Reader
	left, total int64
}

func (b *budget) Read(p []byte) (int, error) {
	if b.left <= 0 || b.total <= 0 {
		return 0, errTooBig
	}
	if m := min(b.left, b.total); int64(len(p)) > m {
		p = p[:m]
	}
	n, err := b.r.Read(p)
	b.left -= int64(n)
	b.total -= int64(n)
	return n, err
}

var errNotList = errors.New("not a list")

// eachElem calls fn for each element of the list in r: the top level itself, or a list under one of keys when the top
// level is an object. key is "" for the top level. Everything else is stepped over without being held.
func eachElem(r io.Reader, keys []string, fn func(key string, raw json.RawMessage) error) error {
	b := &budget{r: r, left: maxElem, total: maxJSONFile}
	dec := json.NewDecoder(b)
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	list := func(key string) error {
		for dec.More() {
			b.left = maxElem
			var raw json.RawMessage
			if err := dec.Decode(&raw); err != nil {
				return err
			}
			if err := fn(key, raw); err != nil {
				return err
			}
		}
		_, err := dec.Token()
		return err
	}
	switch tok {
	case json.Delim('['):
		return list("")
	case json.Delim('{'):
	default:
		return errNotList
	}
	for dec.More() {
		b.left = maxElem
		k, err := dec.Token()
		if err != nil {
			return err
		}
		v, err := dec.Token()
		if err != nil {
			return err
		}
		d, open := v.(json.Delim)
		if !open {
			continue
		}
		if name, _ := k.(string); d == '[' && contains(keys, name) {
			if err := list(name); err != nil {
				return err
			}
			continue
		}
		for depth := 1; depth > 0; {
			b.left = maxElem
			v, err := dec.Token()
			if err != nil {
				return err
			}
			switch v {
			case json.Delim('['), json.Delim('{'):
				depth++
			case json.Delim(']'), json.Delim('}'):
				depth--
			}
		}
	}
	return nil
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// obj is JSON whose shape is not certain. Its getters answer the zero value for anything unexpected.
type obj map[string]any

func toObj(raw []byte) obj {
	var o obj
	if crowded(raw) || json.Unmarshal(raw, &o) != nil {
		return nil
	}
	return o
}

// crowded says that a value has far more parts than any real chat: held in memory they take many times its size.
func crowded(raw []byte) bool {
	return bytes.Count(raw, []byte(","))+bytes.Count(raw, []byte("["))+bytes.Count(raw, []byte("{")) > 3_000_000
}

func asObj(v any) obj {
	m, _ := v.(map[string]any)
	return m
}

func asList(v any) []any {
	l, _ := v.([]any)
	return l
}

func (o obj) obj(k string) obj    { return asObj(o[k]) }
func (o obj) list(k string) []any { return asList(o[k]) }
func (o obj) has(k string) bool   { _, ok := o[k]; return ok }

// str is the first of keys that holds a text which is not empty.
func (o obj) str(keys ...string) string {
	for _, k := range keys {
		if s, ok := o[k].(string); ok && strings.TrimSpace(s) != "" {
			return s
		}
	}
	return ""
}

func (o obj) yes(k string) bool { b, _ := o[k].(bool); return b }

func (o obj) time(keys ...string) time.Time {
	for _, k := range keys {
		if t := asTime(o[k]); !t.IsZero() {
			return t
		}
	}
	return time.Time{}
}

var timeShapes = []string{time.RFC3339Nano, "2006-01-02T15:04:05.999999999", "2006-01-02 15:04:05.999999999", "1/2/2006 15:04:05 -07:00", "1/2/2006 3:04:05 PM -07:00", "1/2/2006 3:04:05 PM"}

// asTime reads seconds or milliseconds since 1970, a date as text, or MongoDB's {"$date": ...}.
func asTime(v any) time.Time {
	var t time.Time
	switch x := v.(type) {
	case float64:
		if x > 1e11 { // milliseconds: as seconds this is past the year 5000
			x /= 1000
		}
		if x > 0 && x < 1e11 {
			t = time.Unix(0, int64(x*1e6)*1e3)
		}
	case string:
		x = strings.TrimSpace(x)
		if n, err := strconv.ParseFloat(x, 64); err == nil {
			return asTime(n)
		}
		for _, f := range timeShapes {
			if p, err := time.Parse(f, x); err == nil {
				t = p
				break
			}
		}
	case map[string]any:
		if d, ok := x["$date"]; ok {
			return asTime(d)
		}
		return asTime(x["$numberLong"])
	}
	if y := t.Year(); y < 2015 || y > 2100 { // none of these apps is older; a wild year does not save as JSON
		return time.Time{}
	}
	return t.UTC()
}
