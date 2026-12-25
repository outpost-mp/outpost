---
title: Share the nightly Chromium run between two machines
status: Built in two steps (`E2E_PART` in `testing/run_all.sh`, then `.github/workflows/e2e.yml`)
size: S
manual: The nightly workflow E2E shows two Chromium jobs for each branch, and each ends well before its limit.
---
The nightly Chromium run had grown to about 100 minutes and was cut off at its limit of 90, so its last scripts (among
them `robot.py`, `gone.py`, `leaks.py`, `backup_restore.py` and `update_rollback.py`) never ran on GitHub.

`E2E_PART=1/2` runs every other script of the list and `2/2` the ones between, about 50 minutes each, both in the usual
order on a rig of their own. A new script lands in one of them by itself. Firefox runs fewer scripts (about 60 minutes)
and stays in one piece.
