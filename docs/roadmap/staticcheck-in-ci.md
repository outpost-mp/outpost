---
title: Staticcheck in CI
status: Built (this PR); blocks pull requests
size: S
manual: A CI job, nothing for the lab to check
---
Fable review job J-8. A `staticcheck` job in `.github/workflows/ci.yml` runs staticcheck v0.8.2 with `-checks "SA*,-SA1019"` over `cmd`, `internal` and `transfer`. A finding fails the job (the first run on GitHub found only two in test files, fixed here: an unused assignment in `chat_versions_test.go` and the deliberate empty lock in `lockfix_test.go`, now a `lint:ignore`). Two earlier findings from the review are fixed too (`trustedproxy.go`, `watchdog.go`). Untested: it could not be run from the build box; GitHub's run is the proof.
