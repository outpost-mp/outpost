// Copyright 2014 The Go Authors.  All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package pdf

import "io"

// A Stack represents a stack of values: the operands of the operator being run.
type Stack struct {
	stack []Value
}

func (stk *Stack) Len() int {
	return len(stk.stack)
}

func (stk *Stack) Push(v Value) {
	stk.stack = append(stk.stack, v)
}

func (stk *Stack) Pop() Value {
	n := len(stk.stack)
	if n == 0 {
		return Value{}
	}
	v := stk.stack[n-1]
	stk.stack[n-1] = Value{}
	stk.stack = stk.stack[:n-1]
	return v
}

// Contents returns the bytes of a page's instructions: one stream, or an array of streams that are read as one.
func Contents(v Value) io.Reader {
	if v.Kind() != Array {
		return v.Reader()
	}
	readers := make([]io.Reader, 0, 2*v.Len())
	for i := 0; i < v.Len(); i++ {
		// The parts are apart from each other as if by white space: an operator never runs from one into the next.
		readers = append(readers, v.Index(i).Reader(), &space{})
	}
	return io.MultiReader(readers...)
}

// space gives one line break.
type space struct{ done bool }

func (s *space) Read(p []byte) (int, error) {
	if s.done || len(p) == 0 {
		return 0, io.EOF
	}
	s.done = true
	p[0] = '\n'
	return 1, nil
}

// Interpret reads the instructions of a page or form, pushes the operands onto a stack and calls do for each operator.
// Instructions that make no sense are passed over: a page with a fault in it is read past the fault, as viewers do.
func Interpret(rd io.Reader, do func(stk *Stack, op string)) {
	var stk Stack
	b := newBuffer(rd, 0)
	b.allowEOF = true
	b.allowObjptr = false
	b.allowStream = false
	for {
		tok := b.readToken()
		if tok == io.EOF {
			return
		}
		if kw, ok := tok.(keyword); ok {
			switch kw {
			case "null", "[", "<<":
			case "]", ">>", "{", "}", ")", ">": // closes nothing
				continue
			default:
				do(&stk, string(kw))
				continue
			}
		}
		b.unreadToken(tok)
		stk.Push(Value{data: b.readObject()})
	}
}
