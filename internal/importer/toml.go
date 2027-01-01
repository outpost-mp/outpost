package importer

import (
	"regexp"
	"strconv"
	"strings"
)

// Codex keeps its settings in TOML. Only what this needs of TOML is read: tables named mcp_servers.NAME with texts,
// lists of texts and small tables on one line. Anything else is stepped over.

type tomlServer struct {
	name string
	o    obj
}

var tomlHead = regexp.MustCompile(`^\[\s*mcp_servers\.(?:"([^"]+)"|'([^']+)'|([A-Za-z0-9_-]+))\s*(?:\.\s*([A-Za-z0-9_-]+)\s*)?\]$`)

func tomlServers(t string) []tomlServer {
	var out []tomlServer
	var cur obj
	lines := strings.Split(t, "\n")
	for i := 0; i < len(lines); i++ {
		line := strings.TrimSpace(tomlBare(lines[i]))
		if strings.HasPrefix(line, "[") {
			cur = nil
			m := tomlHead.FindStringSubmatch(line)
			if m == nil {
				continue
			}
			name := m[1] + m[2] + m[3]
			at := -1
			for j := range out {
				if out[j].name == name {
					at = j
				}
			}
			if at < 0 && len(out) == maxServers {
				continue
			}
			if at < 0 {
				out = append(out, tomlServer{name, obj{}})
				at = len(out) - 1
			}
			cur = out[at].o
			if m[4] != "" {
				in := map[string]any{}
				cur[m[4]] = in
				cur = in
			}
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok || cur == nil {
			continue
		}
		v = strings.TrimSpace(v)
		for n := 0; n < 200 && strings.HasPrefix(v, "[") && !strings.HasSuffix(v, "]") && i+1 < len(lines); n++ { // a list over several lines
			i++
			v += " " + strings.TrimSpace(tomlBare(lines[i]))
		}
		cur[strings.Trim(strings.TrimSpace(k), `"'`)] = tomlValue(v, 0)
	}
	return out
}

// tomlTop is a text at the top of the file, before the first table.
func tomlTop(t, key string) string {
	lines := strings.Split(t, "\n")
	for i, l := range lines {
		l = strings.TrimSpace(l)
		if strings.HasPrefix(l, "[") {
			return ""
		}
		k, v, ok := strings.Cut(l, "=")
		if !ok || strings.TrimSpace(k) != key {
			continue
		}
		v = strings.TrimSpace(v)
		for _, q := range []string{`"""`, `'''`} {
			if rest, ok := strings.CutPrefix(v, q); ok {
				text, _, _ := strings.Cut(rest+"\n"+strings.Join(lines[i+1:], "\n"), q)
				return strings.TrimSpace(text)
			}
		}
		s, _ := tomlValue(tomlBare(v), 0).(string)
		return s
	}
	return ""
}

// tomlBare is a line without its comment.
func tomlBare(l string) string {
	var q rune
	esc := false
	for i, r := range l {
		switch {
		case esc:
			esc = false
		case q == '"' && r == '\\':
			esc = true
		case q != 0:
			if r == q {
				q = 0
			}
		case r == '"' || r == '\'':
			q = r
		case r == '#':
			return l[:i]
		}
	}
	return l
}

func tomlValue(v string, depth int) any {
	if depth > 4 {
		return nil
	}
	v = strings.TrimSpace(v)
	switch {
	case strings.HasPrefix(v, "["):
		var l []any
		for _, x := range tomlSplit(strings.TrimSuffix(v[1:], "]")) {
			l = append(l, tomlValue(x, depth+1))
		}
		return l
	case strings.HasPrefix(v, "{"):
		m := map[string]any{}
		for _, x := range tomlSplit(strings.TrimSuffix(v[1:], "}")) {
			if k, in, ok := strings.Cut(x, "="); ok {
				m[strings.Trim(strings.TrimSpace(k), `"'`)] = tomlValue(in, depth+1)
			}
		}
		return m
	case len(v) >= 2 && v[0] == '"' && v[len(v)-1] == '"':
		if s, err := strconv.Unquote(v); err == nil {
			return s
		}
		return v[1 : len(v)-1]
	case len(v) >= 2 && v[0] == '\'' && v[len(v)-1] == '\'':
		return v[1 : len(v)-1]
	}
	return nil // numbers, dates and switches: nothing here uses them
}

// tomlSplit cuts at the commas that are outside texts and brackets.
func tomlSplit(s string) []string {
	var out []string
	var q rune
	esc := false
	depth, from := 0, 0
	for i, r := range s {
		switch {
		case esc:
			esc = false
		case q == '"' && r == '\\':
			esc = true
		case q != 0:
			if r == q {
				q = 0
			}
		case r == '"' || r == '\'':
			q = r
		case r == '[' || r == '{':
			depth++
		case r == ']' || r == '}':
			depth--
		case r == ',' && depth == 0:
			out = append(out, s[from:i])
			from = i + 1
		}
	}
	if strings.TrimSpace(s[from:]) != "" {
		out = append(out, s[from:])
	}
	return out
}
