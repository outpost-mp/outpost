---
title: A new llama.cpp build that crashes on the first questions is taken back
status: Built (this PR); untested on the real cluster
size: M
manual: needs a real llama.cpp build that loads a model and crashes on a question; newbuild_test.go covers the controller side with a stand-in node.
---
Idea 1 of the 2026-12-24 look at similar projects. A node went back to its previous llama.cpp build only when a model did not load on the new one. A build that loads the model and crashes when it is asked something was started again and crashed again, at every question.

- **First question** (`cmd/outpost/newbuild.go`): when a load brought a new build to the node, the controller asks the model one short question before the load counts as done. When the model server crashes over it, the node goes back as after a failed load: previous build, model loaded again, *Update failed* notification, the newer build not tried there for an hour, and a trial of that build ends.
- **First five answers:** the build stays watched until it has answered five questions. The node's reports count crashes of the model server; one that names the model that runs there takes the node back in the same way, unless the report speaks of memory that ran out (the machine's or the GPU's), the model was unloaded, or something else is being set up there.
- **Failed loads too:** going back after a load that failed never happened on a real node: the controller waited for "llama-server exited", and a node says "llama-server stopped while loading" (found by the review of the item on pools). Both now share the words, and a server that got stuck while loading counts as well.
- If the older build cannot run the model, the node gets the newer build and the model back: it may still answer other questions.
- A model server that froze and was restarted by the node's watchdog counts as a crash. A question that fails for another reason changes nothing.
- Going back ends answers that the restarted server was writing.

**Found and left:** the watch is forgotten when the controller restarts. Pools are not covered (one build on every member; see the item on trying a build on one pool first).

Untested: a real llama.cpp build that crashes, Windows, macOS, the real cluster.
