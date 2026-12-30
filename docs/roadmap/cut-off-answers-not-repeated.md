---
title: A cut-off answer is not tried the same way again
status: Built (this PR); unit tests only, not tried with a real model or on the real cluster
size: S
manual: A model that hits its length limit on purpose is not in the lab rows; covered by unit tests with a stand-in model
---
From the cluster tests of build 786 (hard-js-sheet): one subtask was cut off at 4,096 tokens three times on the same node,
about 31 minutes, before the planner wrote it. An existing file is changed with edit blocks, and that path never got more
room, and the model was not even told that it had been cut off.

Now (`generateSubtask`, tasks_dispatch.go): the retry says the answer was too long. Edits that are cut off again get twice the
room (at most half the context), if the answer had an edit block in it and the node can write that much in time. When a second
cut leaves nothing to change, a stronger ready model takes over, else a local planner writes the files without a third try. A
paid planner still writes them only after three tries; the third runs at a higher temperature.

Left: the agent's 4,096-token step limit (fix-round-limits) and a local plan that is cut off (asked for fewer subtasks, same
room) are unchanged.
