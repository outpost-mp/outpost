---
title: Tests that fail at random, second pass
status: Built 2026-12-27
size: S
manual: It changes tests and testing scripts; the new check runs itself in every test run
---
- A test of `cmd/outpost` that leaves shared state changed now fails in every run and is named
  (`testing/state_check.sh`, added by `split_test.sh`). It found three such tests.
- Fixed: a rollback test left chat copies switched off for later tests; a hung picture server test could go on before
  the server had stopped; a graphics card test and a scheduled chain test still wrote into their folder after they ended
  (for the second, the planner now saves a task's new name for the Usage page before its run ends); the document
  readers' time limit counted waiting for the processor.
- Not explained: `TestLinkLimitHoldsThroughAnswersAndNewRounds` failed once with "directory not empty" on 2026-12-27
  and did not fail again in about a thousand runs under load.
