---
title: A restart of the controller no longer loses the model a node is still loading
status: Built (this PR); untested on the real cluster
size: S
manual: Press Load on a node that is answering a long request, restart the controller, then start a task that picks a model for that node. Unit test in `load_due_test.go`
---
A node that was told to load goes on by itself when the controller stops, but it can wait minutes for an answer it is
writing, or check a big file, and reports the model from before until it starts. The new controller took that node for
free. A task could borrow it and put the earlier model back afterwards, in place of the one the person asked for. Found
by the random cluster drill.

The node already names its loads under way as it connects (`Hello.Ops`). The controller now reads that
(`noteLoadingLocked` in `load_due.go`): until the load ends, Outpost does not change that node's model by itself, and a
task that borrows it anyway gives it the asked-for model back. No change to the protocol or to nodes.

**Untested:** the real cluster, Windows, macOS.
