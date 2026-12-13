---
title: Nightly promotion picks the newest ready dev commit
status: Built (this PR); runs on GitHub only, takes effect once promote.yml itself reaches main
size: S
release: 1.0
manual: Workflow-only change; the nightly Promote run is the test (its summary names the commit it picked and why newer ones waited). The selection was exercised locally against a scratch repository with a stubbed gh
---
(2026-12-13, Mark's decision) The nightly promotion skipped three nights running because it only looked at dev's newest commit, and dev is rarely quiet: each push cancels the CI run before it, so that commit's CI was usually unfinished, cancelled or too young. `.github/workflows/promote.yml` now walks back along dev (first parent, newest 100 commits) and fast-forwards `main` to the newest commit that is ready: its newest `ci.yml` run finished with `check`, `race` and `staticcheck` passed, CI on it first started at least `min_age_hours` (3) ago, no commit up to it was reverted by a later dev commit ("This reverts commit ..."), and, as before, it passes the `.github/` rule (a change there waits for `allow_sensitive`; with it held, the newest older commit still goes through) and the lab gate when `OUTPOST_REQUIRE_LAB` is on. The run summary says which commit was promoted and how many newer ones wait. Safety checks kept: fast-forward only, the soak, required CI jobs, the `.github/` hold and the release-build start check.
