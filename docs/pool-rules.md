# The rules of a pool

For people who change the pooling code. What pooling is and how to use it is in [cluster.md](cluster.md).

A pool is one main node that runs a model and helpers that lend it memory. Five fixes in a row each mended one more
order of events in which a pool was loaded when it should have been left alone, or the other way round. This page lists
what can happen to a pool and what must hold whatever the order. `cmd/outpost/pool_rules.go` holds the rules as code, and
`TestPoolOrders` (`cmd/outpost/pool_orders_test.go`) plays random orders of the events against them.

## What the controller knows about a pool

| Kept | Where | Meaning |
| --- | --- | --- |
| `Pool`, `LoadPrefs` | node record, saved | The helpers and the model: what a person asked for |
| `PoolDue` | node record, saved | The pool is being set up, or was, and has not been loaded since |
| `PoolGave` | node record, saved | Its last try failed, and with which versions, builds, settings and runs of its nodes |
| `PoolBuild` | node record, saved | The llama.cpp build it last passed its test on |
| `poolStale` | memory | A node of it came back with nothing of the pool left: load it now |
| `poolFails`, `poolNext` | memory | How often it failed in a row, and until when it is left alone |
| `pipelines[main]` | memory | A setup that runs now: a person's (`byHand`) or the pool keeper's (`auto`) |

A pool begins in one place (`poolBeginsLocked`, a person's Load) and ends in one place (`poolEndsLocked`: Unload, pooling
switched off, the model deleted from the main node, the last helper removed from the cluster, a model server that the
node's owner attached). Ending a pool clears every note above, so that no note is read as the next pool's.

## The states of a pool

1. **Being set up.** Helpers start lending, then the main node loads. A model without helpers that answers on the
   main node goes on taking questions until the node stops it, whoever started the setup (`setupTakesModelLocked`). A
   node begins a load only when it answers nothing; a person's Load that finds no such moment is sent again, for up
   to ten minutes, with new questions kept away (`loadPastAnswers`), because a person's action wins. A person's setup refuses a second Load on the same
   node; the pool keeper's own setup gives way to a person at once (`setupHoldsLocked`).
2. **Answers.** The main node reports the model, and says that it runs with helpers (`Heartbeat.LoadedPooled`; a node too
   old to say so is believed by the model's name).
3. **Failed, nothing runs.** Tried again after 90 seconds, then after twice as long each time, up to an hour.
4. **Failed, another model answers in its place.** The node went back to what it ran before, or loaded it by itself
   after a restart. That model stays. The pool is tried once when something changed that was not tried yet. One exception: a pool that
   failed because the main node did not reach a helper (`poolGave.Unreached`) is tried in its turn, as in state 3,
   because a node that looks for its helpers first loses nothing by a try that fails the same way.
5. **Waiting for a person.** Something only a person can solve (a node too old to pool, another copy of the file): said
   once, not tried.

The pool keeper looks at every pool each 15 seconds. What it does at one look is decided by `poolLook.step()` from facts
alone, in this order: a pool that answers is left alone unless one of its nodes came back without its part; a node that
is just back says first what it loads by itself; a model that answers in a failed pool's place is not taken down unless
something changed; no try without every helper online; the wait after a failure; what only a person can solve.

## What can happen

| Event | What it means for the pool |
| --- | --- |
| A person loads, with or without helpers | The earlier pool ends, its notes go, helpers that are no longer used are freed. A pool keeper's try on that node is cancelled first |
| A person unloads the main node | The pool ends |
| A person deletes the pool's model from the main node while it is not loaded | The pool ends, and nothing copies the model back |
| Pooling is switched off | Every pool ends |
| A node is removed from the cluster | A helper: the pool goes on without it, or ends when it was the last. The main node: the helpers are freed |
| A helper's program restarts (also an update, a rollback, a reboot) | It stopped lending, so the main node's model ended: the pool is loaded again when everyone is online |
| The main node's program restarts | It comes back without the pool (a pool's tokens are never saved on a node): loaded again. If it loads another model by itself, state 4 |
| A helper's connection to the controller drops and comes back, its program ran on | **Nothing** for a pool that is whole: the main node talks to the helper directly, and says so if the helper really is gone. A pool whose last try failed is tried at once |
| The main node's connection drops and comes back with the model | Nothing |
| The controller restarts | Nothing for a pool that was whole. A pool that was not whole when it stopped (`PoolDue`) is loaded again, because the new controller cannot know how far it came. The pool keeper takes that note away once it sees the pool answer with every helper online |
| A helper cannot be reached (a firewall) | New nodes notice before they stop the running model, so the model stays. The pool counts as failed, and is tried in its turn until the way is open |
| The load fails late | The main node has already stopped its model. The controller asks it to load the earlier one again (`model.back`), after a person's Load too |
| A new Outpost version, llama.cpp build or node setting | For state 4: one try. During an update of the nodes: not before the update has ended |

## What must always hold

1. **A person's action wins.** A Load is never refused because of a setup that no person started. What a person asked
   for last stays in the record until a person changes it.
2. **A model that answers is not taken down while nothing changed.** Not by a retry, not by a restart of the controller,
   not by a connection that dropped for a moment.
3. **A node is not left without the model it ran before.** When a pool was tried in its place and failed, the node gets
   it back, whoever tried.
4. **A pool that keeps failing is tried seldom.** At most once in ten quiet minutes after hours of failing.
5. **A deleted model stays deleted.**
6. **No note outlives its pool**, and a node lends only to a pool that names it. A helper has no pool and no model of
   its own in the record, and belongs to one pool.
7. **A pool that answers uses all its helpers.**
8. **When nothing is wrong any more, every pool comes up by itself**, and then no more loads are sent.

## The test

`TestPoolOrders` starts a controller with its real node hub, load and unload handlers and pool keeper, and five stand-in
nodes that do what a node does with each message. It plays 15 orders of 40 events (loads, unloads, deletes, restarts,
dropped connections, version changes, firewalls, late failures, controller restarts, pooling off and on, removed nodes,
time passing), some of them begun by the book with the cases the earlier fixes were made for, and checks the rules
whenever the cluster is at rest. Nodes move between the current version and one too old for `model.back`, numbered
reports and `LoadedPooled`. A failure prints its seed and the events.

```sh
go test ./cmd/outpost -run TestPoolOrders                          # the 15 orders every run plays, about a minute
OUTPOST_POOL_ORDERS=500 go test ./cmd/outpost -run TestPoolOrders -timeout 60m
OUTPOST_POOL_SEED=1007 go test ./cmd/outpost -run TestPoolOrders   # one order again (the events repeat, their timing only roughly)
```

It does not cover llama.cpp build changes, updates of the nodes in waves, a model deleted from the library, vLLM, or
anything a real llama-server does. `sh testing/e2e/realpool.sh` runs a small pool with real llama.cpp.

After changing pool code, put an old fault back on purpose and see that the test fails (for example make
`setupHoldsLocked` return `p != nil`, or take `loadBackAfterTry` out of the pool keeper).
