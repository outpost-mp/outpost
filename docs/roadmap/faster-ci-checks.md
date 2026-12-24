---
title: Faster GitHub checks
status: Built (this PR)
size: S
manual: CI workflow and test scripts; checked by the CI runs themselves.
---
The `race` check took 16 to 24 minutes and `check` 9 to 11, nearly all of it `cmd/outpost`, whose 2,300 tests ran one after another in one process on a four-core machine. `testing/split_test.sh` now deals them out to one process per core, from the compiled test binary's own list, and fails if any test did not start. In CI the race tests are also shared between three machines (`race-part` in `ci.yml`); a small job still called `race` gives the one answer the nightly promotion looks for. A few tests were most of the work: the check that documented environment variables exist searched all the code once per name (279 s under the race detector, now 6 s), and sign-in tests hashed hundreds of passwords at full strength (`TestMain` uses fewer rounds; `TestPasswordRoundsInTheRealProgram` checks the program's own number). No test was removed or skipped. Running on busier processors showed faults in a few tests, which are fixed: `TestBigMessageOnASlowLink` (its slow link stood still for a second at a time), `TestPicturesTakeTurns` (removed its folder while a record was still being written), `TestModelsGoOnAfterAnOutage` (a data race in the test) and the chat tests of `newChatRig` (the spending record was first written while the folder was removed). The dev build (`build-branch.yml`) and the release build (`build.yml`) still run all tests in order in one process, so a test that only fails after another one is still found before a promotion.

Not done: keeping Go's build cache between runs (it saves about 20 seconds a job, and the caches would be large).
