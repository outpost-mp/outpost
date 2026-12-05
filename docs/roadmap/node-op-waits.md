---
title: Waits for a node's operation survive another operation on the same node
status: Built (this PR); untested on the real cluster
size: S
manual: Needs two operations at once on one node (a model copy and an image-model download); the unit tests record statuses directly.
---
Finding CP-10 of the 2026-12-05 concurrency review. The controller kept only the newest status per node, so when two operations ran on one node (a model copy and an image-model download, a copy and a remove) the second one's status could replace the first one's "done" or "failed" before its waiter polled; the waiter then waited up to 24 hours and the node stayed "already setting up a model". The controller now also remembers the last final status (done, ready, failed) of each operation and target per node (`opFinal`), and waits read it through `opResultLocked`. A new run of the same operation clears its old result, and removing a node drops its entries. A copy's list of bad source nodes is read from the same place.

Untested: the real cluster with two operations on one node; removal of a node clearing its entries has no unit test.
