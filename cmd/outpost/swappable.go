package main

import "sync/atomic"

// swappable holds a setting or a function that tests replace while work left by an earlier test may still be reading it.
// Outpost itself never changes one. A plain variable is enough for what only the test's own calls read.
type swappable[T any] struct{ p atomic.Pointer[T] }

func swappableOf[T any](v T) *swappable[T] {
	s := &swappable[T]{}
	s.p.Store(&v)
	return s
}

func (s *swappable[T]) get() T { return *s.p.Load() }
