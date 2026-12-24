---
title: Crash drill (a thousand kills and power cuts)
status: Built (this PR); passes on Linux in the cloud; untested on Windows, macOS and the real cluster
size: M
e2e: crash.py
---
`testing/crash_drill.py` kills the controller, a node or both at random moments while chats, tasks, accounts, settings, project files, model uploads and copies and updates run, starts them again and compares everything with a ledger of what Outpost had confirmed. `--power` also loses whatever was not flushed to disk. A short version (`testing/e2e/crash.py`: 40 kills, 25 power cuts) runs nightly.

What it found, all fixed:

- **An answer came before the save.** New and revoked API tokens, sign-ins, passwords, accounts, share links and node settings were answered while they were still being written in the background. A crash in that moment lost a new token, and brought a revoked one back to life. The answer now waits for the write (`settle`, `asyncwrite.go`).
- **A power cut soon after the first start left a controller that never started again:** the certificate and its key were empty files. They are now flushed, and a pair that was cut off half way is completed or made again.
- **Deleted things came back after a power cut:** a chat, a project, a task or a model that was gone in the web UI. A project that was being deleted when the controller was cut off came back half empty, with a warning that it was damaged. A deletion now happens in one step and is on the disk before it is confirmed (`RemoveTree`).
- **Programs, models, uploads, attachments and built files** got their final name before their contents were on the disk, so a power cut could leave an empty or half program under the right name (`renameSynced`, `syncTree`). An upload's part is flushed before it is confirmed, because the browser does not send it again.
- **A model upload could be damaged without a word:** after a power cut its last part had its size but not its contents, and the upload went on from there. Uploads and downloads now note how much is surely on the disk and go on from that (`MarkPart`, `TrimPart`).
- **Every crash left temporary files for good**, some with password hashes, some as large as a whole upload. They are swept at the next start (`SweepTemps`); only names that Outpost makes itself are touched.
- **Replacing a project's connected repository or a node's build output** could lose the old folder when it was cut off between two renames (`SwapDir`, `FinishSwap`). Found by reading the code.
- **A task that was cut off while being created** was reported as damaged, although nobody had been told that it exists.

Not covered: a disk that lies about flushing, half-written sectors, NTFS, APFS and network folders.
