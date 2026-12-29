---
title: Spare best-of-N copies come from nodes that can win
status: Built (this PR); untested on the real cluster
size: S
manual: Unit tests cover the choices with stub nodes; whether it saves time shows only in task logs from a real cluster
---
A spare copy of a hard subtask is no longer written by a model two size classes below the main writer's, nor by a node whose copies were picked at most once in the last 8 to 12 comparisons with its current model. A node that sits out is tried again after 10 missed chances. Only a judge's pick or the syntax check counts, not the fallback to the strongest node, and a copy stopped for being too slow counts as not picked (`cmd/outpost/copy_record.go`). The judge is now a free node that wrote none of the versions when one at least as strong as the writers and not much slower is free (`pickJudge` in `cmd/outpost/bestofn.go`). The judge already sees the versions by letter only, without node names. No new setting. From 34 judged steps on the real cluster, where some nodes' copies won 0 to 2 times in 8 to 27.
