---
title: Tests that fail at random
status: Built (this PR)
size: S
manual: None; a change to the tests. The nightly run repeats the check (`testing/late_writes.sh`)
---
Several checks a day on GitHub failed on a test that had nothing to do with the change, which held up merges and the
nightly release. The most common reason was one line of the app: a task's log lines are saved a quarter of a second later, in
one go, and about 45 tests had ended by then. The save sometimes landed in the test's folder just as it was removed.

In tests that save is now made at once, as the node list and the node history already were. The same line changes the app in
one way: a log line written while the controller shuts down is saved at once too, since the later save might never come.

`sh testing/run_all.sh late` finds every test whose work outlives it, by waiting a moment before each test's folder is
removed; it runs nightly with `perf`. The rules for new tests are in `testing/README.md`, "Tests that fail at random".

Two more, found the same day: `TestSpareCopiesThatDoNotFinish` now waits for the spare copies a stopped task leaves behind, and
`TestReadProcStats` opens 100 files instead of one, since an earlier test's leftovers may close a file between its two counts.
