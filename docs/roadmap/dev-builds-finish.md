---
title: Dev builds finish instead of cancelling each other
status: Built (this PR); runs on GitHub only, takes effect once build-branch.yml reaches dev
size: S
manual: Workflow-only change; the Actions list of Build branch runs on dev is the test (a run that has started ends as success or failure, not cancelled)
---
(2026-12-24) The branch build takes about 11 minutes and each push to dev cancelled the one before it: 24 of the last 60 runs on dev were cancelled, and on a busy morning no commit got both green checks and a build to update a cluster with. `build-branch.yml` now lets a run that has started finish, with only the newest push waiting, the same as `ci.yml` since [dev-ci-runs-finish](dev-ci-runs-finish.md). The old setting came with the first version of the workflow, before `dev` existed, with no reason given. Not every push gets a build: the ones between a running build and the newest push are skipped. The job has a time limit of 40 minutes, so a stuck run cannot hold up the next ones for hours.
