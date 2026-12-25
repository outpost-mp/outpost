---
title: Nothing stays marked as under way after a restart or a Stop
status: Built (this PR); untested on the real cluster
size: S
manual: Needs a controller killed at the right moment; unit tests save each state as a kill would leave it and load it again (`restart_leftovers_test.go`).
---
A read of everything the controller saves found three things that a restart, or a plain Stop, left marked as under way for good:

- **A research card in a project conversation** saved as "planning", "lanes" or "writing" showed as live for ever, with a Stop button that
  stopped nothing. `loadChats` now marks it stopped, as the older project chat file already did (`stopCutOffResearch`, `chat.go`).
- **Subtasks of a task that was stopped or had failed** stayed "running", "written" or "reviewing": a spinner on a stopped task, no Redo
  button, and worse, a later Retry passed them over (a run only takes pending subtasks), so a task could end "done" with a subtask never
  written. This happened after a plain Stop too, without any restart. They are settled when a run ends with the task stopped or failed, at start-up,
  and before a new run looks for work (`settleSubtasksLocked`, `tasks_rerun.go`): being written goes back to pending, written and waiting
  for its review counts as done.
- **A git lock file** (`index.lock` and its kin) left in a project's repository by a git command that was killed made every later commit
  fail with "index.lock: File exists", so nothing was committed or pushed again. They are removed at start-up, before any git command of
  the new run (`dropGitLocks`, `projects_git.go`), but not after an update or rollback in place, where a git command of the old
  process may still be running.

Found and left: **a task's own models** stay on the nodes, the card saying "loaded" or "loading", when the controller ends while they are
being put back, when an interrupted or queued task is stopped by hand, and when a follow-up plan is approved before they were put back. A
first fix was taken out after review: putting models back after a restart needs rules for a node that is not back yet, for two tasks that
changed the same node, and for a put-back that is weeks old. It got its own design and is built: [task-model-loans.md](task-model-loans.md). Also left: a plan's rename that was cut between writing the new file and removing the old one fails every retry with "already exists"
(a window of milliseconds); a model adopted from the controller's disk whose file changed size meanwhile stays "checking files"; reports
from threads to the project chat held in memory for up to 10 minutes are lost; a scheduled run is lost if the controller ends between
saving its next time and making the task; a part file of a scheduled backup stays in the backup folder.


**Fixed since:** the plan's rename that was cut half way ([leftovers-tasks](leftovers-tasks.md)).

**Fixed since:** the part file of a scheduled backup ([leftovers-controller](leftovers-controller.md)). **Stays:** a scheduled run lost between saving its next time and making the task, because the other order could make an unattended run twice; reports held in memory.
