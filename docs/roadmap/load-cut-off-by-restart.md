---
title: Say when a restart of the controller cut off a model load
status: Built (this PR); untested on the real cluster
size: S
manual: Press Load for a model the node does not have, restart the controller while it copies. `testing/cluster_drill.py` plays it (rule `own-model`, seed 9005); unit tests in `load_due_test.go`
---
Loading a model on a node is a chain of steps in the controller: llama.cpp, the files, then the load itself. When the
controller stopped or was killed on the way, the load was gone without a word: the node finished the download it had begun
and loaded nothing. Older than December's work; found by the random cluster drill.

The controller now saves which load a person asked for (`load_due` in `nodes.json`) until the node was told to load
or the load ended. When one is left at the next start, the node's card, its History and the "model failed" notification say
that the controller stopped while it was setting up the model, and to load it again. Files that are already there are kept.
A node that had been told loads the model without the controller, as before. `lostLoads` in `load_due.go`, `endPipeline`,
`loanSent`.

It does not load again by itself: a load that brought the controller down would do so again. Pools are not concerned: the pool
keeper starts them again. Loads that Outpost started by itself (for a chat, a task or Pick best) are not noted either; whoever
waits for them asks again.

**Untested:** the real cluster, Windows, macOS.
