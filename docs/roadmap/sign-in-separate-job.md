---
title: Release signing runs in its own job
status: Built (this PR); runs on GitHub only, first test is the release after the hand promotion
size: S
release: 1.0
manual: Workflow-only change; the next release on main must appear signed (SHA256SUMS.sig present, verified by a controller on Stable)
---
(2026-12-06, Mark's decision) `build.yml` is split. The `build` job runs the commit's code (tests, `build.sh`) with no
secrets and makes a draft release. The `sign` job, in the `release` environment, checks out only the signing scripts,
regenerates `SHA256SUMS` over the downloaded binaries, signs it and publishes the draft. `llama-compat.yml`'s signing jobs
use the same sparse checkout. Before this, tests and build scripts shared a job with the signing key.
Left as it was: the `build` job still holds a write token while running the commit's code, so it can create releases, but
none it makes is signed and controllers on Stable refuse unsigned ones. Untested: a real run (needs the hand promotion).
