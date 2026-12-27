package toolscript

import (
	"errors"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"

	"github.com/canonical/starlark/starlark"
)

// Models write Python, and Starlark is a subset of it. prepare rewrites the three habits that would
// otherwise fail most scripts: "import json" (json is already there), "x is None" (Starlark has only ==),
// chained comparisons (a <= x <= b) and f-strings (rewritten to string joins). Everything else is left for the interpreter to report.

var importRe = regexp.MustCompile(`^\s*(?:import\s+([A-Za-z_][\w.]*)|from\s+([A-Za-z_][\w.]*)\s+import\b.*)`)

func prepare(src string) (string, error) {
	src = strings.ReplaceAll(src, "\r\n", "\n")
	lines := strings.Split(src, "\n")
	inside := linesInStrings(src)
	for i, ln := range lines {
		m := importRe.FindStringSubmatch(ln)
		if m == nil || inside[i] {
			continue
		}
		if mod := m[1] + m[2]; mod == "json" && strings.TrimSpace(ln) == "import json" {
			lines[i] = "" // keeps the line numbers
			continue
		}
		return "", fmt.Errorf("Error on line %d: import is not available.\n    %s\nThe tools are already functions you can call, and json.loads and json.dumps are built in. There are no other modules.", i+1, strings.TrimSpace(ln))
	}
	out, err := rewrite(strings.Join(lines, "\n"), 0)
	if err != nil {
		return "", err
	}
	return unchain(out), nil
}

// linesInStrings marks the lines (from 0) that begin inside a string that runs over several lines: text
// there is not code, whatever it looks like.
func linesInStrings(s string) map[int]bool {
	in := map[int]bool{}
	line := 0
	for i := 0; i < len(s); {
		switch c := s[i]; {
		case c == '#':
			for i < len(s) && s[i] != '\n' {
				i++
			}
		case c == '"' || c == '\'':
			end, _, _ := scanString(s, i)
			for _, ch := range []byte(s[i:end]) {
				if ch == '\n' {
					line++
					in[line] = true
				}
			}
			i = end
		case c == '\n':
			line++
			i++
		default:
			i++
		}
	}
	return in
}

var (
	isNotRe = regexp.MustCompile(`\bis\s+not\b`)
	isRe    = regexp.MustCompile(`\bis\b`)
)

func fixCode(code string) string {
	if strings.Contains(code, "is") {
		code = isRe.ReplaceAllString(isNotRe.ReplaceAllString(code, "!="), "==")
	}
	return code
}

func identByte(c byte) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

// rewrite walks the source, leaving comments and plain strings alone, fixing code and turning f-strings
// into expressions.
func rewrite(s string, depth int) (string, error) {
	if depth > 4 {
		return "", errors.New("Error: an f-string is nested too deeply. Build the text with + and str() instead.")
	}
	var b strings.Builder
	start := 0 // where the code not yet written begins
	for i := 0; i < len(s); {
		switch c := s[i]; {
		case c == '#':
			b.WriteString(fixCode(s[start:i]))
			j := strings.IndexByte(s[i:], '\n')
			if j < 0 {
				j = len(s) - i
			}
			b.WriteString(s[i : i+j])
			i += j
			start = i
		case c == '"' || c == '\'':
			p := i
			for p > start && i-p < 2 && strings.IndexByte("rRbBfFuU", s[p-1]) >= 0 {
				p--
			}
			if p > start && identByte(s[p-1]) {
				p = i // the letters end a name, they are not a string prefix
			}
			prefix := s[p:i]
			b.WriteString(fixCode(s[start:p]))
			end, body, quote, closed := scanStringClosed(s, i)
			if strings.ContainsAny(prefix, "fF") {
				// What is text and what is code must never be in doubt here, so the two cases where it
				// could be are refused: a raw f-string (a backslash before a field would escape the quote
				// of the piece written for it) and one that is not closed.
				if strings.ContainsAny(prefix, "rR") {
					return "", errors.New("Error: raw f-strings (rf\"...\") are not available. Build the text with + and str() instead.")
				}
				if !closed {
					return "", errors.New("Error: an f-string is not closed. Build the text with + and str() instead.")
				}
				rest := strings.NewReplacer("f", "", "F", "", "u", "", "U", "").Replace(prefix)
				conv, err := fstring(body, rest, quote, strings.ContainsAny(prefix, "rR"), depth)
				if err != nil {
					return "", err
				}
				b.WriteString(conv)
			} else {
				b.WriteString(strings.NewReplacer("u", "", "U", "").Replace(prefix))
				b.WriteString(s[i:end])
			}
			i = end
			start = i
		default:
			i++
		}
	}
	b.WriteString(fixCode(s[start:]))
	return b.String(), nil
}

