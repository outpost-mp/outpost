---
title: Small faults the reviews left: tasks, task models and restarts
status: Built (this PR); untested on the real cluster and on Windows
size: S
manual: Each needs a Stop, a restart or a load at an exact moment; unit tests build those moments (`tasks_stop_wait_test.go`, `task_loans_test.go`, `restart_leftovers_test.go`).
---
December's reviews and bug hunts each wrote down faults they found and did not fix. This is the part of them about tasks; the lists they came from now say what is fixed and what stays ([bug-hunt-2026-12-25b](bug-hunt-2026-12-25b.md), [restart-leftovers](restart-leftovers.md)).

- **Try again right after Stop.** A stopped run ended without waiting for its subtasks, whose calls ended a moment later, so a run started in that moment could begin a subtask the old one still wrote to. A run now waits for its own subtasks before it counts as ended (30 seconds at most), the next run of the task waits for the one before it (45 seconds at most, and the task's log says that it waits), and an answer that arrives after Stop is not written, from a node or from the planner (`beginWork` in `tasks_dispatch.go`).
- **"Could not load" after a restart.** A task's model load that was under way when the controller ended was marked "could not load" at once, before any node had reported. It now stays "loading" until the node is back and has settled, and then shows what the node says (`settleSwapsOf` in `task_loans.go`).
- **"Loaded" that should say "left loaded".** When a person or a chat loaded a model on a node a task had changed, the node's note for the task went away as designed, but the task's card kept saying "loaded" until the controller restarted. The check that runs twice a minute now brings the cards in line (`settleCards`). Seen on the real cluster.
- **A previous model that is not ready.** A node's previous model whose download had failed was sent to the node twice a minute for up to 7 days. It is now waited for and goes back once it is ready.
- **Planning and joining in one step.** A task that works with a model an earlier task loaded puts its name on the node's note; a put-back that began between the plan and that step still took the model. Both now happen under one lock (`planTaskModels` in `tasks_models.go`).
- **A plan's rename that was cut off** between writing the new file and removing the old one failed every retry with "already exists". It is finished when the new file is this round's own and has exactly what the old one has (`halfRenamed` in `fileops.go`).
- **Git lock files on a Windows controller.** After an update or rollback there, the new process did not know that it replaced a running one and removed the lock file of a git command that the old one had started. The mark Linux and macOS set is now set on Windows too (`relaunch_windows.go`). An installed launcher from an older release sets it only once it has been replaced itself.

**Found and left:** Redo, Run the plan again and Retry change the task in the request itself, before the new run waits, so a file write that was already under way at Stop can still land after it (milliseconds). Extra best-of copies are cancelled at Stop and not waited for; they write nothing. While a run is live or paused at its spending cap, a card whose note went away changes only when that run ends. A node that never comes back leaves "loading" on the card until the 7 days are over or the node is removed.

**Untested:** Windows (the mark is two lines and is only compiled), macOS, the real cluster, the test rig (no browser script covers task models).
