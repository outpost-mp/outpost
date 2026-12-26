---
title: The rules of a pool in one place, checked by random orders of events
status: Built (this PR); untested on the real cluster
size: M
stages: pool
manual: The random-order test is a Go test (`TestPoolOrders` in `cmd/outpost/pool_orders_test.go`). On a cluster, with a pool answering, cut a helper's link to the controller for some seconds (the pool must not load again), then restart the helper (it must)
---
Five fixes in a row (pool-helper-must-take-part, pool-retries-give-way, pool-gives-the-model-back and two before them)
each mended one more order of events around a pool. This item looks for the cause instead: the rules were spread over
the pool keeper, the node hub and five handlers, each with its own copy of "what a pool is right now".

- **Written down:** [../pool-rules.md](../pool-rules.md) lists what the controller keeps about a pool, its states, every
  event and the eight rules that hold whatever the order.
- **One place in code** (`cmd/outpost/pool_rules.go`): what the pool keeper does at one look is one function of plain
  facts (`poolLook.step`), a pool begins and ends in one function each (`poolBeginsLocked`, `poolEndsLocked`), and what a
  node that connects again means for its pool is one function (`poolNodeBackLocked`).
- **A test of random orders** (`TestPoolOrders`): a controller with its real hub, handlers and pool keeper, five
  stand-in nodes, 15 orders of 40 events on every run and as many as wanted by hand (`OUTPOST_POOL_ORDERS`). Each of the
  earlier faults, put back on purpose, makes it fail.

**Faults it found, fixed here:**

- A helper whose connection to the controller dropped for a moment, while its program ran on, made its pool load again
  (minutes for a big model), although the main node talks to the helper directly and had lost nothing. Now nothing
  happens; a helper that really is gone is named by the main node as before. A helper too old to say which run of its
  program it is behaves as before.
- Notes of a pool outlived it after Unload, pooling switched off, a deleted model or a removed node, and were read as
  the next pool's: a failure from before, a wait until the next try, "load it again".
- A person's Load with helpers that failed late left the node without the model it ran before until the pool keeper's
  first retry, or for good while a helper was away. The controller now asks for the earlier model at once.
- A person who ran a model alone, loaded it again with helpers, and saw that fail, got the model back without helpers.
  By its name the controller took that for the pool at work: the pool was never tried again, and was loaded over the
  answering model at every restart of the controller or a helper. Nodes now say whether the loaded model uses helpers
  (`Heartbeat.LoadedPooled`, feature `hb.pooled`); a main node too old to say so is taken to run the pool, as before.

**Found and left:**

- Replacing a pool that answers by another pool that then fails loses the first one: its helpers are freed when the new
  Load is taken.
- A helper's own model is dropped when a pool claims it, also when the pool never forms.
- A failed pool with another model in its place is not tried after a fix the controller cannot see (a firewall rule),
  until something else changes or a person presses Load. (Fixed in pool-left-faults.)
- When the last helper of a pool is removed from the cluster, the main node's model ends and is not loaded alone.
- A Load without helpers that a controller restart cut off is only reported, not done again. An Unload that a node's
  crash swallowed lets the node load its model again at its next start.
- A pool whose model was deleted from the library goes on failing once an hour, with a line in the log only.
  (Fixed in pool-left-faults.)
- A helper whose machine slept or lost its network for minutes, while its program ran on, used to make the pool load
  again when it was back. Now the main node has to notice that the helper no longer answers, which may be only at the
  next question.

**Untested:** the real cluster, real llama.cpp (the stand-in nodes only imitate it), Windows and macOS nodes. The test
does not cover llama.cpp build changes, updates in waves or vLLM.
