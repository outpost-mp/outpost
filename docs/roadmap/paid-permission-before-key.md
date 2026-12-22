---
title: Paid permission is checked before the cloud key
status: Built (this PR); found by the lab attack stage on the second lab cluster, 2026-12-22
size: S
stages: attack
---
On a cluster with no cloud key, an account without the paid permission that asked for a cloud planner was told 409 (no key saved) instead of 403, on a new task and on a resume. No task started, but the answer showed whether a key exists. For a request that names a cloud planner the permission is now checked first in both places (`tasks_http.go`, `TestPaidPermissionIsCheckedBeforeTheKey`). The lab attack stage's result on the real cluster is recorded in `docs/threat-model.md` section 8.
