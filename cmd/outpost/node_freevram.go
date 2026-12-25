package main

// The free GPU memory right after a model server ended. A graphics driver gives a program's memory back a moment after
// the program is gone; a reading taken in between is too low, and the next model would be split between GPU and RAM for
// memory that is free a second later, and stay that way until its next load.

import (
	"log"
	"time"
)

const (
	freeSettleRecent = 10 * time.Second        // a server that ended longer ago has nothing left to give back
	freeSettleLeast  = 1500 * time.Millisecond // a reading that stands still counts only this long after the end
	freeSettleMost   = 6 * time.Second
	freeSettlePause  = 500 * time.Millisecond
	freeSettleGrowth = 32 << 20 // less than this is other programs' noise
)

// noteGPUStop remembers that a model server has just ended.
func (n *Node) noteGPUStop() {
	now := time.Now()
	n.gpuStop.Store(&now)
}

// freeVRAMSettled is freeVRAM, read again while the memory of a server that has just ended may still be coming back.
// total is the memory of all the cards.
func (n *Node) freeVRAMSettled(rt *runtimeRecord, total uint64) (uint64, bool) {
	read := func() (uint64, bool) { return n.freeVRAM(rt) }
	stop := n.gpuStop.Load()
	if stop == nil {
		return read()
	}
	first, free, ok := settleFree(read, total, *stop, time.Now, time.Sleep)
	if ok && free > first+freeSettleGrowth {
		log.Printf("free GPU memory was %s right after the last model ended and is %s now", humanBytes(int64(first)), humanBytes(int64(free)))
	}
	return free, ok
}

// settleFree reads until the figure stops growing, most of the memory is free, or the time is up. It returns the first
// and the last reading.
func settleFree(read func() (uint64, bool), total uint64, stop time.Time, now func() time.Time, sleep func(time.Duration)) (first, free uint64, ok bool) {
	recent := now().Sub(stop) < freeSettleRecent
	free, ok = read()
	first = free
	if !ok || !recent {
		return first, free, ok
	}
	for free < total/10*9 && now().Sub(stop) < freeSettleMost {
		sleep(freeSettlePause)
		again, ok := read()
		if !ok {
			break
		}
		grew := again > free+freeSettleGrowth
		free = again
		if !grew && now().Sub(stop) >= freeSettleLeast {
			break
		}
	}
	return first, free, true
}
