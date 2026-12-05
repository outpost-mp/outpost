---
title: Release pipeline hardening (audit RP-1 to RP-11)
status: Built (this PR) for the workflow and source-address parts; repository settings and the compatible-build signing are open
size: M
release: 1.0
manual: Workflow changes can only run for real on GitHub after merge (promote.yml on the first night, build.yml on main); the address check has a Go test
---
(2026-12-05 release pipeline audit, `reviews/release-pipeline-audit.md`) `build.yml` now runs only on `main` and names the `release` environment, so the signing key can be moved out of the repository-wide secrets into an environment limited to `main` (settings step, see docs/BUILDING.md). `promote.yml` reads the jobs of `ci.yml` itself (a job named `check` in another workflow no longer counts), reports a release build that did not start as an error, and names the checked commit in its hand-promotion command. Checkouts in CI, test and build workflows no longer keep the token on disk. Build branch refuses a branch whose build name would be another branch's (`Dev`, `dev_`). The official repository typed with other capitals is the default source, so the signature check stays on. Open: protection rules for `main` and `dev`, signing the llama.cpp compatible builds, a lab check before promotion, Add node on the controller's own version (see the audit file).
