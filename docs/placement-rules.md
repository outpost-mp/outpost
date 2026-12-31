# The rules for choosing a node and changing its model

For people who change the code that picks a node for a request, or loads, keeps and unloads models. How to use models
is in [models.md](models.md); the rules of a memory pool are in [pool-rules.md](pool-rules.md).

Chats, project tasks, pictures, embeddings and requests on the outside APIs share one set of nodes. Each of them grew
its own copy of "may I change this node's model now", and each copy left something out. This page lists who may change
a node's model, what can happen meanwhile, and what must hold whatever the order. `cmd/outpost/place_rules.go` holds
the rules as code, and `TestPlaceOrders` (`cmd/outpost/place_orders_test.go`) plays random orders of the events
against them.

## Who changes a node's model

| Who | Where in the code | May replace a model | The node's own model comes back |
| --- | --- | --- | --- |
| A person: Load, Unload, Pick best for the whole cluster, Undo, "load X" typed in a chat | `handleLoadModel`, `handleUnloadModel`, `place_all.go`, `handlePlacementUndo`, `cluster_tools.go` | Yes, also one that is answering | It is the node's own model from then on |
| A role that is kept ready | `fillLineup`, `planEmptyNode` | No: only a node that runs nothing | Nothing to bring back |
| A chat on Auto that needs another kind of model | `chatSwitch`, `planChatLoadFor` | One that nobody is using | Yes |
| A request on an outside API that names a model no node has | `ensureModelReady`, `planNamedModelLocked` | One that nobody is using | Yes |
| A second copy of a model whose nodes are all busy | `startCopy`, `planCopyLocked` | Only one that was stopped for idleness and that another node has too | Yes |
| A task that picks models | `prepareTaskModels`, `planTaskModels` | One that nobody is using | Yes, when the task has ended ([task-model-loans](roadmap/task-model-loans.md)) |
| Putting a node's own model back | `loanPass` (`task_loans.go`) | The borrowed one, once it was left alone | That is what it does |
| The pool keeper | [pool-rules.md](pool-rules.md) | Its own pool only | |

Pictures and embeddings do not change a node's chat model. A picture waits for the node that has the picture model
(`gen_wait.go`), and while a node makes one it gets no chat model and no questions.

A model that is set to **Only load manually** (`model_manual.go`; on by default for abliterated and uncensored ones) is only
ever loaded by the first row. The planners of the other rows ask `manualOnlyLocked`, and `runChatLoad` and `loadForTask`
ask once more before a load begins. While such a model is loaded, whatever picks a node for Auto passes over it:
use `autoNodes` or `autoWant` there, never `workerNodes` alone. Putting back what a person had loaded is not a choice and
does not ask.

## What the controller knows about a node

One function reads it all at one moment: `nodeLookLocked` gives a `nodeLook`, and every automatic planner asks that
instead of its own list.

| `nodeLook` says | Meaning | From |
| --- | --- | --- |
| `never()` | Outpost does not change this node's model by itself as it is set up: offline, Model control on Manual, a model server of its owner's or vLLM, part of a memory pool | the node's settings |
| `wait()` | Not at this moment: paused (by a person, or a laptop on battery or too hot), its card with a game, outside its working hours, a model being set up, a load planned, its own model on the way back, a setup that ended after its last report (it still names the model from before), a call that holds a slot there, a picture, a speed test, a call just failed, restarting, just connected and still loading its own model | the node's reports, the controller's notes |
| `soft()` | It may be about to answer, or has only just stopped (the node's own word, up to 10 seconds old; a person is typing in a chat). Only a second copy stays away for that |  the node's reports |
| `mayLose(use, elsewhere)` | Whether this use may take the model the node runs | the table above |

What is kept:

| Kept | Where | Meaning |
| --- | --- | --- |
| `LoadPrefs` | node record, saved | The model the node was last told to load, and how |
| `LoadPrefs.Loan` | node record, saved | The model is borrowed: for which task, or for a request (`Task` empty), and what the node ran before (`Prev`) |
| `reserved` | memory | Calls that hold a slot on the node |
| `placing`, `apiLoads` | memory | An automatic load that is planned for the node and has not begun |
| `pipelines[node]` | memory | A model is being set up there. `byHand`: a person's; `gives`: an automatic one, which gives way to a person; `auto`: the pool keeper's |
| `hand` | memory | How often a person changed the node's model. An automatic load that was planned before the last change gives up |
| `line` | memory | Everything that waits for a slot, in turns per person (`fairline.go`) |

## What can happen

| Event | What it means |
| --- | --- |
| A person loads or unloads | It is done, also when a load that no person started is under way there: that one is cancelled, or gives up when its turn comes. A loan ends: the node is the person's again |
| A request names a model that a node has | It waits in line for that node. After 15 seconds of all its nodes being busy, an idle node may load a second copy |
| A request names a model that no node has | The best node that may change loads it: one without a model first. The model it replaces is noted and comes back after 30 quiet minutes |
| A chat on Auto needs another kind of model | The same, with the role's model and then its fallbacks |
| A chat is set to one node | It waits in line for that node, and says why at once when the node is offline, paused or without a model. Nothing is loaded for it |
| A task picks models | Each node it changes is on loan to it until it ends, then gets its own model back after 10 quiet minutes |
| A request borrows a node that a task holds | The request's loan takes over the task's: the node still goes back to what it ran before either |
| A node is paused, on battery, too hot, gives its card to a game, or is outside its hours | It gets no new questions and no model. What it runs stays. A borrowed model waits there until the node works again |
| A node sleeps | It keeps its model for when it wakes. A request for that model wakes it. A node is not let to sleep while a load is planned for it |
| A node's program restarts (also an update, in waves) | It loads the model it ran last by itself. Until it has said so (2 minutes at most) it is not given another one. Questions it was answering are lost and their requests are told so; a chat asks another node |
| The connection to a node drops for a moment | Its questions go on. Nothing is loaded |
| The controller restarts | Slots, the line and planned loads are gone with the requests that held them. Loans are on disk and are seen to again after the quiet time. A person's load that was cut off is reported, not done again |
| A model does not fit a node's memory | The node is never chosen for it. When it fits on none, the request is told so at once |
| A person's Load ends a load that a request started | The request is told that the node was changed by hand. Nothing is noted against the model, so the next request may load it on another node at once |
| A load fails | The request is told. A node that was borrowed for it gets its own model back from the loan check. The same model is not tried on that node first next time |

## What must always hold

1. **A person's choice wins.** A Load or Unload is never refused because of a load that no person started, and such a
   load does not replace what a person chose after it was planned. A node on Manual model control is only ever changed
   by a person. Pick best for the whole cluster, Undo and "load X" in a chat count as a person's Load. (One gap is
   left: a pooled Load is still refused while a load nobody pressed runs on one of its helpers.)
