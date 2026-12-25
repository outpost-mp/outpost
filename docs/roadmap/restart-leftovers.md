---
title: Nothing stays marked as under way after a restart or a Stop
status: Built (this PR); untested on the real cluster
size: S
manual: Needs a controller killed at the right moment; unit tests save each state as a kill would leave it and load it again (`restart_leftovers_test.go`).
---
A read of everything the controller saves found four things that a restart, or a plain Stop, left marked as under way for good:

- **A research card in a project conversation** saved as "planning", "lanes" or "writing" showed as live for ever, with a Stop button that
  stopped nothing. `loadChats` now marks it stopped, as the older project chat file already did (`stopCutOffResearch`, `chat.go`).
- **Subtasks of a task that was stopped or had failed** stayed "running", "written" or "reviewing": a spinner on a stopped task, no Redo
  button, and worse, a later Retry passed them over (a run only takes pending subtasks), so a task could end "done" with a subtask never
  written. This happened after a plain Stop too, without any restart. They are settled when a run ends with the task stopped, at start-up,
  and before a new run looks for work (`settleSubtasksLocked`, `tasks_rerun.go`): being written goes back to pending, written and waiting
  for its review counts as done.
- **A task's own models** stayed on the nodes with the card saying "loaded" when the controller ended while they were being put back, or
  when an interrupted task was stopped by hand. They are now put back after the restart, once each node has reported
  (`restoreSwapsAfterRestart`, `tasks_models.go`), and by Stop on a task with no live run. A load that was under way is marked failed.
- **A git lock file** (`index.lock` and its kin) left in a project's repository by a git command that was killed made every later commit
  fail with "index.lock: File exists", so nothing was committed or pushed again. They are removed at start-up, before any git command of
  the new run (`dropGitLocks`, `projects_git.go`).

Found and left: a plan's rename that was cut between writing the new file and removing the old one fails every retry with "already exists"
(a window of milliseconds); a model adopted from the controller's disk whose file changed size meanwhile stays "checking files"; reports
from threads to the project chat held in memory for up to 10 minutes are lost; a scheduled run is lost if the controller ends between
saving its next time and making the task; a part file of a scheduled backup stays in the backup folder.
