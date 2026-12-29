---
title: Bug hunt of the merges #1136 to #1140
status: Read only, no fault fixed; untested on the real cluster
size: S
manual: A read of the code that changed nothing outside this note.
---
A read of what merged to `dev` from #1136 to #1140: the Go tests on Windows and what they found, tests that no longer
wait for a slow disk, saves that left the controller's main lock, the retry for an attached server that refuses a JSON
answer, and follow-up steps kept off nodes too small for their files. No fault worth a fix was proven.

**Found and left** (read in the code, none proven by a test, all minor)

- A download to the controller that fails for good deletes the partly fetched files before the model's record is on
  disk. A crash in that moment leaves a record that still says it is downloading; the files are fetched again.
  `downloadModel` in `controller_models.go` could call `modelSavedNow` before `dropStoredFiles`. **Fixed since:** [leftovers-dec-29](leftovers-dec-29.md).
- `asyncFiles.drop` in `asyncwrite.go` can leave a wait that never ends if the same file is dropped twice before its
  writer has started. That takes a model deleted, added and deleted again within microseconds. **Fixed since:** [leftovers-dec-29](leftovers-dec-29.md).
- An attached server that streams part of a JSON answer and only then refuses it would show both tries in the task's
  live view. The plan itself comes from the second try alone. Whether Strata streams before it checks is not known.

**Untested:** the real cluster, Windows, macOS and a real Strata.
