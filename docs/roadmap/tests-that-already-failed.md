---
title: Ignore tests that already failed before the task
status: Built (this PR); untested on the real cluster, with a real model and on Windows
size: S
manual: Covered by Go tests with a stand-in test node (cmd/outpost/tasks_before_test.go); no lab check or browser script
---
When a task's tests fail, the same command runs once on the files as they were before the task (its kept copies of rounds
1 and later undone), before the first fix round. A test that failed there with the same message is not the task's own:
fix rounds and further tries are told to leave it alone, and when nothing else fails the tests count as passed
(`tasks_before.go`). The result, the hand-off file and the pull request text name those tests. A request to fix something
gets one fix round to look before they are set aside; a request about failing tests or one that names a test counts them
all. Anything that cannot be read test by test (go test, pytest, unittest, jest, cargo test) counts as the task's.
