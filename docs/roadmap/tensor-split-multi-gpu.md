---
title: Opt-in tensor split (-sm tensor) for nodes with two or more GPUs
status: Built (this PR); untested on real hardware (no node has two GPUs)
size: S
manual: Needs a machine with two or more GPUs and a llama.cpp build that supports -sm tensor; unit tests cover the guards, the arguments and the fallback rules only.
---
Survey rank 14. `ModelLoad.SplitMode` ("" by layers, or "tensor"), set in the Load dialog's Advanced section only on nodes whose Hello lists two or more discrete GPUs with a backend, kept in saved settings. The controller (`handleLoadModel`, `handleSaveLoadProfile`) validates it and refuses a tensor split with a pool, a compressed cache, flash attention off, or a node with fewer than two GPUs. On the node, `loadAt` allows it only through `tensorSplitOK` (two or more discrete GPUs, a GPU run, no pool, no experts-in-RAM argument), forces flash attention on and the 16-bit cache, and skips the automatic draft model, KV fit and the MTP/n-gram check; `servingArgs` adds `-sm tensor`. If llama-server fails to start, the existing automatic-settings retry repeats the load with the settings the person gave and by layers, and logs it. Tune this model adds a tensor-split row on such nodes.

Guards: opt-in only; never touches single-GPU nodes (the select is hidden and the node drops the setting); the retry path is the one that already covers the other automatic settings.

Untested: everything on real multi-GPU hardware (including whether the node should then also try `-fit off` or a smaller context, since llama.cpp disables auto-fit in this mode), Windows and macOS, the controller's refusals have no handler-level test (only `validSplitMode`, `tensorSplitOK`, the arguments and the Tune candidate are unit tested).
