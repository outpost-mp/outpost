---
title: Lab stage for a whole round on the main cluster
status: Built (this PR); run on the local rig with a stand-in Proxmox only
size: M
manual: It snapshots and updates a real cluster, so it is started by hand on the lab runner (stage `round`); its rules are unit tested in testing/lab_unit_test.py.
---
Checking a build on the real cluster took the same steps each time: snapshots, Update everything, versions, models, smoke, core and live checks. `testing/lab_round.py` (stage `round` of `.gitea/workflows/lab.yml`) does them and ends with a short report. It looks at everything first and stops before a change when a setting is missing, the controller's machine is not running or an update is under way. Another machine that is switched off is left out and named in the report; the round never starts one. It never runs on a schedule or on the second cluster, and only a hand-started round is given the Proxmox token, which can take, delete and roll back snapshots and do nothing else. It never rolls back by itself. Setup: `testing/LAB.md`.

Untested: a real Proxmox server, more than one node, Gitea's handling of the secret expressions.
