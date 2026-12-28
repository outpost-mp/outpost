---
title: A compile check is not reported as passing tests
status: Built (this PR); untested on the real cluster
size: S
manual: Needs a planner that fails to plan a Go project without tests; a unit test with a stub node covers it (cmd/outpost/cloud_limits_test.go).
---
When Outpost makes its own one-step plan for a Go project with no test files, the only command it has is `go vet`. The task
now says the code compiles and no tests were run, not that the tests pass, and picks the command again after each fix
round, so tests that a fix round writes are run.
