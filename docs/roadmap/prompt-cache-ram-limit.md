---
title: Limit llama-server's in-memory prompt cache on small machines
status: Built (this PR); the growth and the limit were measured with a real llama-server, and on the node that dropped off (3 prompts)
size: S
release: 1.5
manual: The rig's llama-server is a stand-in with no prompt cache; watch a small node's RAM over many different prompts
---
llama-server keeps the state of earlier prompts in system RAM, up to 8192 MiB by default whatever the machine has. On the lab's 8 GB Jetson that filled the memory: 82% to 96% over a few calls, not given back, then heartbeats stopped (four drop-outs on 2026-12-22, two of them followed by a fresh start 7 and 12 minutes later). The node now passes `--cache-ram` with a sixteenth of the machine's RAM when that is under the default (8 GB gives 512 MiB, 64 GB gives 4096), unless the extra arguments set it or the llama-server build does not know the flag (`cmd/outpost/node_cacheram.go`).

Measured with llama.cpp b13209 and Qwen3.5 0.8B with its image projector, eight different 2,400-token prompts: 429 MiB of private memory at the start and 1,302 after, about 106 more per prompt; 564 and flat with the cache off; level at about 990 with a 480 MiB limit and about 800 with 256.

**Cost:** on a machine under 128 GB, fewer earlier conversations can be picked up from memory, so going back to an older chat may read its prompt again. The encrypted chat cache is separate and unchanged.
**On the Jetson (2026-12-22, 1.5.11-dev.300, limit 476 MiB):** three prompts of about 4,950 tokens took its RAM from 77% to 84%, then 81% when idle, with swap level and no drop-out. llama-server's log shows it removing old entries of up to 470 MiB each to stay under the limit. Only three prompts were run, longer than the ones that filled it before, so it is not a like-for-like comparison.
**Not proven:** that this alone caused the drop-outs. The memory curve fits, but the Jetson's system log has not been read.
