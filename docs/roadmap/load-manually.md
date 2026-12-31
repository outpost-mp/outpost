---
title: Only load manually
status: Built (this PR); untested on the real cluster
size: M
release: 1.0
manual: Covered by unit tests (model_manual_test.go); on the cluster, load an abliterated model by hand and send a message on Auto
---
The owner asked that abliterated models are never loaded by Outpost itself, only by a person. Each chat model has **Only load manually** in its row's menu in the library (`POST /api/models/{name}/manual`, admins only), saved as `ModelRec.LoadManually`; without a choice it goes by the name: abliterated, obliterated, uncensored or heretic in the model's name, label, repository, file or address (`manualWords` in `model_manual.go`).

- Loading: `manualOnlyLocked` is asked by `rankBestFit` (Pick best, a task's models), `planOnNodeFilter` (chats on Auto, ready roles and their fallbacks), `planNamedModelLocked` (a request that names it gets a 404 with the reason) and `planCopyLocked`. `runChatLoad` and `loadForTask` ask again.
- Choosing: while it is loaded, Auto passes over it for chats, tasks (workers, reviewers, planner), research, 3D models and the APIs' `auto` (`autoWant`, `autoNodes`). It answers when the model or its node is picked. A task whose planner a person picked may use that node for all its work (`Task.AutoPlanner`, `namedWorkers`); a task whose planner Auto chose moves to another node when such a model is loaded on it.
- Not affected: a person's Load, "load X", Undo; a restarted node, a loan that ends and a pool that forms again put back what was there.

Untested: the real cluster, real models, Windows and macOS.
