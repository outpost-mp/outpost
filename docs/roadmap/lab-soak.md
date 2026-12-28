---
title: Days-long soak of the second lab cluster, and process numbers in /metrics
status: Built (this PR); run on the local rig only
size: M
checks: core.metrics
manual: The soak itself runs by hand-set switch on a home network's second cluster (testing/LAB.md, "Soak"); its judging is unit tested in testing/lab_unit_test.py.
---
Short tests cannot show a slow leak or work that gets stuck once a day. `testing/lab_soak.py` keeps a throwaway cluster busy for days (chats with follow-ups, Stop, Regenerate, edits, deletes mid-answer, API streams dropped half way, live pages, projects, commands, tasks) and for six hours a day also restarts, unloads, updates and rolls back the node and the controller. After every 20-minute slice it checks that nothing is still running, no node is missing or doubled, no kept chat changed, no process restarted by itself and no crash is in the logs.

It runs from `.gitea/workflows/lab-soak.yml` every 30 minutes while the Gitea variable `OUTPOST_SOAK` is `on`, uses only the second cluster's secrets, and ends a slice early when another job waits for the runner.

To see leaks at all, `GET /metrics` now reports goroutines, heap, memory held, open files and start time of the controller and of every node's Outpost process (`cmd/outpost/procstats.go`; nodes send theirs with the heartbeat, older nodes send none). Memory held and open files are Linux only.

First night (2026-12-23): empty answers of a very small model (`empty-answer-guard.md`), and four clean restarts of the node in three minutes by Ubuntu's package upgrades (`docs/troubleshooting.md`). Between 06:00 and 08:00 UTC a restart between two slices is now a warning, not a failure.

Second night (2026-12-24): the node rollback was refused because the load kept the node busy; the soak now holds back new work while it asks, as it did for updates. A newer release is installed before any other break. A stuck task is reported with its parts and whether the node was writing.

Third night (2026-12-25): the first rollbacks from a version with second copies of chats to one without. Chats deleted on the old version left their copy on the disk; `dropChatCopies` in `controller_update.go` now deletes the copies before such a rollback. The way back after a node rollback now holds back new work too.

Fifth night (2026-12-27): the model unload break failed once because a waiting chat had the model loading again before the soak asked for it. That refusal is right, so the soak accepts it and only checks that the model comes back.

Not covered: Windows and macOS nodes, GPUs, big models, more than one node, a leak too slow to rise by a fifth in a day.

**Failed tasks say why.** Before a slice deletes a task that failed, was interrupted or got stuck, it writes the task's error, parts and last steps to the job log, without addresses, logins or tokens.
