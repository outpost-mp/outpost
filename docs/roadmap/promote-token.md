---
title: Nightly promotion can carry workflow changes
status: Built (this PR); runs on GitHub only; needs the `promote` environment and OUTPOST_PROMOTE_TOKEN to take effect
size: S
release: 1.0
manual: Workflow-only change; the nightly run is the test (its summary says which token pushed). TestPromoteTokenOnlyInPromoteJob guards where the secret may be read
---
(2026-12-06, Mark's decision) `promote.yml` pushes with the secret `OUTPOST_PROMOTE_TOKEN` (environment `promote`, main only) when it exists, so a `dev` that changes workflow files no longer needs a hand promotion, and `main` never gets a commit `dev` lacks. Anything under `.github/` still stops the run until a person starts Promote with `allow_sensitive` (a change there could read the signing key). Without the secret the old behaviour is unchanged.
