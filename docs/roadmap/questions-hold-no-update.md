---
title: An open question no longer holds up a controller update
status: Built (this PR); untested on the real cluster
size: M
e2e: askrestart.py
---
Seen on a real cluster: all nodes were updated after a minute and a half, and the controller then waited ten more minutes for
"running tasks", because one task's agent had asked something and nobody was there. After an hour the update would have
given up, with the nodes on the new version and the controller on the old one.

**What it does now** (`agent_keep.go`). A task of which nothing runs, because its agent waits for an answer (`ask_user`) or
for a yes to a command, does not hold **Update everything** or the automatic install. Everything else holds them as before:
another subtask that is being written or reviewed, a model being loaded, a call to a model, and every transfer.

The question outlives the restart. When an agent asks, its conversation is saved in the task's folder. After the restart
the task is interrupted with the question still open, on the task page, in the project chat and in `outpost task get`. The
answer starts the task again and the agent goes on from its question: nothing it had worked out is paid for twice, the
tests are not run in between, and a command that waited for a yes runs once. Until then nothing is spent. **Resume**
without an answer brings the agent back to the same question. A fix after failing checks on the git server starts again from its watch,
as before, and goes on from the question too. Stop, a new request or running the plan again ends the question.

Plans to approve, a planner's own questions and a pause at a spending cap never held an update and already outlived a
restart.

**Left as it was.**
- A further try of a local task (`tasks_tries.go`) that waits for a yes to a command still holds the update: a restart
  puts its files back, so there is nothing to go on from.
- Another task that was queued behind the waiting one in the same project is interrupted by the restart; on a paid planner it
  needs a click on Resume.
- **Stop it now** when pausing a project still ends an open question.
