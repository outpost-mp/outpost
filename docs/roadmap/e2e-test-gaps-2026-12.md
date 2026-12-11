---
title: Browser tests for features that had none, and every script in the nightly run
status: Built (this PR); checked on the local rig; the real cluster, Windows and macOS are not touched by these scripts
size: M
e2e: updinterval.py, pickbestall.py, taskrewind.py
---
(2026-12-11 test-gap pass) Three new browser scripts: `updinterval.py` (Settings › Updates "How often to check", shown on the Nodes page, out-of-range refused), `pickbestall.py` (Nodes › Pick best for all: preview, the confirm sends the previewed picks, a paused node is left alone) and `taskrewind.py` (a task's Changes dialog: Rewind files only, Rewind to after this request). Writing `taskrewind.py` found that the Changes, Show changes, Undo and Rewind buttons in a task did nothing: their actions (`show-changes`, `undo-round`, `rewind-round`, `rewind-files`) did not start with `task-`, so the page's click handler in `web/dialogs.js` never passed them on; it now does.

The nightly e2e run (`E2E_FULL=1`) now runs every browser script except the `shots.py` screenshot helper; 54 of them had only ever run by hand. Eight had gone stale and were brought up to date with the UI (`nodetools.py`, `panelresize.py`, `scalepages.py`, `usability5.py`, `nodesscale.py`, `stash.py`, `stashdrop.py`, `memory.py`; the last two now clear what earlier scripts left). The two scripts that failed every night are fixed too: `labsuite.py` inherited `GITHUB_EVENT_NAME=schedule`, so the lab stage refused its write and cluster tiers, and `backup_restore.py` ran `install --restore --no-service` as a normal user, which `install` refuses (it goes through `sudo -n` there now).
