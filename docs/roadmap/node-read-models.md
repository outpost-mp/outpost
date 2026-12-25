---
title: Whole-node read, models, downloads and graphics cards
status: Built (this PR); untested on the real cluster, a real vLLM and a hanging graphics driver
size: M
manual: Unit tests replay the faults with stand-in programs (`node_upkeep_fixes_test.go`, `hw_hang_test.go`, `transfer/unfinished_test.go`). By hand, copy a large model between two nodes, cut the source off and see the download go on
---
All node code was read line by line on 2026-12-25 by nine readers. This is the part about models and hardware.

**Fixed**

- **A hanging `nvidia-smi` took the node offline again and again.** Nobody waits for it any more after the first time; it is
  tried again beside the heartbeat every five minutes.
- **GPU memory set to be kept free was ignored** by the model a node loads when it starts.
- **Copies between nodes:** a copy did not count in the check for free disk space and could fill the disk; a copy that
  stopped was thrown away by the download after it; names with `#`, `?` or `%` failed; one short lack of open files ended
  the node's file server until a restart.
- **A split model put in the models folder by hand** was offered as one model per part, and adding it moved one part.
- **The GPU speed check** was never made once it had been put off, and could choose a picture model.
- **"Tune this model"** always failed for a mixture-of-experts model whose experts all lie in RAM.
- **One slow `llama-server --help`** switched features off until the node restarted.
- A picture asked for while the picture model was still loading failed after 30 seconds. Stopping a picture early could
  leave a picture server that refused everything after it.
- After **Remove vLLM** the node showed "Installing…" and vLLM could not be installed again.
- A refused load, or an unload, left an error on a healthy node. The same settings sent again restarted the idle wait.
- A server attached by command did not show in the node's settings.
- Stop, a time limit and Pause end the download of a job's files.
- Chat caches: Stop while one was prepared, or one slow save, no longer costs later messages their cache.
- Windows: the power an NVIDIA card draws is reported, as the docs say.

**Found and left**

- Windows: graphics in the CPU with 1 GB or more of their own beside a real card ([node-skipped-read](node-skipped-read.md)).
- Windows: GPU use may read 0 after a graphics driver update until the node restarts. Not settled without a machine.
- A picture server that hangs after it has answered once is not stopped.
- A power cut in the middle of adding a split model leaves its parts in two folders. No file is lost.
