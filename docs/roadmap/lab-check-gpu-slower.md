---
title: Lab inspect accepts a CPU pick when the GPU measured slower
status: Built (this PR); untested on the real cluster
size: S
stages: inspect
---
`check_pick_best` in `testing/lab_features.py` no longer fails a node whose `gpu_check.slower` is true. A node whose GPU measured slower than its CPU (an Intel Mac with a Metal GPU) is meant to have Pick best choose the CPU.
