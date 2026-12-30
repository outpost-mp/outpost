---
title: A failed release build is run again once
status: Built (this PR); the script is tested with a stand-in gh, the workflow has not run on GitHub yet
size: S
manual: It only runs on GitHub, after a failed release build on main
---
When **Build binaries** fails on main, the workflow **Retry failed release build** (`.github/workflows/retry-release.yml`,
`.github/retry-release.sh`) runs its failed jobs once more: only after the first attempt, and only while main is still at
that commit. It waits for the result, then starts **Release check** and **Container image** and closes the failure issue. Build binaries also no
longer publishes a commit that is already part of a newer release.
