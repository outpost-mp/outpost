---
title: Speed checks that other programs cannot mislead
status: Built (this PR); the cause was measured on the real cluster, the fix is untested there
size: S
manual: Needs a GPU node in a virtual machine with a big mixture-of-experts model; unit tests cover the decisions
---
On a lab node Qwen3-Coder 30B ran at 4.8 tok/s instead of about 15: the one-time expert placement check had timed Outpost's split at 1.8 tok/s and switched to the GPU expert cache for good. llama.cpp used all 16 virtual CPUs, and one busy program beside it cuts the split from 13 to 3 tok/s (measured), while the expert cache needs a single thread. Three changes: (1) in a Linux VM with 8 or more CPUs and no hyper-threads showing, llama-server starts with one thread fewer (`vmThreads`, `hw_cpufeat.go`; a thread count chosen by hand wins); (2) the check times the split again before giving it up and takes the better timing (`moeTrial`), and verdicts against the split saved before this are checked once more; (3) a load's speed checks count as the node's own work, so the GPU yield, the idle unload and *Unload now* no longer stop the server halfway and then reload a placement that was only being tried.

What was busy during the original check is not known. Tune this model (`llama-bench`) still uses llama.cpp's own thread count.
