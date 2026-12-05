package main

import "sync"

// opQueue runs functions one at a time, in the order they were added, without
// blocking the caller. The node's read loop uses it for requests that must not
// overtake each other (a stop sent before a start must run before it).
type opQueue struct {
	mu      sync.Mutex
	q       []func()
	running bool
}

func (o *opQueue) add(f func()) {
	o.mu.Lock()
	o.q = append(o.q, f)
	start := !o.running
	o.running = true
	o.mu.Unlock()
	if start {
		go o.drain()
	}
}

func (o *opQueue) drain() {
	for {
		o.mu.Lock()
		if len(o.q) == 0 {
			o.running = false
			o.mu.Unlock()
			return
		}
		f := o.q[0]
		o.q = o.q[1:]
		o.mu.Unlock()
		f()
	}
}
