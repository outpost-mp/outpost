package main

import (
	"errors"
	"log"
	"slices"
	"sync/atomic"
	"time"
)

// Who has this node's memory and graphics card. The chat model (llama-server), vLLM, the picture server, lending to a
// pool, a tuning run and a model server the owner attached cannot have it side by side, so whoever starts something
// big asks takeGPU first: who has to go, who may refuse, and what the refused one hears is written down there once.
//
// Two requests can want it at the same time. Each takes a ticket when it arrives, and the newer ticket wins, whatever
// order their work gets done in. The numbers are one row for both chat engines: with a row of its own for each, a
// llama.cpp load could not tell that a vLLM load had been asked for after it, and pushed it aside.

// engineTickets is the last ticket given out in this process.
var engineTickets atomic.Int64

func nextTicket() int { return int(engineTickets.Add(1)) }

// beginBoth takes one ticket and puts it down at both chat engines: for a vLLM load, which takes llama-server's place,
// and for an unload, which ends whatever runs. It is called when the request arrives, as llamaMgr.begin is.
func (n *Node) beginBoth() int {
	t := nextTicket()
	n.vllm.arrived(t)
	n.llama.arrived(t, "")
	return t
}

// gpuUser is who asks for the graphics card.
type gpuUser int

const (
	gpuChat    gpuUser = iota // a llama.cpp model is loaded
	gpuTune                   // the tuning run, in place of the model that is loaded
	gpuPicture                // the picture server starts
	gpuLend                   // the memory is lent to a pool
	gpuOwn                    // the server the node's owner attached
)

// Why somebody did not get the card. A replaced load says nothing more; the others are told to the person.
var (
	errAnswering    = errors.New("the model is answering a request: try again when the node is idle")
	errTuning       = errors.New("this node is being tuned; try again in a few minutes")
	errAttached     = errors.New(engineAttachedMsg)
	errLoadReplaced = errors.New(opReplaced)
	errVLLMHolds    = errors.New("this node is serving a vLLM model, which holds its graphics card; unload it to make pictures here")
)

// takeGPU makes room for who, or says why there is none; what runs then stays. ticket is the request's place in the
// row (0 for those that take none). The epoch is llama-server's (llamaMgr.stopIf), for those that start it next. A vLLM
// load asks takeGPUForVLLM.
//
//	            llama.cpp model              vLLM model          picture server       embedding, speech, ...
//	gpuChat     goes, unless answering       the same            goes when idle       stays
//	(vLLM)      goes, unless answering       the same            goes                 go
//	gpuTune     goes, unless answering       (refused before)    goes when idle       stays
//	gpuPicture  sleeps, unless answering     refuses             (its own)            stays
//	            or loading; a pool stays
//	gpuLend     goes                         goes                stays                stays
//	gpuOwn      goes; an answer has          the same            stays                stays
//	            engineBusyGrace to end
func (n *Node) takeGPU(who gpuUser, ticket int) (epoch int, err error) {
	switch who {
	case gpuChat:
		if err := n.mayLoad(ticket); err != nil {
			return 0, err
		}
		// vLLM first: when it says no, llama-server's model has not been touched. Only one of them has a model.
		if had, err := n.vllm.makeWay(ticket); err != nil {
			return 0, err
		} else if had {
			n.saveAutoload(nil)
		}
		if epoch, err = n.llama.makeWay(ticket); err == nil {
			n.sd.stopIdle()
		}
		return epoch, err
	case gpuTune:
		if epoch, err = n.llama.makeWay(ticket); err == nil {
			n.sd.stopIdle()
			n.waitStopped()
		}
		return epoch, err
	case gpuPicture:
		if n.vllm.holdsCard() { // sdMgr.ensureOnce asks again
			return 0, errVLLMHolds
		}
		_, err = n.llama.unloadNow("making room for an image model") // it loads again on its next request
		if errors.Is(err, errUnloadNothing) || errors.Is(err, errUnloadPooled) {
			err = nil
			n.waitStopped()
			if n.vllm.holdsCard() { // a load that waited for the same model
				err = errVLLMHolds
			}
		}
		return 0, err
	case gpuLend:
		n.llama.stop()
		n.vllm.stop()
	case gpuOwn:
		if n.ext.sinceAttach() >= engineBusyGrace {
			n.llama.stop()
			n.vllm.stop()
		} else if _, err := n.vllm.makeWay(nextTicket()); err != nil {
			return 0, err
		} else if !n.llama.stopUnlessBusy() {
			return 0, errAnswering
		}
	}
	n.saveAutoload(nil)
	return 0, nil
}

// answerPatience is how long a load waits for the running model to finish answering before it is refused. An answer that
// a person sees as complete is followed by saving the chat's cache and by short requests of the controller's own (the
// chat's title), and for those seconds the node still counts as answering.
var answerPatience = 20 * time.Second

// waitAnswered waits until no chat model answers, at most until end, and says whether none does. It ends early when the
// load that waits is over: something newer was asked for.
func (n *Node) waitAnswered(end time.Time, over func() bool) bool {
	for {
		n.llama.mu.Lock()
		busy := n.llama.busy
		n.llama.mu.Unlock()
		if busy == 0 && n.vllm.busyNow() == 0 {
			return true
		}
		if !time.Now().Before(end) || over() {
			return false
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// waitStopped waits for a chat model that somebody else is stopping right now: it counts as unloaded from the first
// moment, and holds its memory to the last.
func (n *Node) waitStopped() {
	n.llama.last.wait()
	if n.vllm != nil {
		n.vllm.last.wait()
	}
}

// takeGPUForVLLM is takeGPU for a vLLM load, which holds vllmMgr.opMu from its start to its end.
func (n *Node) takeGPUForVLLM(ticket int) error {
	if err := n.mayLoad(ticket); err != nil {
		return err
	}
	if _, err := n.vllm.stopUnless(ticket); err != nil {
		return err
	}
	if _, err := n.llama.makeWay(ticket); err != nil {
		return err
	}
	n.stopSideServers() // vLLM takes nearly the whole card
	return nil
}

// mayLoad asks again what a load asked when it began: it can have checked its files for minutes since.
func (n *Node) mayLoad(ticket int) error {
	if n.llama.actedSince(ticket) {
		return errLoadReplaced
	}
	if n.ext.attached() {
		return errAttached
	}
	if n.tuning() {
		return errTuning
	}
	return nil
}

// stopSideServers stops the picture server and the embedding, speech and reranking servers; each
// starts again when it is next needed.
func (n *Node) stopSideServers() {
	n.stopSmallServers()
	if n.sd != nil {
		n.sd.stop()
	}
}

// smallServers are the embedding, speech, reranking and decision servers this node has.
func (n *Node) smallServers() []*embedMgr {
	return slices.DeleteFunc([]*embedMgr{n.embed, n.speech, n.rerank, n.decide}, func(e *embedMgr) bool { return e == nil })
}

// stopSmallServers stops them; each starts again when it is next needed.
func (n *Node) stopSmallServers() {
	for _, e := range n.smallServers() {
		e.stop()
	}
}

// stopIdle stops the picture server unless it is making a picture: another model needs the memory it holds.
func (m *sdMgr) stopIdle() {
	if m == nil {
		return
	}
	if m.stopWhen(func() bool { return m.busy == 0 && m.testURL == "" }) {
		log.Printf("sd-server was stopped to make room for another model")
	}
}
