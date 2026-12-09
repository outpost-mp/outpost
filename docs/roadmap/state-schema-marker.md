---
title: State format marker, so a rollback never rewrites newer data
status: Built (this PR); untested on the real cluster
size: M
manual: Needs a real format bump to exercise end to end; unit tests cover the refusal, the message and the restore check
---
`state-schema.json` in the controller's data folder holds the state format (1) and the version that wrote it (`cmd/outpost/state_schema.go`). One marker covers settings, accounts, chats and tasks, because `users.json` is a bare list and cannot carry a number. On start, `runController` refuses a folder with a higher format than the program reads and names the lowest `agent/state-before-<version>` copy newer than itself (or says to install the newer version again); the same format written by a newer version only logs a line. `restoreStaged` runs `checkBackupSchema` on the unpacked backup before anything in the data folder moves. The number is not bumped yet: it rises only when an older version would misread newer data, and the rule is in the file header. Untested: a real rollback across a bump, since none exists.
