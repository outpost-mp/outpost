---
title: Lab gate for promotion and signed llama.cpp compatible builds (audit RP-7, RP-9)
status: Built (this PR) for the workflows and scripts; the controller check is built and held until the existing release is signed; untested on GitHub and the lab until they run
size: M
release: 1.0
manual: Workflows and a lab-only script; the jq and script paths were run on sample data, the real runs need the secrets and the release environment (see docs/BUILDING.md)
---
(2026-12-05 release pipeline audit) `llama-compat.yml` signs its builds with the release key (`SHA256SUMS` and `SHA256SUMS.sig` in each `llama-compat-<tag>` release, made in the `release` environment on `main` only; `sign_only` signs an existing release). The controller refuses a compatible build whose signature is missing or wrong (`verifyCompatSigned` in `controller_runtime.go`); it must not run before `llama-compat-v1.1.0` is signed. `promote.yml` can require the commit status `lab/update` on the dev commit when the repository variable `OUTPOST_REQUIRE_LAB` is `true`; the lab posts it with `testing/lab_status.py` after an update stage that passed, when the secret `OUTPOST_GITHUB_STATUS_TOKEN` exists. Off until both exist.
