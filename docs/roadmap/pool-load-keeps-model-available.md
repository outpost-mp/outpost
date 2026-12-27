---
title: A model stays available for questions while a person loads a pool on its node
status: Built (this PR); the fault was seen on the real cluster, the fix is untested there
size: S
stages: pool
manual: With a model running on the main node and a helper's peer port blocked, press Load for a pool there, and meanwhile ask API questions that name the running model. They are answered by that node, and no other node loads the model. Go test `TestQuestionsDuringAPersonsPooledLoad`
---
The cluster check of pool-try-keeps-model-available (2026-12-27) found that it covered only the pool keeper's own tries.
During the first try, which a person starts with Load, a question for the model that still answered on the main node
made another node load that model over its own.

A person's pooled Load now follows the same rule (`setupTakesModelLocked` in `cmd/outpost/pool_serving.go`): the running
model counts until the node reports that it stopped it. Not when that model has helpers itself, because setting up the
next pool takes them away, and not on a node too old to say whether it has.

A node starts a load only at a moment when it answers nothing, and waits 20 seconds for one. With questions still going
there, there may be none, and the person's Load would fail. In that case the node gets no new questions and is told
again until its last answer has ended, for up to ten minutes (`loadPastAnswers`). Such a pause is not noted or notified
as a failed load.

**Left:** a Load without helpers takes the node out from its start, also while the model's files are still being copied
there. A pooled model that answers is not kept during the Load of another pool.

**Untested:** the real cluster with this fix, Windows and macOS nodes.
