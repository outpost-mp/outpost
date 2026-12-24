package main

import "sync"

// wakeup lets goroutines that wait for some controller state wake as soon as it may have changed, instead of
// only on their next timer tick. A waiter takes the channel with wait() BEFORE it looks at the state, then
// selects on that channel (and on its own timer, which stays as a backstop); fire() closes the channel, so every
// waiter that took it wakes and looks again. Its lock is a leaf: fire may be called with c.mu held, and nothing
// is taken while holding it. The zero value is ready to use.
type wakeup struct {
	mu sync.Mutex
	ch chan struct{}
}

// wait returns the channel the next fire closes.
func (w *wakeup) wait() <-chan struct{} {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.ch == nil {
		w.ch = make(chan struct{})
	}
	return w.ch
}

// fire wakes every goroutine waiting on the channel from wait.
func (w *wakeup) fire() {
	if p := recover(); p != nil { // running after a fault: the lock may still be held (crash.go)
		crashNow("fire", p)
	}

	w.mu.Lock()
	defer w.mu.Unlock()
	if w.ch != nil {
		close(w.ch)
		w.ch = nil
	}
}
