---
title: Review fixes: waking an idle model, download clean-up, routing model placement, Esc in a thread pane
status: Built (this PR); untested on the real cluster, Windows and macOS
size: M
manual: Unit tests cover each fix (named below); the Esc fix is in testing/e2e/chatpane.py. A real mixture-of-experts model has not been unloaded and woken.
---
More fixes from the line-by-line review (2026-12-21).

- **PL-3** A model that was unloaded for idleness loads again as it was asked for. Before, it kept what the node had worked out for the last load (the split of a model's experts, an 8-bit cache, a draft model) as if the owner had chosen it. The request that wakes it is answered before any speed check; the check runs after the next ordinary load (`askedLocked` and `loadWith`), so a model that is loaded once and then only sleeps and wakes keeps waiting for a check that was still due. Re-locking a loaded model and the return to the old load after tuning do the same. Test: `TestWakeLoadsWhatWasAskedFor`.
- **NC-3** *Also delete interrupted downloads* deletes only what Outpost itself began and did not finish: a folder is marked with the names of the files while Outpost fills it, anything else in it counts as yours, and older half-finished downloads are known by their `.part` files or a missing part of a split model. A model folder copied to the node by hand is kept. Tests: `TestCleanupKeepsHandCopiedModels`, `TestMarkDownloading`.
- **D2-3** The routing model starts only on a node with enough free memory for it (the model's size and 1 GB, or what the owner keeps free there), not merely enough memory in total. With no such node the chat model decides alone, as before. A node that has the model and is full for a moment is waited for, rather than the model being copied to another node. Tests: `TestDecideHasRoom`, `TestDecideWaitsForTheNodeThatHasTheModel`.
- **D1-1** Esc that closes the ＋ menu or the file viewer in a thread's pane no longer also leaves the thread. Most of it was fixed earlier; this adds the case of Esc while an input method is composing, and a browser test.
- `TestBuildEndings` failed now and then because a stand-in node was still running a cancelled job while the test's folder was deleted; the stand-in now finishes first.
