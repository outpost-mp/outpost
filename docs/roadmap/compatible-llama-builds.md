---
title: Compatible llama.cpp builds have a settled build of their own
status: Built (this PR); untested on a real node
size: M
manual: Needs an Intel Mac without AVX2 or Linux arm64 with a glibc below 2.38; unit tests use a stub GitHub. To check by hand, load a model on such a node and see that no failed "runtime" operation is recorded.
---
Finding PL-2 of the line-by-line review. The controller held every node to one settled llama.cpp tag (`b6789`). Outpost's own compatible builds are made only for llama.cpp's version tags (`v1.2.0`), and llama.cpp publishes no files under those, so the two groups never share a tag. A node that needs a compatible build could not install llama.cpp at all, or kept its old one with a failed operation at each load. The other way round, such a node could carry a version tag through its trial and make it the settled build for everyone, which no other node can install.

- Each compatible variant has a settled build, trial and list of failed builds of its own (`settledState.Compat`, `track` in `llama_settled.go`). A build that failed its trial is not tried again.
- A shared settled build or trial that is a version tag no other node runs is dropped and set again from what the nodes run (`dropCompatTag`).
- Compatible builds are found by name when the release list no longer reaches them, and the list is read further when Outpost's own releases fill the first page (`fetchCompatReleases`, `releaseByTag`).
- A build held in Settings leaves these nodes on the build they have, unless it has a compatible build.
- Pools: machines on compatible builds share one with each other. A pool that mixes them with other nodes is refused with the reason. A settled build past the recent list is checked for a file for every member (`poolBuild`, `compatPoolBuild`, `releaseHasAll`).

Tests: `llama_compat_track_test.go`.

Not done: mixed pools, which would need compatible builds of the settled `b` tag itself.
