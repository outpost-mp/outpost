---
title: Staticcheck in CI
status: Built (this PR); informational until its first GitHub runs are read
size: S
manual: A CI job, nothing for the lab to check
---
Fable review job J-8. A `staticcheck` job in `.github/workflows/ci.yml` runs staticcheck v0.8.2 with `-checks "SA*,-SA1019"` over `cmd`, `internal` and `transfer`. It is `continue-on-error` at first, like `vulncheck`, because it was never run in CI: read its log on this PR, then remove that line so a finding blocks a pull request. Two findings from the review are fixed here (a dead assignment in `trustedproxy.go`; the freeze watchdog's deliberate empty lock now carries a staticcheck `lint:ignore`). Untested: the job itself (staticcheck could not be run from the build box).
