---
title: Faster dev and release builds
status: Built (this PR); not yet seen on GitHub
size: S
manual: GitHub workflows; no lab check or e2e script can run them
---
`build-branch.yml` and `build.yml` ran all Go tests in one process: `cmd/outpost` alone took about 1120 s of Go's 1200 s
limit on 2026-12-29, and a dev build took 25 minutes. Both now run `testing/run_all.sh test`, which splits that package
over several processes. The same tests still run before anything is published. The plain one-process run, which also
finds tests that fail only after another one, moved to the nightly run on dev (`e2e.yml`).

Also fixed here, found by these checks: a nightly backup that failed its check twice within one second deleted the failed copy it had just kept (`backup.go`).
