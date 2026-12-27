---
title: Intel Macs always use Outpost's own llama.cpp build
status: Built (this PR); untested on an Intel Mac with AVX2
size: S
manual: Needs an Intel Mac with AVX2; unit tests use a stub GitHub. To check by hand, add such a Mac, load a model and see that its llama.cpp build is a version tag such as v1.2.0.
---
llama.cpp stopped publishing its `macos-x64` file after b13171 (found by the weekly dependency check, 2026-12-27). A new Intel Mac with AVX2 had nothing to install, and one that already ran an upstream build would have stayed on it for good. `nodeVariant` now gives every Intel Mac the compatible build that only those without AVX2 got before (`macos-x64-compat`, or `macos-x64-compat-metal` with a discrete GPU). One on an upstream build moves over at its next model load.

- The compatible build uses AVX but not AVX2 or FMA, so it may be slower on newer Intel Macs. An AVX2 build of our own would need another job in `llama-compat.yml`.
- An Intel Mac can no longer pool with nodes on upstream builds. With no upstream file it could not follow their newer builds anyway.
- This also holds when Settings name another llama.cpp repository: its `macos-x64` file is not used.

Tests: `llama_compat_track_test.go`, `node_glibc_test.go`, `hw_macgpu_test.go`.
