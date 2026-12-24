---
title: Deleted means gone
status: Built (this PR); passes on Linux in the cloud; untested on Windows, macOS and the real cluster
size: M
e2e: gone.py
---
`testing/e2e/gone.py` puts a marker text into every place a person can put data, uses it, deletes it each way the app offers, and then reads every file of the controller and the node (also inside compressed files, as base64 and as UTF-16) and everything the app still serves, before and after a restart. It also looks at the node after a finished, failed, timed-out and cancelled command, and after the node was killed in the middle of one. `cmd/outpost/gone_test.go` covers the rules of deleting an account and what the rig cannot make. What deleting removes, and what stays on purpose, is in [operations.md](../operations.md#what-deleting-removes).

What it found, all fixed:

- **An account could not be deleted, only disabled**, so everything a person had made stayed on the controller for good. The Users page now has **Delete…** on a disabled account (`DELETE /api/users/{id}`, `user_delete.go`): the dialog counts what the account owns, and deleting removes all of it and the account. Never your own account or the first admin; a task that is still working stops it.
- **A deleted task kept its title in the spending record** (`spend.json` and its second copy), on the Spending page and in the support bundle. The cost stays, as "Deleted task".
- **The second copy of a file kept what was just removed**: a deleted or renamed sidebar group in `groups.json.bak`, a cleared key, token, address or name in `settings.json.bak`, removed project instructions or a git token in `project.json.bak`, until the next save of that file. The second copy is now made the same right after such a save.
- **With Keep model calls on, deleting a chat left its kept calls** (the whole conversation, in memory, readable by admins for a day). They go with the chat, and a call that ends after the delete is not kept.
- **Job records in the controller's memory** kept the answers of a deleted chat and labels with a deleted task's title or a picture's prompt, readable by an admin by job id until newer jobs pushed them out. Jobs are now marked with what they worked for and go with it (`forget.go`).
- **Notifications** of a deleted task stayed in the browser list with its title.
- **Deleting a project left its tasks' share links** as dead lines in `task_shares.json`.
- **The log named things by their text**: the first words of a memory, a file name, a project name. Those lines now carry ids. A project's activity list said what a new memory was; it now says only that one was added.
- **The app did not say that backups keep deleted data.** The Backup card and the docs now do.

Nodes were clean: nothing of a chat, task or command was left on the node in any of the five endings, and no secret was readable on the controller's disk at any time.

Left as it is, and written down: the audit log keeps names and SSH commands; the archive folder of a project deleted with Keep in archive has no delete button; a node that was offline when a chat was deleted keeps that chat's unreadable cache file for up to 30 days; files are deleted, not overwritten.

Untested: pictures and programs as connectors on a real rig (no picture model there; covered by Go tests of the delete functions), encrypted chat caches with a real llama-server, Windows, macOS, the real cluster, the Delete dialog in a browser beyond the rig.
