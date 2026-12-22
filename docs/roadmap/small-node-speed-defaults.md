---
title: Speed defaults for small nodes (8 GB GPU, CPU only)
status: In progress; Tune this model fix built, new defaults wait for lab timings
size: M
release: 1.5
manual: Timing changes; unit tests check the candidates and how a winner is picked, and the defaults are timed by hand on the lab's 8 GB GPU node and a CPU-only node.
---
- **Tune this model sees batch sizes** (`node_tune.go`): it timed a 128-token prompt, so a batch of 256 or 1024 could never show a difference, and only reply speed could win. A short first run now picks a test prompt of up to 2,048 tokens (what the node reads in 25 seconds), batches 1024 and 2048 are tried where the prompt is long enough, and settings are compared by a typical turn (1,000 new prompt tokens and 300 reply tokens): at least 3% faster, at no more than 3% less reply speed.
- **Defaults**: candidates are bigger prompt batches (`-ub`), flash attention, thread counts and the 8-bit cache on CPU nodes. A default changes only where the lab timing shows a clear gain.

Untested: the new Tune grid on a real llama.cpp build. It times models with llama.cpp's own load mode, not `-lm none`.
