---
title: The node's locks, fields and model-server rules, held by tests
status: Built (this PR); untested on the real cluster, real Windows and real Macs
size: M
manual: Tests that read the source (`cmd/outpost/nodeguard_test.go`). Of the three faults they led to, one is replayed by `TestRequestThatBeginsWhileALoadChecksIsNotCutOff`; the other two (a 12 second wait in the connection's reader, a field read after its lock) need an exact moment that no lab check makes happen on demand
---
A design review of the node code (2026-12-24), after the one of the controller, looked at what the node's biggest
structures own, which locks guard what, and how starting, stopping and restarting a model server goes wrong. The
node faults of the days before had the same shape as the controller's: a rule that lived only in notes was broken
again by the next change, and a rule held by a test was not. The review's plan has five stages; this is the first,
and it moves no code beyond a few small fixes.

- **Every lock the node reaches has a kind** (`nodeLockKind`): a state lock (held for a few lines, never while
  waiting), a turn lock (held on purpose while one operation waits, so that two do not run at once), or the send
  lock of the connection. A new lock without a line fails `TestNodeLocksHaveAKind`.
- **No waiting under a state lock.** `TestNoWaitingUnderLock`, written for the controller, now also covers every
  state lock of the node.
- **No turn lock taken under a state lock** (`TestNoTurnLockUnderANodeStateLock`): the state lock would then be
  held for as long as the other operation takes.
- **Every field of the `Node` and of the five types that run a model server has its guard written down**
  (`nodeFieldGuards`), and a field used without its lock fails `TestNodeFieldsAreUsedUnderTheirLock`. The scan is
  the controller's (`fieldGuardScan`), which now takes the type to look at.
- **The rules for a program the node starts** (`TestChildProgramsFollowTheRules`): ask whether the node is leaving
  before the start and again in the locked step that registers the process; one `Wait` per process, in the
  function that owns it; `stopServers` stops every such program the `Node` has. A new manager type must be added
  to `nodeChildPrograms`.
- **The connection's reader stays quick and keeps order** (`TestConnectionReaderStaysQuickAndInOrder`): a job, a
  load and a cancel are registered in the reader before any goroutine starts, and the reader calls only functions
  on a list of quick ones (`readerQuick`). A new call from the reader is a decision.
- `TestLockOrder` now follows a call through a field (`n.llama.stop()`), which it did not before. (`goCold` is one
  locked step since stage C, `docs/roadmap/node-chat-model-state.md`.)

## Faults found

- **A request that began in the moment a load was checking "is the node busy?" was cut off.** The look at the
  request count and the stop of the old server were two locked steps. `stopForLoad` in `cmd/outpost/node_llama.go`
  now refuses in the same locked step that stops, for a load, a vLLM load and a tuning run. The load is refused
  with "the model is answering a request".
- **Asking llama-server which options it has (`--help`, up to 12 seconds) ran under a lock** that the node's
  hello to the controller and the connection's reader both take. `specSupport` in `cmd/outpost/node_speccheck.go`
  now runs the program outside the lock, as `hasServerFlag` already did.
- **A tuning run that lost to a newer load put its old model back afterwards**, replacing the load that had just
  won (`tuneModel` in `cmd/outpost/node_tune.go`, found by the review of this diff). It now leaves the newer load
  alone.
- **`relockLoaded` read the loaded model's name after releasing the lock** (`cmd/outpost/node_quiet.go`).

## Found and left

- The check "is the other engine answering a request?" between llama-server and vLLM is still two steps across
  two locks. Closing it is stage D of the plan (one way to take the GPU). **Fixed since:** [node-one-way-to-the-gpu](node-one-way-to-the-gpu.md).
- A load of the running model with other settings that is refused because a request is being answered is still
  saved as the settings to load at the next start (`loadAsked`). It was so before this work for the first look at
  "busy"; the second look adds a way to reach it. **Fixed since:** [leftovers-nodes](leftovers-nodes.md).
- A load asked for while the node lends its memory to a pool is not refused on the node itself; the controller
  does not ask for one. **Stays:** the controller never asks for one.
- The tray's Unload says "nothing loaded" in the two seconds between a crash and the restart. **Stays:** two seconds of a wrong word, and the restart puts it right.
- After three failed restarts of the chat model's server, the forwarders for pooled memory stay open. **Fixed since:** [leftovers-nodes](leftovers-nodes.md).
- An image server whose wait for "ready" runs out is left running until the next load or unload. **Fixed since:** [leftovers-nodes](leftovers-nodes.md).
- An idle embedding, speech, reranking or decision server that has died still counts as running until it is asked
  for. **Fixed since:** [leftovers-nodes](leftovers-nodes.md).
- Not read closely: chat caches, MCP programs on the node, attached servers, tuning runs, the tray, install and
  hardware detection.

## Limits

As for the controller's scans: source is read without types, callbacks are not looked into, a `break` with a lock
held is not followed (one function is named in the table for that and was read by hand), and a record read under
a lock and used after it is not seen. The reader's list of quick calls is a list of names: it holds that a new
call is looked at, not that the function stays quick; a call on something that is not a plain name
(`n.pick(x).slow()`) is not looked at. The field scan sees `l.cmd` where `l` is the manager, not `n.llama.cmd`
written through the `Node` (the uses of that form today were read by hand). `TestLockOrder` knows one lock under
two names when it is taken once as `n.llama.mu` and once inside a method of the manager, so an order mistake
written in the two forms is missed. A pass is not proof.

## Next

Nothing: stages B to E are built. [One owner type for a started program](node-one-child-type.md), [the chat model's
state in one place](node-chat-model-state.md), [one way to take the graphics card](node-one-way-to-the-gpu.md) and [the
`Node` struct in groups](node-smaller-struct.md).
