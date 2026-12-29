---
title: Task faults from a read of the code
status: Built (this PR); untested with real local models and on the real cluster
size: S
manual: Each fault has a unit test in cmd/outpost/tasks_faults_test.go; they need a failing model, a lost node or a spending cap to show.
---
- A fix asked for in one request (no tools) no longer replaces a file the model was not shown because it was too large. It is logged and left alone.
- Undoing the request a plan ran in puts its subtasks back to not done, so a later Redo or Retry writes the others again too.
- A rewind to a request that stopped or failed counts only what that request wrote as done, not every file that exists.
- Node losses during tests are counted per test run, and tests that already failed stay "failing" when a later run cannot start.
- Time paused at a spending cap is not part of an agent's 20 minutes.
- An agent's file read does not skip the rest of a line cut in the middle, and old write calls are shortened when the model's window fills.
