---
title: A taken port no longer fails a model load, and a quick Resume stays resumed
status: Built (this PR); untested on the real cluster
size: S
manual: Both need two things to happen within moments of each other; unit tests replay them (`TestLoadGoesOnWhenItsPortIsTaken`, `TestPauseFileEndsAsTheStateDoes`)
---
Two small timing faults in the node, found while looking into tests that failed at random.

- **A taken port.** Outpost chooses a free port for `llama-server`, and another program could take it before the server opened it. The load then failed, or was held against the automatic settings being tried (a drafting trial could be marked as not working for that model). The server is now started again at once with another port, up to three ports in all.
- **Pause, then Resume at once.** The node's state changed in the right order, but the file that remembers a pause could be written after the resume had deleted it, so the node came up paused after its next restart. Both now change as one step.

Not changed: the picture server, vLLM and the small embedding servers choose their port the same way, and a taken port there still fails that start.
