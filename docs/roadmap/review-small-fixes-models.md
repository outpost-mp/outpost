---
title: Small review findings in pooling, llama.cpp and the model library
status: Built (this PR); untested on the real cluster
size: S
manual: Covered by Go tests only (review_lows_models_test.go, pool_gaps_test.go, chat_warm_test.go)
---
The Low findings of the December 2026 line-by-line review for pooling, llama.cpp and the model library that were still real (PL-6 to PL-9, PL-11, MD-8 to MD-14, MD-16, MD-17).

- **Pooling:** a node that is loading or measuring a model cannot be picked as a helper. A helper that cannot lend says why at once, where the controller used to wait two minutes. A model server cannot be attached to a node whose memory is part of a pool. A main node refuses a pool without TLS, as helpers already did.
- **llama.cpp on nodes:** a refused load leaves no open ports or files behind. The build that a running server was started from is never cleaned up, with the network lock on too. A load that fails is no longer tried a third time with the same settings.
- **Typing in a chat:** a paused node is not asked to load its model back.
- **Release to a node, Free controller space:** a copy that starts at the last moment holds the controller's copy; a copy between two nodes does not. Unloading a model on the target node no longer reports the release as failed. A model that was removed and added again meanwhile keeps its new copy.
- **Downloads:** a source that does not say how big a file is gives that as the error (it was "not enough disk space: need -1 B"). A model that takes the name of a failed one starts its download from nothing.
- **Library:** the addresses models were downloaded from, and models found on node disks, are shown to admins only. Headers of models from a catalog update are read without a restart, and headers of dense models are no longer read again at every start.
- **Smaller:** finished comparisons no longer count as running, and three pages answer a broken request with an error, not with an empty success.
