---
title: A node that restarts just as it is sent a request
status: Built (this PR); untested on the real cluster
size: S
manual: None; the moment is too short to hit by hand. A unit test replays it (`link_third_read_test.go`)
---
A test that failed now and then on busy machines showed a gap in the controller. It sends a node a request (load a model,
copy it, install llama.cpp) and then waits for the result, and it notices when the node restarts meanwhile. The wait
remembered the node's run only when it began, after the request was sent. When the node was back from a restart by then, the
controller took the new run for the one it had asked, and waited until the time limit.

**What it does now** (`link.go`). The run of the node's program and the connection are noted together with the operation,
before the request is sent, and the wait compares with those. When the new run does the same operation by itself (it loads
its model again after a restart), the wait goes on with that one.

The test of a download that stalls no longer expects that a slow machine read all of the first half before the connection
was dropped: it goes silent again until the half is in the file, and then checks that the download goes on exactly there.
