---
title: Small faults left open: lost or wrong data
status: Built (this PR); untested on the real cluster and on Windows
size: S
manual: A hand save between two undos, a save dropped twice and a cost that arrives late; unit tests build each (`hand_saved_test.go`).
---
Reviews and bug hunts wrote down faults they found and did not fix. These are the ones that could lose or show data.

- **Undo after Save to project.** A file saved from the preview panel is in no kept copy, so Undo, Rewind, an edited request or a re-run wrote over it without a word. The first such action is now refused and names the file; doing it again goes ahead (`handSavedErr` in `tasks_putback.go`). Only saves made from this version on are known.
- **A failed download to the controller** deleted the partly fetched files before the model's record was on disk, so a crash in that moment left a record that still said "downloading".
- **A save dropped twice** before its writer had started could leave whoever waited for it waiting for good.
- **A deleted task's title** could reach the Usage page when the cost of its first OpenRouter call arrived after the deletion.
- **Usage by provider.** In one person's view a task that had used Claude and OpenRouter counted all its cost for the one used last. Entries now keep what each took; older ones still go by the last name.

The planner tests also reported that a late cost could bring back a deleted task's title; that is the deleted-title item above (`hand_saved_test.go`).
