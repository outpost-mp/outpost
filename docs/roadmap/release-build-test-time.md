---
title: Release builds have room for the slow test run
status: Built (this PR)
size: S
manual: A GitHub workflow limit; no lab check or e2e script can run it
---
`build-branch.yml` and `build.yml` run all Go tests in one process. `cmd/outpost` took about 1120 s of the 1200 s Go test limit
on 2026-12-29, so both now allow 35 minutes (and the branch build job 55). The builds are not made faster by this.
