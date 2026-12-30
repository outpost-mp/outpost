---
title: Faster Go tests on a developer machine
status: Built (this PR)
size: S
manual: A test helper and notes for people who work on Outpost; the run itself shows whether it works.
---
`testing/split_test.sh` now runs three test processes per processor on Linux (at most 16, and no more than one per GB of free memory) instead of one, because `cmd/outpost`'s tests spend most of their time waiting: a plain run of the whole package used about a tenth of one processor. On a four-processor cloud machine with 4,593 tests the script went from 7.5 minutes to 2.5 (plus about a minute when the code has to be compiled again); a plain `go test ./cmd/outpost`, which the working notes named, takes 24. `-race`, Windows and macOS keep one process per processor. Two tests that waited 20 seconds each for a model to finish answering, which it never did, no longer wait. No check was changed or removed.
