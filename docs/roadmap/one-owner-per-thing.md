---
title: Things that change together are kept together in the controller
status: Built; untested on the real cluster
size: M
manual: Nothing to see in the web UI; no behaviour changes. After an update everybody is still signed in; Settings, Account lists each browser once with its address and age; "Sign out everywhere", a password change and disabling an account end the sign-ins they name and no others
---
Stage C of the controller's design review of 2026-12-24: some things were kept in two to four fields of the
controller that had to be changed together, by hand, at every place that touched one. Each becomes one record.
No lock is added; the records are guarded by the main lock as the fields were.

- **Sign-ins.** A browser's session was its end time in `sessions` and its who and where in `sessMeta`, deleted as
  a pair at six places. It is one `savedSession` now, the same record that `sessions.json` holds, so ending a session is one
  delete. `endSessionsLocked` (`cmd/outpost/sessions.go`) ends the ones a rule picks and saves; password change,
  sign out everywhere, ending one session and shutting an account out go through it. The file keeps its shape:
  an update signs nobody out, nor does a rollback to the last stable version.
- **Jobs.** A job was a record in `jobs`, its place in `jobOrder`, the caller that waits for its result in `waiters`,
  and the files its node may download in `jobBlobs`. The waiting caller and the files are fields of the record now
  (`wait`, `srcs`), set when it is sent and cleared when it ends (`finishJobLocked`), so a job that is over can have
  neither. Only `addJobLocked` and `dropJobLocked` change the list and its order. A command from the Nodes page
  whose node cannot be reached ends the same way as every other job; it was not counted in the node's statistics before.
- **Join codes.** A code was in `tokens` until used and then, by another key, in `usedTok`. It is one `joinCode`
  now (`cmd/outpost/joincodes.go`) with when it ends, who used it and when: `good` says whether it still works,
  `over` whether it can be forgotten. A code cannot be used and still open.

Untested: the real cluster, real Windows and real Macs.
