---
title: The picture part of a model stays off the card when the model runs on the processor
status: Built (this PR); untested on the real cluster
size: S
release: 1.0
manual: Needs a graphics card that crashes on the projector (an old Intel Mac's on a BF16 one). Unit tests cover the command line and the crash text.
---
A node that starts a chat model with `-ngl 0` also passes `--no-mmproj-offload`, because llama.cpp otherwise puts the
picture part (`mmproj`) on the graphics card: on an old Mac a BF16 one crashed the load. Only when this llama.cpp's
`--help` lists the flag, and not when the extra arguments choose layers above 0 or `--mmproj-offload`
(`projectorOnCPU` in `node_llama.go`). After a crash, the text a person reads keeps the lines before llama.cpp's stack
trace instead of the trace's end (`beforeTrace` in `node_child.go`). Untested: whether an Intel Mac with an F16
picture part, which loaded before, now reads pictures more slowly.
