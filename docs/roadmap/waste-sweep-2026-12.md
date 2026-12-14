---
title: Waste sweep of 2026-12-14 (dead code removed)
status: Built; no behaviour change intended
size: S
manual: Removals only, of code with no user anywhere in the repo; the unit tests and the JavaScript checks cover that nothing else referred to it. Not looked at in a browser.
---
A search of the whole repo for waste (code nothing uses, repeated work, repeated test steps), 2026-12-14.

- **CSS rules for 24 classes that no page, script or test uses** are gone from `web/style.css` (old task page, KPI tiles, run pills, old project thread cards and others), with two unused constants in `web/chat.js` and `web/preview.js`. Each class was checked against `web/`, `cmd/outpost/`, `testing/` and `preview/`, including class names built from parts (`s-…`, `gc-…`, `pj-d…` and the like were left alone).
- **25 Go functions that only tests still called** are gone (found with `deadcode` over Linux, Windows, macOS and the `e2e` and `perf` tags). Nearly all were old wrappers left behind when the code moved to a newer function (`checkPassword` over `authenticate`, `llamaMgr.chat` over `chatT`, `RestoreStaged` over `RestoreStagedChecked`, `chooseNode` over `chooseNodeSteered` and the like); the tests now call the function the program really uses. Three had logic of their own that nothing ran any more: the old project `chat.json` writer (`projectChat.add`, only read now, to migrate), `kvFactor` (an older copy of `kvCacheFactor`) and `startProjectResearch` (research starts from the chat answer, and the busy check there is what allows one run at a time; `TestProjectResearchOneAtATime` tested only the removed function and went with it). `platform.RemoveArgs` built an icacls argument list no Windows code used.

Untested: not looked at in a browser (the removed rules had nothing to match). The Go removals were compiled and vetted for Windows and macOS but not run there.
