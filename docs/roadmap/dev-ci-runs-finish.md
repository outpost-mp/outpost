---
title: CI runs on dev finish instead of cancelling each other
status: Built (this PR); runs on GitHub only, takes effect once ci.yml reaches dev
size: S
manual: Workflow-only change; the Actions list of ci.yml runs on dev is the test (runs on dev end as success or failure, not cancelled, and the nightly Promote finds a ready commit)
---
(2026-12-21, Mark's decision) With a merge to dev every few minutes and a CI run taking about ten, each push cancelled the run before it (`cancel-in-progress: true` in `.github/workflows/ci.yml`): on 2026-12-21 some 25 dev runs in a row were cancelled and no dev commit had a finished run, so the nightly promotion had nothing to promote. `ci.yml` now cancels only for pull requests; on dev a run that has started always finishes. GitHub keeps at most one run waiting per group, so while dev's run is busy only the newest push waits and the ones in between are skipped (shown as cancelled before they start). Runner use stays at one dev run at a time. `promote.yml` already walks back along dev to the newest commit whose run passed, so it needs no change beyond its comments. Pull request runs still cancel on a new push.
