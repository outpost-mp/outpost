---
title: Slow judges and reviewers hold up tasks less
status: Built (this PR); untested on the real cluster
size: S
manual: Unit tests cover the time limit with stub nodes; how often it bites shows only in task logs from a real cluster
---
The judge that picks between best-of-N copies gets three times as long as the primary copy took to write, and at least 3 minutes; after that the strongest node's copy is kept (`cmd/outpost/bestofn.go`). The task log now says when each copy was written, which copy was no longer waited for and which node judges, so a slow step can be traced. Peer review and judging now pick, among the free nodes at least as strong as the writer, the one measured to read prompts fastest, not the one that writes fastest (`pickReviewer` in `cmd/outpost/routing.go`). The peer review has no time limit, a busy faster node is not waited for, and the 3 minute wait for spare copies is unchanged.
