---
title: Small fixes from the second code read
status: Built (this PR); the tray and hardware parts are untested on real Windows, macOS and GPUs
size: S
manual: Unit tests cover each fix (stream cost and bounds, model header limit, benchmark flag, web address check); the hardware query time limit and the tray opener need real machines.
---
Seven contained fixes found while reading files line by line (review ids P2-9, P2-10, P2-11, P2-14, P2-15, P2-20). A streamed Claude call now counts its web searches in the cost, as the plain call did (`internal/llm/claude.go`). A streamed OpenRouter answer cannot make the controller index a slice with a number from the wire (`internal/llm/openrouter.go`). A model file claiming more than 4096 layers is refused instead of looping (`internal/gguf/gguf.go`). A benchmark that gives up early no longer leaves the node marked as benchmarking until a restart (`cmd/outpost/routing.go`, `benchDone`). The placement log is saved inside its lock and an undone unload is logged with the right model (`cmd/outpost/placement.go`). Hardware queries (`nvidia-smi`, `sysctl`, `system_profiler`) have a time limit so a hung one cannot stop a node reporting (`cmd/outpost/hw.go`). The tray's "Open web UI" only opens http and https addresses (`cmd/outpost/tray.go`, `webAddress`).
