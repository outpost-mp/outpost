---
title: Nightly browser run repaired, covers dev, and failures open an issue
status: Built (this PR); the workflow files need a hand promotion and are untested on GitHub
size: M
manual: CI workflows and test scripts; checked by running testing/run_all.sh e2e on a clean local rig.
---
The nightly browser run (`e2e.yml`) had never passed. `testing/run_all.sh e2e` now keeps going after a failing script, lists the failures at the end and saves the controller and node logs beside each one (printed by the workflow); `OUTPOST_E2E_ONLY` runs a chosen subset. The nightly job runs on both `dev` and `main`, and `ci.yml` has a non-blocking `e2e-pr` job that runs seven fast scripts on pull requests that change `web/`. The new `notify-failure.yml` opens one "Nightly failure: <workflow>" issue when Promote, E2E, Build binaries, Build branch, llama.cpp builds or Dependabot notices fail, and closes it on the next success (it checks out no code).

Script repairs: `users.py` (header row is hidden at phone width), `userscope.py` (Defaults link), `sendkey.py` (a send while an answer streams is queued, and the chat prewarm POST is not a send), `chatthink.py` (waits for the saved answer), `labsuite.py` (skips the check that needs a real model on the rig's fake one), `stop_all.sh` (also stops `outpost-<version>` copies left by the update test). Real bug found: Settings search ignored cards inside admin-only wrapper divs (Local-only mode always showed and ranked first); `settings-search.js` now looks through them.
