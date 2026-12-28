---
title: Go tests on Windows for every pull request
status: Built (this PR); the lab's own Windows run is still to come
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
