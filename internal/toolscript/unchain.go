package toolscript

import (
	"sort"
	"strconv"
	"strings"
)

// Python chains comparisons (1 <= n <= 12) and Starlark refuses them. Small models write them all the
// time, and when told "use parens" they add parentheses around the whole chain and fail again, so
// unchain rewrites a chain into what Python means by it:
//
//	a <= b <= c    becomes    (a <= __keep(1, b) and __kept(1) <= c)
//
// __keep remembers the middle value and __kept gives it back, so b is evaluated once, as in Python (b may
// be a tool call). The parentheses keep a leading "not" and the like meaning what they meant.

type pyTok struct {
	kind       byte // 'w' word, 'n' number, 's' string, 'o' operator, '(' open, ')' close, 'l' newline, 'c' comment
	text       string
	start, end int
}

var pyOps = []string{"**=", "//=", ">>=", "<<=", "==", "!=", "<=", ">=", "+=", "-=", "*=", "/=", "%=", "&=", "|=", "^=", "->", "**", "//", "<<", ">>"}

func pyTokens(s string) []pyTok {
	var out []pyTok
	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case c == '\n':
			out = append(out, pyTok{'l', "\n", i, i + 1})
			i++
		case c == ' ' || c == '\t' || c == '\r':
			i++
		case c == '\\' && i+1 < len(s) && s[i+1] == '\n':
			i += 2
		case c == '#':
			j := strings.IndexByte(s[i:], '\n')
			if j < 0 {
				j = len(s) - i
			}
			out = append(out, pyTok{'c', s[i : i+j], i, i + j})
			i += j
		case c == '"' || c == '\'':
			end, _, _ := scanString(s, i)
			out = append(out, pyTok{'s', s[i:end], i, end})
			i = end
		case c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z':
			j := i
			for j < len(s) && identByte(s[j]) {
				j++
			}
			if j < len(s) && (s[j] == '"' || s[j] == '\'') && j-i <= 2 && strings.Trim(s[i:j], "rRbB") == "" {
				end, _, _ := scanString(s, j) // r"..." and b"..."
				out = append(out, pyTok{'s', s[i:end], i, end})
				i = end
				continue
			}
			out = append(out, pyTok{'w', s[i:j], i, j})
			i = j
		case c >= '0' && c <= '9':
			j := i
			for j < len(s) && (identByte(s[j]) || s[j] == '.') {
				j++
			}
			out = append(out, pyTok{'n', s[i:j], i, j})
			i = j
		case c == '(' || c == '[' || c == '{':
			out = append(out, pyTok{'(', s[i : i+1], i, i + 1})
			i++
		case c == ')' || c == ']' || c == '}':
			out = append(out, pyTok{')', s[i : i+1], i, i + 1})
			i++
		default:
			op := s[i : i+1]
			for _, o := range pyOps {
				if strings.HasPrefix(s[i:], o) {
					op = o
					break
				}
			}
			out = append(out, pyTok{'o', op, i, i + len(op)})
			i += len(op)
		}
	}
	return out
}

// Words and operators that end an expression a comparison chain can be part of.
var chainEnds = map[string]bool{
	"and": true, "or": true, "not": true, "if": true, "else": true, "elif": true, "for": true, "in": true, "is": true,
	"lambda": true, "return": true, "while": true, "assert": true, "def": true,
	",": true, ":": true, ";": true, "=": true,
	"+=": true, "-=": true, "*=": true, "/=": true, "%=": true, "&=": true, "|=": true, "^=": true, "**=": true, "//=": true, ">>=": true, "<<=": true,
}

var compareOps = map[string]bool{"<": true, ">": true, "<=": true, ">=": true, "==": true, "!=": true}

type insertion struct {
	pos   int
	text  string
	close bool
	depth int
	seq   int
}

func unchain(src string) string {
	if !strings.ContainsAny(src, "<>=") {
		return src
	}
	// A region is one run of code a chain can sit in. open: it begins at the start of a line, so its real
	// start is its first token. Text put in before the indentation would move the statement out of its block.
	type region struct {
		start int
		open  bool
		ops   []pyTok
	}
	var ins []insertion
	key := 0
	stack := []*region{{open: true}}
	finish := func(end int) {
		depth := len(stack) - 1
		r := stack[depth]
		if len(r.ops) < 2 {
			return
		}
		ins = append(ins, insertion{pos: r.start, text: "(", depth: depth, seq: len(ins)})
		for i := 1; i < len(r.ops); i++ {
			key++
			k := strconv.Itoa(key)
			// the operand between two operators: kept once, used on both sides
			ins = append(ins, insertion{pos: r.ops[i-1].end, text: " __keep(" + k + ", ", depth: depth, seq: len(ins)})
			ins = append(ins, insertion{pos: r.ops[i].start, text: ") and __kept(" + k + ") ", close: true, depth: depth, seq: len(ins)})
		}
		ins = append(ins, insertion{pos: end, text: ")", close: true, depth: depth, seq: len(ins)})
	}
	for _, t := range pyTokens(src) {
		top := stack[len(stack)-1]
		lineEnd := t.kind == 'c' || t.kind == 'l'
		if top.open && !lineEnd {
			top.start, top.open = t.start, false
		}
		switch {
		case t.kind == '(':
			stack = append(stack, &region{start: t.end})
		case t.kind == ')':
			finish(t.start)
			if len(stack) > 1 {
				stack = stack[:len(stack)-1]
			} else {
				*top = region{start: t.end}
			}
		case t.kind == 'c', t.kind == 'l' && len(stack) == 1, (t.kind == 'w' || t.kind == 'o') && chainEnds[t.text]:
			finish(t.start)
			*top = region{start: t.end, open: lineEnd}
		case t.kind == 'o' && compareOps[t.text]:
			top.ops = append(top.ops, t)
		}
	}
	for len(stack) > 0 {
		finish(len(src))
		stack = stack[:len(stack)-1]
	}
	if len(ins) == 0 {
		return src
	}
	// At one position, closing text goes before opening text; inner closes before outer ones, outer opens first.
	sort.SliceStable(ins, func(i, j int) bool {
		a, b := ins[i], ins[j]
		switch {
		case a.pos != b.pos:
			return a.pos < b.pos
		case a.close != b.close:
			return a.close
		case a.depth != b.depth:
			return (a.depth > b.depth) == a.close
		}
		return a.seq < b.seq
	})
	var b strings.Builder
	last := 0
	for _, in := range ins {
		b.WriteString(src[last:in.pos])
		b.WriteString(in.text)
		last = in.pos
	}
	b.WriteString(src[last:])
	return b.String()
}
