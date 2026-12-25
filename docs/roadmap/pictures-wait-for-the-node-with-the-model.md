---
title: A picture waits for the node that has its model
status: Built (this PR); untested on the real cluster
size: S
manual: Ask for pictures while the node with the picture model answers a chat; unit tests replay it (`gen_wait_test.go`)
---
Seen on a real cluster: the node with the picture model and the graphics card was busy for less than a minute. The pictures
went at once to three nodes without the model. Each downloaded gigabytes, unloaded its chat model and then took minutes
for what the first node does in seconds. On one of them the picture program crashed while it loaded the model.

**What it does now.**

- A picture waits for a busy node that has the model when the free nodes would do much worse: they have to download the
  model, or they have it and must use their processor while the busy one has a graphics card for it (`gen_wait.go`).
- It waits for at most 5 minutes. The time starts again with each picture that the busy node begins, so a long queue that
  moves on stays there. After that the picture goes to the best free node, as before.
- It does not wait for a node on which a game runs, one that lends its memory to a pool, or a paused one: that can take hours.
- When sd-server crashes on a node, the node says so, and the controller sends it no more pictures of that model, like a
  node on which the program does not start (`gen_norun.go`). The mark ends with another build, a restart or update of
  Outpost on that node, or after a day.
- A node that has made pictures of that model is ruled out only when the program crashes for two requests in a row, and
  for an hour: one crash can be an accident, or the fault of that one request.
- Memory that ran out is not taken for a crash.

**Found and left.** A node that is offline for a moment (a restart or an update) is not waited for. The crash is only
recognised when the node has this version, too.
