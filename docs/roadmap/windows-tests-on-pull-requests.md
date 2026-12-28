---
title: Go tests on Windows for every pull request
status: Built (PR 1136 and the one after it); the lab's own Windows run is still to come
size: M
release: 1.6
manual: The windows job of ci.yml is the check; the lab's gotest stage (lab-windows.yml) runs the same tests on a Windows node every night
---
The lab's Windows run of the Go tests was red every night from 2026-12-22 to 2026-12-28 and nobody saw it: pull requests ran the tests on Linux only, and until 2026-12-27 a red lab run told nobody (now it opens an issue, `testing/lab_issue.py`). About 50 tests failed, and the run was ended after 30 minutes, mostly because tests of programs that only a Linux controller runs (Hermes, OpenClaw) each waited five minutes.

CI now runs all Go tests on a Windows machine of GitHub (`windows` in `.github/workflows/ci.yml`, two machines). A pull request that changes only docs or browser scripts skips them. The nightly promotion does not wait for this job.

Faults in the program that the tests showed, all on Windows:

- **Saving a file somebody reads.** Windows refuses to replace a file that is open, so a save of a chat, a task or the settings that met a reader failed, and was made up for later or reported as an error. It now waits up to half a second (`store.RenameOver`).
- **Two downloads of a task's files at once** could fail with "being used by another process". One zip is made at a time per task.
- **Restoring a backup** that somebody made by hand: a path such as `C:../../x` could be written outside the data folder, one that begins with `/` was written into it instead of refused, and the folders a backup never holds could be named in another way (`agent::$INDEX_ALLOCATION`, `LOCAL-~1`). The first was found by the review of this change, not by a test.
- **Finishing a round while the last round's zip is being downloaded** failed the task. The new zip is now made at the next download.
- **Starting with a file in the place of `chats`, `projects` or `tasks`** was taken for a first start instead of refused.
- **Keeping a deleted project's files**: a file in the way in the archive was replaced without a word. The project now stays, as on Linux.
- **Copying a package cache**: a target that could not be written was not reported.
- **An attached file without a name** (`/`) was kept under the name `\`.
- **A copy from the controller that should give up at once** could try once more.

A connector program that stops reading its input is also ended after 10 seconds where pipes have no time limit (Windows); such programs run only on Linux nodes today.

## The lab's machine

The first full run there (2026-12-28) still failed in three tests and at its time limit, and a second one in eight others, while GitHub's Windows machine passed everything. A small program beside the tests noted every sleep, connection and file save that took over a second: of 5,893 saves 117 did, and the slowest took 32 seconds, while no connection took longer than 55 ms. So it is that machine's disk, not Windows. Tests now leave out the flush to disk that a save ends with (`store.NoFlushInTests`), three checks count requests instead of seconds, and the lab runs the tests of `cmd/outpost` in several processes.

**Found and left:** the node list, the sign-ins and the API tokens are saved outside the controller's main lock (`asyncwrite.go`), so a slow disk does not hold them up. The settings, the accounts, the groups and the model records are still saved inside it: on a disk that stalls for half a minute, one such save would make every page wait that long. The settings wait on purpose, because a save that fails has to be reported and taken back.
