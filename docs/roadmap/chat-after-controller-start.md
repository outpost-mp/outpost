---
title: A chat right after a controller start waits for its nodes
status: Built (this PR); untested on the real cluster
size: S
manual: Restart the controller and send a chat at once. `testing/e2e/crash.py` can meet it by chance; unit test `TestChatWaitsForNodesAfterAControllerStart`
---
In the first second after a controller start, before the nodes had connected again, a chat was refused at once with "no node
has a model ready". A node that is to load a model and has not been heard from yet now counts as coming back for the first 20
seconds after the start (a node tries again at least every 15 seconds), also between its connection and its first report. With
nodes that are really switched off a chat waits for those 20 seconds at most. `modelComingBackLocked` and
`nodeMayBecomeReady` in `chat.go`. Checked with three nodes and stand-in model servers: 3 of 3 chats sent right after a
restart were refused before and answered after.

A review after the merge found two small faults in this, repaired in a second PR: a sleeping node was woken up to 20 seconds
late, and a request that names a model on the outside APIs failed when the node with that model was switched off, though
another node could load it. Such a request now waits those 20 seconds at most and then has the model loaded on another node. A node that fell
asleep before the controller restarted is now woken for such a request too, instead of loading the model elsewhere.

Also: on a phone, editing a fact under Settings, Memory made the page wider than the screen when a project's name was long.

Both are older faults, found by the drills and the web robot on 2026-12-25.

**Untested:** the real cluster, a real phone.
