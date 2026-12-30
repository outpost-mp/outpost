---
title: Small security and locking faults from the whole-repo read
status: Built (this PR); untested on the real cluster
size: S
manual: Each fault has a unit test that fails without its fix; none needs a running cluster.
---
Found by reading (2026-12-29), each first reproduced by a test (`cmd/outpost/review_small_sec_test.go`):
tokens from before accounts now count against the admin's limit; a link test refuses unknown nodes (404) and drops
results too old to be shown; a connector given a new address forgets the old tool list and its "Always" settings,
also when the new address cannot be asked; a node's job output is bounded in pieces and stream names, not only in
bytes of text; a time read before a long lock wait no longer counts as a clock set back; a 3D model deleted while its
render finishes leaves no folder; the page browser and the visual check read a task's plan and planner under its lock.

The visual check's read has no test of its own: reaching it needs a headless browser and a write at the same moment.