// scanString reads the string literal whose opening quote is at s[i]. end is just past its closing quote
// (or where the text stops if it is not closed: the interpreter reports that).
func scanString(s string, i int) (end int, body, quote string) {
	end, body, quote, _ = scanStringClosed(s, i)
	return end, body, quote
}

// scanStringClosed is scanString that also says whether the string has its closing quote.
func scanStringClosed(s string, i int) (end int, body, quote string, closed bool) {
	q := s[i]
	quote = string(q)
	if strings.HasPrefix(s[i:], quote+quote+quote) {
		quote = quote + quote + quote
	}
	j := i + len(quote)
	for j < len(s) {
		switch {
		case s[j] == '\\' && j+1 < len(s):
			j += 2
		case strings.HasPrefix(s[j:], quote):
			return j + len(quote), s[i+len(quote) : j], quote, true
		case s[j] == '\n' && len(quote) == 1:
			return j, s[i+len(quote) : j], quote, false
		default:
			j++
		}
	}
	return len(s), s[min(i+len(quote), len(s)):], quote, false
}

// fstring turns the body of an f-string into ("text" + str(expr) + ...).
func fstring(body, prefix, quote string, raw bool, depth int) (string, error) {
	var parts []string
	var lit strings.Builder
	flush := func() {
		if lit.Len() > 0 {
			text, q := lit.String(), quote
			if len(quote) == 3 && !raw {
				// A piece of a triple-quoted string can end in a quote ("""say "{x}" """): write it as a
				// one-line string, where each quote and line break is escaped.
				text, q = oneLine(text, quote[0]), quote[:1]
			}
			parts = append(parts, prefix+q+text+q)
			lit.Reset()
		}
	}
	for i := 0; i < len(body); {
		c := body[i]
		switch {
		case c == '\\' && !raw && i+1 < len(body):
			lit.WriteString(body[i : i+2])
			i += 2
		case c == '{' && strings.HasPrefix(body[i:], "{{"):
			lit.WriteByte('{')
			i += 2
		case c == '}' && strings.HasPrefix(body[i:], "}}"):
			lit.WriteByte('}')
			i += 2
		case c == '{':
			next, expr, conv, spec, ok := scanField(body, i+1)
			if !ok || strings.TrimSpace(expr) == "" {
				return "", errors.New("Error: an f-string has a { that is not closed. Build the text with + and str() instead.")
			}
			if hashOutsideStrings(expr) {
				return "", errors.New("Error: an f-string has a # inside { }. Build the text with + and str() instead.")
			}
			if strings.ContainsAny(spec, "{}") {
				return "", errors.New("Error: an f-string has a format inside a format ({x:{width}}), which is not available. Build the text with + and str() instead.")
			}
			if raw && len(quote) == 3 && strings.HasSuffix(lit.String(), quote[:1]) {
				return "", errors.New("Error: this raw f-string cannot be read. Build the text with + and str() instead.")
			}
			e, err := rewrite(expr, depth+1)
			if err != nil {
				return "", err
			}
			flush()
			e = "(" + strings.TrimSpace(e) + ")"
			switch {
			case conv == "r":
				parts = append(parts, "repr"+e)
			case spec != "":
				parts = append(parts, "__fmt("+e+", "+strconv.Quote(spec)+")")
			default:
				parts = append(parts, "str"+e)
			}
			i = next
		default:
			lit.WriteByte(c)
			i++
		}
	}
	flush()
	if len(parts) == 0 {
		return prefix + quote + quote, nil
	}
	return "(" + strings.Join(parts, " + ") + ")", nil
}

