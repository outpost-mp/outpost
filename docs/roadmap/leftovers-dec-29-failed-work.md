---
title: Small faults left open: failed work and confusing answers
status: Built (this PR); untested on the real cluster, on Windows and with a real paid planner
size: S
manual: Calls under a cap, a lost connection while a job is sent and an update that cannot start; unit tests build them (`cap_hold_test.go`, `rollout_gaps_test.go`, `placement_skip_test.go`, `tasks_gaps_test.go`).
---
From the reviews, the drills and the tests with a paid planner.

- **Spending caps and calls side by side.** A call that is under way has spent nothing yet, so parallel subtasks and tasks each saw the same room under a cap and passed it together. Each task call now holds its estimate until it is counted (`cap_hold.go`). When the room is only held, a call waits for another to end instead of pausing the task. Calls made outside tasks (chats, the project chat) hold nothing.
- **A job that could not be sent** to a node failed the task's planner call. The task now waits for the node.
- **Unload on a node with an Always ready model** was followed by the model loading again. It now stays unloaded until a person loads it there or saves the lineup, as after Undo.
- **A review whose rewrite was ignored** (much shorter than the original, or not writable) was logged as "approved by".
- **An update that could not start on one kind of system** was named only in a line the next step overwrote. The result at the end names it.
- **Linux CPU use** counted time given to virtual machines twice.
