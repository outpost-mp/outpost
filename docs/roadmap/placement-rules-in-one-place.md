---
title: The rules for choosing a node and changing its model in one place, checked by random orders of events
status: Built (this PR); untested on the real cluster
size: M
manual: The random-order test is a Go test (`TestPlaceOrders` in `cmd/outpost/place_orders_test.go`). On a cluster, load another model on a node that has its usual one, ask for the usual one by name on the API (it loads on another node in place of that node's model), and leave it alone for 30 minutes (that node gets its own model back, and Recent model changes says so); press Load on a node while a chat on Auto is loading a model there (the Load goes ahead)
---
Chats, project tasks, pictures, embeddings and requests on the outside APIs share one set of nodes, and each had its
own list of "may this node's model be changed now". This item does for them what
[pool-rules-in-one-place](pool-rules-in-one-place.md) did for memory pools.

- **Written down:** [../placement-rules.md](../placement-rules.md) lists who may change a node's model, what the
  controller knows about a node, every event and the nine rules that hold whatever the order.
- **One place in code** (`cmd/outpost/place_rules.go`): `nodeLookLocked` reads everything about a node at one moment,
  and the planners of a role kept ready (`planEmptyNode`), a chat on Auto (`planChatLoadFor`), an API request by name
  (`planNamedModelLocked`) and a second copy (`idleForCopyLocked`) ask its `never()`, `wait()` and `mayLose()` instead
  of their own lists. So all of them now leave alone a node that is restarting, whose own model is on its way back,
  that runs a speed test or a picture, or whose last call just failed; before, each knew only some of these.
- **A test of random orders** (`TestPlaceOrders`): a controller with its real hub and handlers, five stand-in nodes
  that also answer questions, 12 orders of 40 events on every run and as many as wanted by hand
  (`OUTPOST_PLACE_ORDERS`). Three direct tests (`place_rules_test.go`) hold the cases whose timing random orders meet
  too seldom. Each fault below, put back on purpose, makes one of them fail.

**Faults it found, fixed here:**

- **From the real cluster:** a request that named a model loaded it on another node in place of that node's own model,
  and the node kept the stranger's model for good. Such a load is now a loan like a task's
  ([task-model-loans](task-model-loans.md), with an empty task): the node gets its own model back when the borrowed one
  was not used for 30 minutes (`borrowQuiet`), also after a restart of the node or the controller. The same holds for a
  chat on Auto and for a second copy. A person's Load or Unload ends the loan.
- A person's Load was refused with "a model is being set up" while a load that no person started (a chat on Auto, an
  API request, a task, a put-back) was under way on the node. Such loads now give way (`pipeline.gives`).
- An automatic load that was planned, and then waited for the node's calls to end, replaced a model a person loaded
  there meanwhile. It now gives up (`errChangedByHand`, counted per node in `nodeLive.hand`).
- A call could take a slot on a node in the moment a load claimed it, and the load then stopped the model under the
  call (found by the test, about once in 200 orders). `tryReserve` now gives no slot while such a load sets a model up.
- A role that is kept ready could take a node whose borrowed model had failed to start, which ended the loan: the
  node's own model was gone for good. (Possible with a task's loan before; found by the review of this change.)
- A node names its old model for some seconds after a load has ended (its reports come every 10 seconds). A request
  or a task that borrowed the node in those seconds noted the old model as what goes back, and later replaced the
  model a person had just loaded with it. (Found by the test under the race checker, where everything is slower.) No
  planner changes a node in those seconds now, and a loan notes the node's settings (`nodeLook.unsure`,
  `nodeLive.setupEnd`).
- A node that was paused while a load nobody pressed waited for its calls to end got the model all the same.
- A borrowed model whose download failed left the node's saved settings on that model until the node had 10 idle
  minutes, and a node set to several slots answered one call at a time meanwhile.
- A node could be put to sleep between a load being planned for it and the load starting.

**Untested:** the real cluster, real llama-server, nodes on older versions (nothing on the wire changed: the loan is
kept by the controller only), Windows and macOS controllers.

**Left as it is:** the test does not play pictures, embeddings, sleeping nodes, working hours, games, downloads or
turns between people; a tray Unload still looks like a crash to the controller. A pooled Load is still refused while
a load nobody pressed runs on one of its helpers. An app that uses a borrowed model at least every 30 minutes for 7
days keeps it on that node for good (the limit of every loan). A load that waits for a node does not look at its
working hours again.
