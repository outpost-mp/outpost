---
title: Outpost on a full disk
status: Built (this PR); untested on the real cluster, Windows and macOS
size: M
manual: Needs a disk that can be filled; testing/disk_full.py does it on a small tmpfs (by hand, as root), and unit tests in disk_full_test.go and internal/store/unsaved_test.go cover each fix
---
A controller and a node were run on 96 MB disks that were filled during chats, tasks, saves, downloads, updates and restarts. Both kept running and started again, but the controller lost what was done meanwhile: accounts, tokens, chats and tasks that it had confirmed were gone after the next restart, even when space had been freed before it.

- **Nothing confirmed is lost.** State that is in effect but could not be written is kept in memory, newest contents per file, and written once there is room (tried every 5 seconds; `WriteFileKept`, `RetryUnsaved`). At a shutdown the log lists what still waits. Audit entries wait too, up to 1 MB.
- **What can be done again is refused, with the reason:** new accounts, invites, passwords, tokens, tasks and attachments (`canSave`). Settings and config imports that could not be saved go back to what they were; before, the request failed and the change was in effect. A rollback is refused before anything is moved.
- **Big files leave room.** Downloads, uploads, model copies and llama.cpp builds leave 2% of the disk free, at most 512 MB (Outpost's own updates 16 MB, so that a fix still reaches a machine that is low on space), also when several run at once or something else fills the disk (`roomFor`, `watchRoom`, `diskroom.go`). llama-servers are not stopped for a llama.cpp install that has no room.
- **A full disk is not a model's mistake.** A task no longer pays the cloud planner to redo a subtask whose files could not be written, and no paid call is made whose result could not be saved.
- **Messages.** A restore onto a full disk said "wrong passphrase"; a failed copy between nodes blamed the other node. Errors name the real file, not a temporary one. The warning at the top appears at the first failed save and goes away by itself.
- **Clean up now** works on a full disk. It stopped at saving its own settings, so the button that makes room did nothing (follow-up fix). An upload that was given up no longer comes back into the library once there is room.

Not changed: a restart while the disk is still full loses what waits in memory. A node whose disk is full cannot run commands for a task (the task says so).
