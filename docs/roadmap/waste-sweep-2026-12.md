---
title: Waste sweep of 2026-12-14 (dead code removed)
status: Built; no behaviour change intended
size: S
manual: Removals only, of code with no user anywhere in the repo; the unit tests and the JavaScript checks cover that nothing else referred to it. Not looked at in a browser.
---
A search of the whole repo for waste (code nothing uses, repeated work, repeated test steps), 2026-12-14.

- **CSS rules for 24 classes that no page, script or test uses** are gone from `web/style.css` (old task page, KPI tiles, run pills, old project thread cards and others), with two unused constants in `web/chat.js` and `web/preview.js`. Each class was checked against `web/`, `cmd/outpost/`, `testing/` and `preview/`, including class names built from parts (`s-…`, `gc-…`, `pj-d…` and the like were left alone).
- **25 Go functions that only tests still called** are gone (found with `deadcode` over Linux, Windows, macOS and the `e2e` and `perf` tags). Nearly all were old wrappers left behind when the code moved to a newer function (`checkPassword` over `authenticate`, `llamaMgr.chat` over `chatT`, `RestoreStaged` over `RestoreStagedChecked`, `chooseNode` over `chooseNodeSteered` and the like); the tests now call the function the program really uses. Three had logic of their own that nothing ran any more: the old project `chat.json` writer (`projectChat.add`, only read now, to migrate), `kvFactor` (an older copy of `kvCacheFactor`) and `startProjectResearch` (research starts from the chat answer, and the busy check there is what allows one run at a time; `TestProjectResearchOneAtATime` tested only the removed function and went with it). `platform.RemoveArgs` built an icacls argument list no Windows code used.
- **The local-model usage count is now saved when the controller stops, restarts or updates.** The sweep found `localUsage.flush` with no caller: the count behind the Spending page is written at most every 20 seconds, so each stop could lose the last 20 seconds of calls and tokens. `flushTasks` (`cmd/outpost/shutdown.go`) now writes it. Test: `TestLocalUsageSavedOnStop`.
- **A nightly e2e run for a second browser (Firefox) leaves out what no browser touches**: `soak.py`, `backup_restore.py`, `update_rollback.py`, `labsuite.py`, `manynodes.py` and the perf step gave the same result as in the Chromium run of the same branch (`testing/run_all.sh`).

Untested: not looked at in a browser (the removed rules had nothing to match). The Go removals were compiled and vetted for Windows and macOS but not run there. The trimmed Firefox run was checked by reading the script and a dry run of its filter, not by a full nightly run.