2. **Nothing takes a model that is answering**, except a person. An automatic load waits in line for the node's calls
   to end, and gives up when they do not.
3. **A node's own model comes back after borrowed use.** What a chat, a request or a task loaded over it is on loan.
   The node goes back when the task has ended and the borrowed model was left alone (10 minutes after a task, 30 after
   a chat or a request), also after a restart of the node or the controller in between.
4. **No request waits forever, and none is lost without a message.** Every wait has an end, and what ends it says why
   and whether asking again is worth it.
5. **A node that takes no work is left alone.** Paused, on battery, too hot, playing, outside its hours: no questions,
   no new model, nothing taken away.
6. **One change at a time on a node**, and a node that has just come back says first what it loads by itself.
7. **Nothing is loaded that does not fit**, and nothing is removed from a disk for a request that is not an admin's.
8. **People take turns.** One person's pile of requests does not keep another person's single one from a node.
9. **A model set to Only load manually is loaded only by a person**, and answers only when it or its node is picked by name.
10. **Nothing is left held.** With no request running, no slot is reserved, nobody stands in line and no load is noted
   as under way.

## The test

`TestPlaceOrders` starts a controller with its real node hub and five stand-in nodes (those of the pool test, which
here also answer questions). It plays 12 orders of 40 events: a person's Load and Unload, API requests by name and for
any model, chats set to one node, chats on Auto with a picture, a model too big for every node, tasks that borrow
nodes and end, nodes that stop, start, lose their connection or are paused, controller restarts, and time passing (45 minutes at
a step, with the loan check and the keeper of ready roles run after it).
Some orders begin by the book with cases that random events reach too seldom, among them the one from the real
cluster: a node's usual model asked for by name while that node runs something else. Whenever the cluster is at rest it
checks the rules: no model was replaced while it answered unless a person did it, no node got two questions for one
slot, no paused node got a question, the Manual node got no load a person did not ask for, every request ended with an
answer or a reason, nothing is left held, and every node runs the model a person chose for it. At the end, with
everything in order, each model is asked for once and must answer.

```sh
go test ./cmd/outpost -run TestPlaceOrders                          # the 12 orders every run plays, about 40 seconds
OUTPOST_PLACE_ORDERS=300 go test ./cmd/outpost -run TestPlaceOrders -timeout 60m
OUTPOST_PLACE_SEED=2003 go test ./cmd/outpost -run TestPlaceOrders  # one order again (the events repeat, their timing only roughly)
```

Three cases need two things to meet within microseconds, which random orders do about once in 200, so
`place_rules_test.go` holds them directly: no slot on a node while a load nobody pressed sets its model up, a planned
load that gives way to a person's Load or Unload, a request's load that is a loan, requests that borrow in turn, and a
node that is paused while a load waits for it.

The orders do not cover pictures, embeddings, sleeping nodes, working hours, games, downloads and removals from a
disk, the second copy of a busy model, turns between people (`fairline_test.go` does) or anything a real llama-server
does.

After changing this code, put an old fault back on purpose and see that a test fails: make `setupHoldsLocked` return
`p != nil && !p.auto`, take `borrow: true` off a plan, or take `l.paused` out of `nodeLook.wait`.
