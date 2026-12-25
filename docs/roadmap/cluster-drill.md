---
title: Random cluster actions until something breaks
status: Built (this PR); the drill runs on the build machine only, the fixes are untested on the real cluster
size: M
e2e: drill.py
---
Earlier drills each tested one kind of trouble (crashes, bad networks, wrong clocks). The faults they miss come from features meeting each other, so `testing/cluster_drill.py` plays long random lists of whole-cluster actions on a real controller and three real nodes on one machine (stub Claude, stand-in llama-server): loads and unloads, chats, API requests, tasks with models of their own, projects, pauses, node restarts and kills, removed and re-added nodes, controller restarts. At every rest it checks rules that must always hold: what the controller says is loaded is what runs, nothing stays busy without work behind it, deleted things do no more work, a person's model stays, every request has an answer or a clear error, and no slot, line place, job or loan is left behind. A run is repeatable from its seed, a failed run is saved, played again with `--replay` and cut down to a short list with `--shrink`. The inside counts come from `GET /api/debug/drill` (`cmd/outpost/drill_e2e.go`), which exists only in test builds. Nightly: `testing/e2e/drill.py`, two lists of 60 actions with new seeds every night. How to run it: `testing/README.md`, *Random cluster actions*.

**Faults it found, fixed here:**
- **A task whose planner node was removed.** A task keeps the node that planned it. After that node was removed from the cluster, a message to the task left it on "planning" for ten minutes, waiting for a node that could not come back, and then failed with "node is offline". The node Auto would pick now takes over (the log says so), and with no node ready the task fails at once with the reason (`plannerNode` in `tasks_calls.go`).
- **A planner node that came back without its model.** A task waited for its planner's node after a controller restart; somebody had unloaded that node's model meanwhile, and the task stayed on "planning" for ten minutes and then said "node is offline". The wait now ends as soon as the node is connected, has reported, and has no model loaded or on its way, and the task says "has no model loaded: load one on the Nodes page" (`nothingComing` in `tasks_fix.go`). The same holds when the node is removed in the middle of a planning call or a fix round.
- **A button pressed while a node is leaving.** For a moment after a node's connection breaks, the controller still has it on record; Pause, Unload and the like then answered "failed to write msg: use of closed network connection". The answer now says the connection was lost and to try again once the node is connected (`nodeConn.send`).

**Found and left:**
- A load a person asks for while the node answers a request is refused by the node ("the model is answering a request"), after the controller has already saved it as the node's load settings. When the node was on loan to a task, the loan note goes with the old settings, so the task's model stays loaded and the node's earlier model is not put back. The person is told the load failed (node card, History); the node just keeps a model nobody chose until the next load.
- An interrupted task planned by a node resumes by itself only when that same node is back with a model, and says so after ten minutes; a task kept from resuming by safe mode waits for Resume without a time limit, and its nodes stay on loan meanwhile.

- A job whose message could not be written to the node returns the bare write error to its caller, not the `send_failed` error it stores on the job, so a planner call at that moment fails the task instead of waiting for the node (`dispatchJob`; found by the diff review, older than this work).
- When a task's planner is replaced, the prompt of that one call was sized for the removed node's context (the default), so a replacement with a smaller context can get a prompt that is cut; later calls are sized right.

**Not covered:** pooling, updates and rollbacks, several accounts, pictures, 3D, vLLM and attached servers, real models, Windows and macOS nodes, the real cluster.

**Rerun on 2026-12-25**, after the controller's and the nodes' code was simplified: 1,800 actions over nine plays (three with the race detector). The one alarm was the drill's own: a message that starts a task has no answer below it, because the task's card is the answer. The check knows that now.
