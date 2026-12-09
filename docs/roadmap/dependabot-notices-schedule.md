---
title: Dependabot notices workflow runs on a schedule, not pull_request_target
status: Built (this PR); untested on GitHub until it reaches main
size: S
manual: A GitHub Actions workflow; it can only be tried on the default branch with a real Dependabot Go pull request.
---
GitHub refuses `pull_request_target` on public repositories by default, so `dependabot-notices.yml` ended in `startup_failure` every time and Dependabot Go bumps stayed red (`TestNoticesCoverVendoredModules`). The workflow now runs hourly and by hand: it lists open Dependabot `go_modules` pull requests from this repository, regenerates `THIRD_PARTY_NOTICES.txt` with the default branch's `scripts/gen_notices.sh` over the branch's `vendor/` (the branch's own scripts are never run), pushes the file and starts CI on the branch. A scheduled run is not a Dependabot run, so its token may write. Changing the Actions policy is not needed.
