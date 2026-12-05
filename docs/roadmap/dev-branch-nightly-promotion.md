---
title: Dev branch builds and a nightly promotion to the stable release
status: Built (this PR); the first promotion has not run yet
size: S
release: 1.0
manual: A GitHub Actions workflow (promote.yml) tested here only by running its script against a local git remote with a stand-in gh; the first real run is the nightly one, or the workflow run by hand
---
(2026-12-05 release-readiness check, owner's choice) Merges used to become the public "latest" within minutes, about 20 a day, which is how the 1.3.15 to 1.3.17 deletion bug reached people. Pull requests now target `dev` (CLAUDE.md, CONTRIBUTING.md); each push to `dev` is already built as a prerelease by `build-branch.yml` that a controller follows through the Update channel. `.github/workflows/promote.yml` runs nightly (02:30 Indianapolis) or by hand and fast-forwards `main` to `dev` when dev's newest commit is at least `min_age_hours` (default 3) old, `check`, `race`, `staticcheck` and `vulncheck` all succeeded on it and no other CI run on it failed or is unfinished; it refuses when main has commits dev lacks or dev changes workflow files (the workflow token may not push those). Because a push made with the workflow token does not start `build.yml`, the promotion starts it with `gh workflow run`, and `build.yml` now publishes and signs on a hand-run from `main` as it does on a push; a documentation-only promotion publishes nothing. Not covered: the lab update test (the lab is not reachable from GitHub). dev builds are checked by SHA-256 only, as before.
