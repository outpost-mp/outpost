---
title: Speed defaults for small nodes (8 GB GPU, CPU only)
status: Built (PR 737); the flags were timed on the lab, the build itself is untested there
size: M
release: 1.5
manual: Timing changes; unit tests check the candidates and how a winner is picked, and the defaults are timed by hand on the lab's 8 GB GPU node and a CPU-only node.
---
- **Tune this model sees batch sizes** (`node_tune.go`): it timed a 128-token prompt, so a batch of 256 or 1024 could never show a difference, and only reply speed could win. A short first run now picks a test prompt of up to 2,048 tokens (what the node reads in 18 seconds), batches 1024 and 2048 are tried where the prompt is long enough, and settings are compared by a typical turn (1,000 new prompt tokens and 300 reply tokens): at least 3% faster, at no more than 3% less reply speed.
- **Prompt batches of 2,048 with experts in RAM** (`node_loadmode.go`, `ModelLoad.BigBatch`, set by the node only): a load that gets `-lm none` also gets `-b 2048 -ub 2048`, unless the extra arguments choose a batch size. If llama-server does not start, the bigger batch is dropped first, then `-lm none`, then every automatic setting.
- **CPU-only nodes keep their defaults**: nothing timed there beat them.

**Lab results (2026-12-22, llama.cpp b13548, 2,600-token prompt, 128-token answer, flags passed by hand):**

8 GB GPU node (RTX 2080 Super on Vulkan, 8 CPUs, 64 GB RAM), qwen3-coder-30b-a3b, 37 layers' experts in RAM:

| Settings | Prompt tok/s | First word | Answer tok/s | GPU memory |
| --- | --- | --- | --- | --- |
| Memory map, batch 512 | 127 to 132 | 20.5 s | 9.8 to 10.4 | 6.98 GB |
| `-lm none`, batch 512 | 249 to 265 | 10.5 s | 8.2 to 10.4 | 7.01 GB |
| `-lm none`, batch 1024 | 366 to 449 | 6.4 to 7.2 s | 8.9 to 9.5 | 7.08 GB |
| `-lm none`, batch 2048 (two loads) | 539 to 616 | 4.8 to 5.0 s | 9.8 to 11.2 | 7.21 GB |
| the same with `-t 8` instead of 7 | 556 to 596 | 4.8 to 5.0 s | 9.2 to 10.1 | not noted |

CPU-only node (48 CPUs), qwen3.5-2b: the default read 219 to 227 tok/s and answered at 18.2 to 18.8. Batches of 1024 and 2048 and `-tb 48` stayed within about 3% of that; an 8-bit cache answered about 7% slower. Flash attention is already on by llama.cpp's own choice on both nodes.

Untested: this build on a real node (the flags were passed by hand), the new Tune grid on a real llama.cpp build (it times models with llama.cpp's own load mode, not `-lm none`), other models and GPUs, CUDA, bigger models on a CPU-only node, prompts over 2,600 tokens, several calls at once.