// hashOutsideStrings: the expression of an f-string field holds a # that would start a comment and
// swallow the code written after the field.
func hashOutsideStrings(e string) bool {
	for i := 0; i < len(e); i++ {
		switch e[i] {
		case '"', '\'':
			end, _, _ := scanString(e, i)
			i = end - 1
		case '#':
			return true
		}
	}
	return false
}

// oneLine rewrites the inside of a triple-quoted string for a string with single quotes of kind q: line
// breaks become \n and bare quotes get a backslash. Escapes already there are kept as they are.
func oneLine(text string, q byte) string {
	var b strings.Builder
	for i := 0; i < len(text); i++ {
		switch c := text[i]; {
		case c == '\\' && i+1 < len(text):
			if text[i+1] == '\n' { // a backslash at the end of a line joins the lines
				i++
				continue
			}
			b.WriteString(text[i : i+2])
			i++
		case c == '\n':
			b.WriteString(`\n`)
		case c == '\r':
		case c == q:
			b.WriteByte('\\')
			b.WriteByte(c)
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

// scanField reads one {expression!r:spec} field starting just after its {. next is just past its }.
func scanField(body string, i int) (next int, expr, conv, spec string, ok bool) {
	depth, start := 0, i
	for j := i; j < len(body); j++ {
		switch c := body[j]; {
		case c == '"' || c == '\'':
			end, _, _ := scanString(body, j)
			j = end - 1
		case c == '(' || c == '[' || c == '{':
			depth++
		case (c == ')' || c == ']' || c == '}') && depth > 0:
			depth--
		case depth > 0:
		case c == '}':
			return j + 1, trimSelfDoc(body[start:j]), "", "", true
		case c == '!' && j+2 < len(body) && strings.IndexByte("rsa", body[j+1]) >= 0 && (body[j+2] == '}' || body[j+2] == ':'):
			conv = string(body[j+1])
			if conv != "r" {
				conv = ""
			}
			expr = body[start:j]
			if body[j+2] == '}' {
				return j + 3, expr, conv, "", true
			}
			end := strings.IndexByte(body[j+3:], '}')
			if end < 0 {
				return 0, "", "", "", false
			}
			return j + 3 + end + 1, expr, conv, body[j+3 : j+3+end], true
		case c == ':':
			end := strings.IndexByte(body[j+1:], '}')
			if end < 0 {
				return 0, "", "", "", false
			}
			return j + 1 + end + 1, body[start:j], "", body[j+1 : j+1+end], true
		}
	}
	return 0, "", "", "", false
}

// trimSelfDoc drops the = of f"{x=}".
func trimSelfDoc(e string) string {
	t := strings.TrimRight(e, " ")
	if strings.HasSuffix(t, "=") && !strings.HasSuffix(t, "==") && !strings.HasSuffix(t, "!=") && !strings.HasSuffix(t, "<=") && !strings.HasSuffix(t, ">=") {
		return t[:len(t)-1]
	}
	return e
}

var specRe = regexp.MustCompile(`^(?:(.)?([<>^]))?([-+ ]?)(0?)(\d{0,3})(,?)(?:\.(\d{1,2}))?([dfFeEgGxXobs%]?)$`)

// formatSpec applies a Python format spec (the part after the colon in an f-string field) to a value. A
// spec it does not know formats as plain str(): odd spacing is better than a failed script.
func formatSpec(v starlark.Value, spec string) string {
	plain := v.String()
	if s, ok := starlark.AsString(v); ok {
		plain = s
	}
	m := specRe.FindStringSubmatch(spec)
	if m == nil {
		return plain
	}
	fill, align, sign, zero, width, comma, prec, typ := m[1], m[2], m[3], m[4], m[5], m[6], m[7], m[8]
	out := plain
	num := false
	switch x := v.(type) {
	case starlark.Int:
		num = true
		i, small := x.Int64()
		switch {
		case !small:
		case typ == "x":
			out = strconv.FormatInt(i, 16)
		case typ == "X":
			out = strings.ToUpper(strconv.FormatInt(i, 16))
		case typ == "o":
			out = strconv.FormatInt(i, 8)
		case typ == "b":
			out = strconv.FormatInt(i, 2)
		case strings.ContainsAny(typ, "fFeEgG%") && typ != "":
			out = formatFloat(float64(i), prec, typ)
			if comma != "" {
				out = commas(out)
			}
		case comma != "":
			out = commas(strconv.FormatInt(i, 10))
		}
	case starlark.Float:
		num = true
		f := float64(x)
		if typ == "" && prec == "" {
			if comma != "" && f == f && f-f == 0 { // not for nan and inf
				out = commas(strconv.FormatFloat(f, 'f', -1, 64))
				if !strings.Contains(out, ".") {
					out += ".0"
				}
			}
			break
		}
		if typ == "" || typ == "d" || typ == "s" {
			typ = "g"
		}
		out = formatFloat(f, prec, typ)
		if comma != "" {
			out = commas(out)
		}
	default:
		if prec != "" && (typ == "" || typ == "s") { // {s:.10} cuts text; {s:.2f} is meant for a number, and must not cut "1234.50" to "12"
			if n, _ := strconv.Atoi(prec); n < len([]rune(out)) {
				out = string([]rune(out)[:n])
			}
		}
	}
	if num && (sign == "+" || sign == " ") && !strings.HasPrefix(out, "-") {
		out = sign + out
	}
	w, _ := strconv.Atoi(width)
	pad := w - len([]rune(out))
	if pad <= 0 {
		return out
	}
	if fill == "" {
		fill = " "
	}
	if align == "" {
		align = "<"
		if num {
			align = ">"
		}
		if zero != "" && num {
			neg := ""
			if strings.HasPrefix(out, "-") || strings.HasPrefix(out, "+") {
				neg, out = out[:1], out[1:]
			}
			return neg + strings.Repeat("0", pad) + out
		}
	}
	switch align {
	case ">":
		return strings.Repeat(fill, pad) + out
	case "^":
		return strings.Repeat(fill, pad/2) + out + strings.Repeat(fill, pad-pad/2)
	}
	return out + strings.Repeat(fill, pad)
}

func formatFloat(f float64, prec, typ string) string {
	if math.IsInf(f, 0) || math.IsNaN(f) {
		return strconv.FormatFloat(f, 'g', -1, 64)
	}
	p := 6
	if prec != "" {
		p, _ = strconv.Atoi(prec)
	}
	switch typ {
	case "%":
		return strconv.FormatFloat(f*100, 'f', p, 64) + "%"
	case "e", "E":
		s := strconv.FormatFloat(f, 'e', p, 64)
		if typ == "E" {
			s = strings.ToUpper(s)
		}
		return s
	case "g", "G":
		if prec == "" {
			p = -1
		}
		return strconv.FormatFloat(f, 'g', p, 64)
	}
	return strconv.FormatFloat(f, 'f', p, 64)
}

func commas(s string) string {
	neg := ""
	if strings.HasPrefix(s, "-") {
		neg, s = "-", s[1:]
	}
	frac := ""
	if i := strings.IndexFunc(s, func(r rune) bool { return r < '0' || r > '9' }); i >= 0 { // .5, e+06, %
		s, frac = s[:i], s[i:]
	}
	var b strings.Builder
	for i, r := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(r)
	}
	return neg + b.String() + frac
}

var fmtBuiltin = starlark.NewBuiltinWithSafety("__fmt", safe, func(th *starlark.Thread, _ *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var v starlark.Value
	var spec string
	if err := starlark.UnpackPositionalArgs("__fmt", args, kwargs, 2, &v, &spec); err != nil {
		return nil, err
	}
	out := formatSpec(v, spec)
	if err := th.AddAllocs(starlark.SafeInt(len(out) + 16)); err != nil {
		return nil, err
	}
	return starlark.String(out), nil
})
