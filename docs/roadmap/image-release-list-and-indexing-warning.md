---
title: Capped image-engine release list and a safe indexing warning
status: Built (this PR)
size: S
manual: The existing stash and image tests pass under the race detector; no new test was added, because the changes are a read limit and moving one assignment under an existing lock.
---
Two contained fixes from the second code read (review id P2-7). The list of image-engine releases fetched from GitHub is read through an 8 MB limit, like the other release lists (`cmd/outpost/controller_images.go`, `sdReleases`). The warning on a resource being indexed ("the rest was left out") is now set under the stash lock together with the passage count, because the Artifacts page reads it while indexing runs (`cmd/outpost/stash.go`, `stashIndexResource`).
