---
title: Controller cannot save banner
status: Built
size: S
manual: Needs a full or read-only disk; unit test covers the two-failures rule (internal/store).
---
Save errors from state files (settings, chats, tasks, nodes) used to be only logged. `internal/store` now counts consecutive failed atomic saves; after two in a row the red top-of-page line (`disk_warning`) says the controller cannot save, with the error and the free space, and clears after the next good save. From Fable's polish list, B1.1. Since [full-disks](full-disks.md) it shows at the first save that has to wait, and was tried on a really full disk.
