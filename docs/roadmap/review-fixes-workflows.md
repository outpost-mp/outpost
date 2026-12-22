---
title: Workflow and build script fixes from the line-by-line review
status: Built (this PR); not run: workflows only run once merged
size: S
manual: Workflow files cannot be exercised before they are merged; the YAML parses, the shell files pass sh -n, and the workflow guard tests pass. Each change is checked by its first real run (see the PR).
---
Small fixes from the scripts and CI part of the 2026-12 line-by-line review. **SC-4** `notify-failure.yml` counts only this repository's own runs on dev or main, never a pull request's (a fork's branch called main could open or close a "Nightly failure" issue), and watches Soak too. **SC-5** `promote.yml` stops when a page of the CI run list cannot be read, instead of dropping it and reporting that nothing is ready. **SC-12** `promote.yml` no longer holds commits back for a revert of something main already carries. **SC-8** `ci.yml` passes the base branch name through `env:`. **SC-6 (part)** `llama-compat.yml` checks and builds only on main, so a run from another branch cannot leave a draft, or turn a published release into one, that nothing publishes again. **SC-10 (part)** the signing script removes `SHA256SUMS` files left by a failed try, so the sign job can be re-run. **SC-11** `build.sh` restores the stamped `proto.go` when it is interrupted under dash.

Not in this change: SC-2 (llama.cpp builds run upstream code in a job that later holds a write token; the fix needs two new pinned actions), SC-3 (macOS lab runner set-up script, needs a real Mac), SC-7, SC-9 and the zip check of SC-10. Their patches are in the review write-up.
