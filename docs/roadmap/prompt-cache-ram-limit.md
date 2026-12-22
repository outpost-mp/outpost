---
title: Limit llama-server's in-memory prompt cache on small machines
status: Built (this PR); the growth and the limit were measured with a real llama-server, not yet on the node that dropped off
size: S
release: 1.5
manual: The rig's llama-server is a stand-in with no prompt cache; watch a small node's RAM over many different prompts
---
llama-server keeps the state of earlier prompts in system RAM, up to 8192 MiB by default whatever the machine has. On the lab's 8 GB Jetson that filled the memory: 82% to 96% over a few calls, not given back, then heartbeats stopped (four drop-outs on 2026-12-22, two of them followed by a fresh start 7 and 12 minutes later). The node now passes `--cache-ram` with a sixteenth of the machine's RAM when that is under the default (8 GB gives 512 MiB, 64 GB gives 4096), unless the extra arguments set it or the llama-server build does not know the flag (`cmd/outpost/node_cacheram.go`).

Measured with llama.cpp b13209 and Qwen3.5 0.8B with its image projector, eight different 2,400-token prompts: 429 MiB of private memory at the start and 1,302 after, about 106 more per prompt; 564 and flat with the cache off; level at about 990 with a 480 MiB limit and about 800 with 256.

**Cost:** on a machine under 128 GB, fewer earlier conversations can be picked up from memory, so going back to an older chat may read its prompt again. The encrypted chat cache is separate and unchanged.
**Not proven:** that this alone caused the Jetson's drop-outs. The memory curve fits, but its system log has not been read.
